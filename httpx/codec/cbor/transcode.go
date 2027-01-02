package cbor

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	wire "github.com/fxamacker/cbor/v2"
)

// ErrInexactNumber reports a number that a codec with [WithExactNumbers] refuses
// to encode, because neither an integer nor a float64 holds it. A number beyond
// float64's range is an integer only when it is written without a fraction or
// an exponent.
var ErrInexactNumber = errors.New("no CBOR integer or float64 holds the number")

var errRepeatedName = errors.New("a map has the same key twice")

// jsonToCBOR writes JSON text as CBOR.
type jsonToCBOR struct {
	exact   bool // refuse a number that would be rounded
	goPeers bool // embed the text
}

func (s settings) toCBOR() jsonToCBOR {
	transcoder := jsonToCBOR{exact: s.exactNumbers, goPeers: s.goPeers}
	return transcoder
}

func (t jsonToCBOR) Transcode(w io.Writer, r io.Reader) error {
	text, err := contents(r)
	if err != nil {
		return err
	}
	if !json.Valid(text) {
		err = errors.New("MarshalJSON returned invalid JSON")
		return err
	}
	data, err := t.convert(available(w), text)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// cborToJSON writes a CBOR document as JSON text, within the limits of the
// decoder document.
type cborToJSON struct {
	document wire.DecMode
	goPeers  bool // the document can have JSON embedded
}

func (s settings) toJSON(document wire.DecMode) cborToJSON {
	transcoder := cborToJSON{document: document, goPeers: s.goPeers}
	return transcoder
}

func (t cborToJSON) Transcode(w io.Writer, r io.Reader) error {
	data, err := contents(r)
	if err != nil {
		return err
	}
	text, err := t.convert(available(w), data, nil)
	if err != nil {
		return err
	}
	_, err = w.Write(text)
	return err
}

// The library transcodes each value of a type with JSON methods from a
// bytes.Reader to a bytes.Buffer that it reuses. contents and available save
// two allocations for each of those values, which are often a few bytes.

// contents reads all of r.
func contents(r io.Reader) ([]byte, error) {
	reader, isSized := r.(*bytes.Reader)
	if !isSized {
		data, err := io.ReadAll(r)
		return data, err
	}
	data := make([]byte, reader.Len())
	_, err := io.ReadFull(reader, data)
	return data, err
}

// available returns an empty slice to append to before writing it to w. It is
// the free room of w when w is a buffer, and that write then copies nothing.
func available(w io.Writer) []byte {
	buffer, isBuffer := w.(*bytes.Buffer)
	if !isBuffer {
		return nil
	}
	room := buffer.AvailableBuffer()
	return room
}

// encodeDocument writes v from its JSON document.
func (c *Codec) encodeDocument(v any) ([]byte, error) {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(v)
	if err != nil {
		return nil, err
	}
	document := bytes.TrimSuffix(text.Bytes(), []byte{'\n'})
	data, err := c.settings.toCBOR().convert(nil, document)
	return data, err
}

// decodeDocument reads v from the JSON document of data. g is the guard of the
// type v points to.
func (c *Codec) decodeDocument(data []byte, v any, g *guard) error {
	text, err := c.settings.toJSON(c.document).convert(nil, data, g)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	if c.settings.unknownFields {
		decoder.DisallowUnknownFields()
	}
	if c.settings.exactNumbers || c.settings.goPeers {
		decoder.UseNumber()
	}
	err = decoder.Decode(v)
	if err != nil || !c.settings.goPeers {
		return err
	}
	target := reflect.ValueOf(v).Elem()
	s := settler{codec: c, followed: map[pointee]bool{}}
	err = s.settle(target, c.shapeOf(target.Type(), true))
	return err
}

// convert appends the CBOR of valid JSON text to dst.
func (t jsonToCBOR) convert(dst, text []byte) ([]byte, error) {
	if t.goPeers {
		dst = appendEmbedded(dst, text)
		return dst, nil
	}
	dst, err := t.translate(dst, text)
	return dst, err
}

// appendEmbedded appends JSON text as it is. A null is the one of CBOR, which
// the library leaves a pointer nil for.
func appendEmbedded(dst, text []byte) []byte {
	if string(text) == "null" {
		dst = append(dst, majorSimple<<5|infoNull)
		return dst
	}
	dst = appendHead(dst, majorTag, tagEmbeddedJSON)
	dst = appendHead(dst, majorBytes, uint64(len(text)))
	dst = append(dst, text...)
	return dst
}

// embedded returns the JSON text in the content of tagEmbeddedJSON.
func embedded(content []byte) ([]byte, error) {
	if !json.Valid(content) {
		err := errors.New("the embedded JSON is not valid")
		return nil, err
	}
	return content, nil
}

// translate appends the CBOR of the values in valid JSON text to dst.
func (t jsonToCBOR) translate(dst, text []byte) ([]byte, error) {
	dst = slices.Grow(dst, len(text))
	w := cborWriter{text: text, exact: t.exact, out: dst}
	data, err := w.document()
	if !errors.Is(err, errRepeatedName) {
		return data, err
	}
	// JSON lets a MarshalJSON method repeat a name, and readers keep the last.
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var value any
	err = decoder.Decode(&value)
	if err != nil {
		return nil, err
	}
	text, err = json.Marshal(value)
	if err != nil {
		return nil, err
	}
	w = cborWriter{text: text, exact: t.exact, out: dst}
	data, err = w.document()
	return data, err
}

// span is where a map key lies in a writer's output.
type span struct{ start, end int }

// hasRepeat reports whether two of the names in out are equal. It may reorder
// them.
func hasRepeat(out []byte, names []span) bool {
	if len(names) > 16 {
		slices.SortFunc(names, func(a, b span) int {
			order := bytes.Compare(out[a.start:a.end], out[b.start:b.end])
			return order
		})
		for i := 1; i < len(names); i++ {
			if bytes.Equal(out[names[i-1].start:names[i-1].end], out[names[i].start:names[i].end]) {
				return true
			}
		}
		return false
	}
	for i, name := range names {
		for _, earlier := range names[:i] {
			if bytes.Equal(out[earlier.start:earlier.end], out[name.start:name.end]) {
				return true
			}
		}
	}
	return false
}

// cborWriter writes valid JSON text as CBOR.
type cborWriter struct {
	text  []byte
	exact bool // refuse a number that would be rounded
	at    int
	out   []byte
	names []span // the keys of the maps being written, innermost last
	heads []longHead
}

// longHead is the head of an array or map whose length takes more than the one
// byte kept for it at start.
type longHead struct {
	start int
	major byte
	count int
}

// document writes all of the text.
func (w *cborWriter) document() ([]byte, error) {
	err := w.value()
	if err != nil {
		return w.out, err
	}
	w.insertHeads()
	return w.out, nil
}

// insertHeads puts the long heads in their places. It works back from the end
// and moves each byte once: inserting a head as its container ends would move
// what lies inside once for every container around it.
func (w *cborWriter) insertHeads() {
	slices.SortFunc(w.heads, func(a, b longHead) int {
		order := b.start - a.start
		return order
	})
	var room [9]byte
	added := 0
	for _, h := range w.heads {
		head := appendHead(room[:0], h.major, uint64(h.count))
		added += len(head) - 1
	}
	end := len(w.out)
	w.out = slices.Grow(w.out, added)[:end+added]
	for _, h := range w.heads {
		head := appendHead(room[:0], h.major, uint64(h.count))
		body := h.start + 1
		copy(w.out[body+added:], w.out[body:end])
		added -= len(head) - 1
		copy(w.out[h.start+added:], head)
		end = h.start
	}
}

func (w *cborWriter) skipSpace() {
	for w.at < len(w.text) {
		switch w.text[w.at] {
		case ' ', '\t', '\r', '\n':
			w.at++
		default:
			return
		}
	}
}

func (w *cborWriter) value() error {
	w.skipSpace()
	switch w.text[w.at] {
	case '{':
		err := w.object()
		return err
	case '[':
		err := w.array()
		return err
	case '"':
		err := w.string()
		return err
	case 't':
		w.literal("true", 0xf5)
	case 'f':
		w.literal("false", 0xf4)
	case 'n':
		w.literal("null", 0xf6)
	default:
		err := w.number()
		return err
	}
	return nil
}

func (w *cborWriter) literal(text string, code byte) {
	w.at += len(text)
	w.out = append(w.out, code)
}

// more moves to the next element of an array or object, or past its end.
func (w *cborWriter) more(end byte) bool {
	w.skipSpace()
	if w.text[w.at] == ',' {
		w.at++
		w.skipSpace()
	}
	if w.text[w.at] == end {
		w.at++
		return false
	}
	return true
}

func (w *cborWriter) array() error {
	start := w.open()
	count := 0
	for w.more(']') {
		err := w.value()
		if err != nil {
			return err
		}
		count++
	}
	w.close(start, majorArray, count)
	return nil
}

func (w *cborWriter) object() error {
	start := w.open()
	outer := len(w.names)
	for w.more('}') {
		name := span{start: len(w.out)}
		err := w.string()
		if err != nil {
			return err
		}
		name.end = len(w.out)
		w.names = append(w.names, name)
		w.skipSpace()
		w.at++ // the colon
		err = w.value()
		if err != nil {
			return err
		}
	}
	names := w.names[outer:]
	w.names = w.names[:outer]
	if hasRepeat(w.out, names) {
		return errRepeatedName
	}
	w.close(start, majorMap, len(names))
	return nil
}

// open leaves one byte for the head of an array or map, and close writes it
// once the length is known. A longer head is left to insertHeads.
func (w *cborWriter) open() int {
	w.at++
	start := len(w.out)
	w.out = append(w.out, 0)
	return start
}

func (w *cborWriter) close(start int, major byte, count int) {
	if count >= 24 {
		w.heads = append(w.heads, longHead{start, major, count})
		return
	}
	w.out[start] = major<<5 | byte(count)
}

func (w *cborWriter) string() error {
	quoted := w.text[w.at:]
	end := 1
	escaped := false
	for quoted[end] != '"' {
		if quoted[end] == '\\' {
			escaped = true
			end++
		}
		end++
	}
	w.at += end + 1
	content := quoted[1:end]
	if escaped || !utf8.Valid(content) {
		var decoded string
		err := json.Unmarshal(quoted[:end+1], &decoded)
		if err != nil {
			return err
		}
		content = []byte(decoded)
	}
	w.out = appendHead(w.out, majorText, uint64(len(content)))
	w.out = append(w.out, content...)
	return nil
}

func (w *cborWriter) number() error {
	token := w.text[w.at:]
	end := bytes.IndexAny(token, ",]} \t\r\n")
	if end >= 0 {
		token = token[:end]
	}
	w.at += len(token)
	if bytes.ContainsAny(token, floatMarks) || string(token) == "-0" {
		number, err := strconv.ParseFloat(string(token), 64)
		if err != nil {
			if w.exact {
				err = fmt.Errorf("%w: %w", ErrInexactNumber, err)
			}
			return err
		}
		if w.exact && !holds(number, string(token)) {
			err = w.exactInteger(number, string(token))
			return err
		}
		w.out = append(w.out, 0xfb)
		w.out = binary.BigEndian.AppendUint64(w.out, math.Float64bits(number))
		return nil
	}
	integer, err := strconv.ParseInt(string(token), 10, 64)
	if err != nil {
		err = w.bigInteger(string(token))
		return err
	}
	if integer < 0 {
		w.out = appendHead(w.out, majorNegative, uint64(-1-integer))
		return nil
	}
	w.out = appendHead(w.out, majorUnsigned, uint64(integer))
	return nil
}

// exactInteger writes a token with a fraction or an exponent that no float64
// holds, only number nearly. It can still be an integer, as 9007199254740993.0
// is.
func (w *cborWriter) exactInteger(number float64, token string) error {
	digits, exponent := significant(token)
	size := math.Abs(number)
	if size < 1 || exponent < 0 {
		err := fmt.Errorf("%w: %s", ErrInexactNumber, token)
		return err
	}
	integer := digits + strings.Repeat("0", exponent)
	if token[0] == '-' {
		integer = "-" + integer
	}
	err := w.bigInteger(integer)
	return err
}

// holds reports whether number, which token was read as, is written with the
// same digits.
func holds(number float64, token string) bool {
	digits, exponent := significant(token)
	if number == 0 {
		isZero := digits == ""
		return isZero
	}
	shortest := strconv.FormatFloat(number, 'e', -1, 64)
	heldDigits, heldExponent := significant(shortest)
	isHeld := digits == heldDigits && exponent == heldExponent
	return isHeld
}

// significant returns the digits of a JSON number without the zeros on either
// side, and the power of ten they are multiplied by. The sign is left out.
func significant(token string) (string, int) {
	mantissa := strings.TrimPrefix(token, "-")
	exponent := 0
	marker := strings.IndexAny(mantissa, "eE")
	if marker >= 0 {
		// Only a number read as zero has an exponent out of range.
		exponent, _ = strconv.Atoi(mantissa[marker+1:])
		mantissa = mantissa[:marker]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := whole + fraction
	trimmed := strings.TrimRight(digits, "0")
	exponent += len(digits) - len(trimmed) - len(fraction)
	trimmed = strings.TrimLeft(trimmed, "0")
	return trimmed, exponent
}

func (w *cborWriter) bigInteger(token string) error {
	integer, ok := new(big.Int).SetString(token, 10)
	if !ok {
		err := fmt.Errorf("reading the number %q", token)
		return err
	}
	data, err := wire.Marshal(integer)
	w.out = append(w.out, data...)
	return err
}

// convert appends the JSON text of one CBOR document to dst. g is the guard of
// the type the text is for.
func (t cborToJSON) convert(dst, data []byte, g *guard) ([]byte, error) {
	err := t.document.Wellformed(data)
	if err != nil {
		return nil, err
	}
	dst = slices.Grow(dst, 2*len(data))
	w := jsonWriter{cborToJSON: t, in: cursor{data: data}, out: dst}
	err = w.value(g)
	if err != nil {
		return nil, err
	}
	return w.out, nil
}

// jsonWriter writes well-formed CBOR as JSON text.
type jsonWriter struct {
	cborToJSON
	in    cursor
	out   []byte
	names []span // the keys of the maps being written, innermost last
}

func (w *jsonWriter) value(g *guard) error {
	start := len(w.out)
	err := w.item(g)
	if err != nil || g == nil || g.kind != guardInteger {
		return err
	}
	first := w.out[start]
	if first == '-' || first >= '0' && first <= '9' {
		w.out = slices.Insert(w.out, start, '"')
		w.out = append(w.out, '"')
	}
	return nil
}

func (w *jsonWriter) item(g *guard) error {
	item := w.in.data
	h := w.in.head()
	switch h.major {
	case majorUnsigned:
		w.out = strconv.AppendUint(w.out, h.argument, 10)
	case majorNegative:
		if h.argument > math.MaxInt64 {
			integer := new(big.Int).SetUint64(h.argument)
			w.out = integer.Not(integer).Append(w.out, 10)
			return nil
		}
		w.out = strconv.AppendInt(w.out, -1-int64(h.argument), 10)
	case majorBytes:
		content := w.in.content(h)
		w.out = append(w.out, '"')
		w.out = base64.StdEncoding.AppendEncode(w.out, content)
		w.out = append(w.out, '"')
	case majorText:
		err := w.string(w.in.content(h))
		return err
	case majorArray:
		err := w.array(h, g.element(guardList))
		return err
	case majorMap:
		err := w.object(h, g)
		return err
	case majorTag:
		err := w.tagged(h, item, g)
		return err
	default:
		err := w.simple(h, item, g)
		return err
	}
	return nil
}

func (w *jsonWriter) string(content []byte) error {
	plain := true
	for _, b := range content {
		plain = plain && b >= ' ' && b != '"' && b != '\\'
	}
	if !utf8.Valid(content) {
		err := errors.New("a text string is not valid UTF-8")
		return err
	}
	if !plain {
		quoted, err := json.Marshal(string(content))
		w.out = append(w.out, quoted...)
		return err
	}
	w.out = append(w.out, '"')
	w.out = append(w.out, content...)
	w.out = append(w.out, '"')
	return nil
}

func (w *jsonWriter) array(h head, element *guard) error {
	w.out = append(w.out, '[')
	for first := true; w.in.next(&h); first = false {
		if !first {
			w.out = append(w.out, ',')
		}
		err := w.value(element)
		if err != nil {
			return err
		}
	}
	w.out = append(w.out, ']')
	return nil
}

func (w *jsonWriter) object(h head, g *guard) error {
	w.out = append(w.out, '{')
	outer := len(w.names)
	value := g.element(guardMap)
	isStruct := g != nil && g.kind == guardStruct
	expected := 0
	for w.in.next(&h) {
		if len(w.names) > outer {
			w.out = append(w.out, ',')
		}
		key := w.in.head()
		if key.major != majorText {
			err := errors.New("a map key is not text")
			return err
		}
		content := w.in.content(key)
		if isStruct {
			value, expected = g.field(content, expected)
		}
		name := span{start: len(w.out)}
		err := w.string(content)
		if err != nil {
			return err
		}
		name.end = len(w.out)
		w.names = append(w.names, name)
		w.out = append(w.out, ':')
		err = w.value(value)
		if err != nil {
			return err
		}
	}
	names := w.names[outer:]
	w.names = w.names[:outer]
	if hasRepeat(w.out, names) {
		return errRepeatedName
	}
	w.out = append(w.out, '}')
	return nil
}

// tagged writes the content of a tag, in the JSON form of what the tag says it
// is.
func (w *jsonWriter) tagged(h head, item []byte, g *guard) error {
	content := w.in
	contentHead := content.head()
	switch {
	case h.argument == tagTimeText || h.argument == tagEpoch:
		var t time.Time
		err := w.read(h, item, &t)
		if err != nil {
			return err
		}
		if h.argument == tagEpoch {
			t = roundTime(t)
		}
		w.out = append(w.out, '"')
		w.out, err = t.AppendText(w.out)
		w.out = append(w.out, '"')
		return err
	case h.argument == tagUnsignedBignum || h.argument == tagNegativeBignum:
		var integer big.Int
		err := w.read(h, item, &integer)
		w.out = integer.Append(w.out, 10)
		return err
	case w.goPeers && h.argument == tagEmbeddedJSON && contentHead.major == majorBytes:
		text, err := embedded(content.content(contentHead))
		if err != nil {
			return err
		}
		w.in.skipContent(h)
		w.out = append(w.out, text...)
		return nil
	case h.argument == tagUUID && contentHead.major == majorBytes:
		text, err := uuidForm(content.content(contentHead))
		if err != nil {
			return err
		}
		w.in.skipContent(h)
		w.out = append(w.out, '"')
		w.out = append(w.out, text...)
		w.out = append(w.out, '"')
		return nil
	}
	err := w.value(g)
	return err
}

func (w *jsonWriter) simple(h head, item []byte, g *guard) error {
	switch h.info {
	case infoFalse:
		w.out = append(w.out, "false"...)
	case infoTrue:
		w.out = append(w.out, "true"...)
	case infoNull, infoUndefined:
		w.out = append(w.out, "null"...)
	case infoFloat16, infoFloat32, infoFloat64:
		var number float64
		err := w.read(h, item, &number)
		if err != nil {
			return err
		}
		start := len(w.out)
		w.out = appendFloat(w.out, number)
		isWhole := !bytes.ContainsAny(w.out[start:], floatMarks)
		if isWhole && g != nil && g.kind == guardAny {
			w.out = append(w.out, ".0"...)
		}
	default:
		err := fmt.Errorf("simple value %d has no JSON form", h.argument)
		return err
	}
	return nil
}

// appendFloat appends number as encoding/json writes it.
func appendFloat(dst []byte, number float64) []byte {
	size := math.Abs(number)
	if size == 0 || size >= 1e-6 && size < 1e21 {
		dst = strconv.AppendFloat(dst, number, 'f', -1, 64)
		return dst
	}
	dst = strconv.AppendFloat(dst, number, 'e', -1, 64)
	end := len(dst)
	if dst[end-4] == 'e' && dst[end-3] == '-' && dst[end-2] == '0' { // e-07 becomes e-7
		dst[end-2] = dst[end-1]
		dst = dst[:end-1]
	}
	return dst
}

// read lets the library decode the item that starts with h.
func (w *jsonWriter) read(h head, item []byte, v any) error {
	w.in.skipContent(h)
	item = item[:len(item)-len(w.in.data)]
	err := w.document.Unmarshal(item, v)
	return err
}

// decodedForm returns what encoding/json would put in an interface for a
// value the library has decoded.
func (c *Codec) decodedForm(value any, epochs bool) (any, error) {
	switch v := value.(type) {
	case uint64, int64, float64, *big.Int:
		form, err := c.settings.numberForm(v)
		return form, err
	case []byte:
		text := base64.StdEncoding.EncodeToString(v)
		return text, nil
	case time.Time:
		if epochs {
			v = roundTime(v)
		}
		text, err := v.MarshalText()
		form := string(text)
		return form, err
	case wire.Tag:
		content, isBytes := v.Content.([]byte)
		if v.Number == tagUUID && isBytes {
			text, err := uuidForm(content)
			return text, err
		}
		if c.settings.goPeers && v.Number == tagEmbeddedJSON && isBytes {
			form, err := embeddedForm(content)
			return form, err
		}
		form, err := c.decodedForm(v.Content, epochs)
		return form, err
	case wire.SimpleValue:
		err := fmt.Errorf("simple value %d has no JSON form", v)
		return nil, err
	case []any:
		for i, element := range v {
			form, err := c.decodedForm(element, epochs)
			if err != nil {
				return nil, err
			}
			v[i] = form
		}
	case map[string]any:
		for key, element := range v {
			form, err := c.decodedForm(element, epochs)
			if err != nil {
				return nil, err
			}
			v[key] = form
		}
	}
	return value, nil
}

// embeddedForm returns what an interface receives for embedded JSON.
func embeddedForm(content []byte) (any, error) {
	text, err := embedded(content)
	if err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	err = decoder.Decode(&value)
	if err != nil {
		return nil, err
	}
	form := typedFromJSON(value)
	return form, nil
}

func uuidForm(id []byte) (string, error) {
	if len(id) != 16 {
		err := errors.New("a UUID under tag 37 must have 16 bytes")
		return "", err
	}
	text := uuidText([16]byte(id))
	return text, nil
}

func uuidText(id [16]byte) string {
	text := make([]byte, 0, 36)
	for i, end := range []int{4, 6, 8, 10, 16} {
		start := 0
		if i > 0 {
			start = 2 + 2*i
			text = append(text, '-')
		}
		text = hex.AppendEncode(text, id[start:end])
	}
	written := string(text)
	return written
}
