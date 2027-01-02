package msgpack

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	wire "github.com/vmihailenco/msgpack/v5"
	"github.com/vmihailenco/msgpack/v5/msgpcode"
)

// Encoding matches encoding/json's nesting bound; decoding gets the same bound
// from limit.Reader.
const maxJSONDepth = limit.MaxDepth

type jsonCodec struct{}

func (jsonCodec) ContentType() string { return httpx.ContentTypeMsgpack }

func (jsonCodec) Encode(v any) ([]byte, error) {
	text, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	// JSON is the longer form of most documents.
	w := wireWriter{text: text, out: make([]byte, 0, len(text))}
	err = w.value(0)
	if err != nil {
		return nil, err
	}
	if w.numberErr != nil {
		return nil, w.numberErr
	}
	w.insertCounts()
	return w.out, nil
}

// wireWriter writes what json.Marshal returned, which is valid and has no
// space between its tokens, as MessagePack. It keeps the order of members and
// repeated ones: encoding/json's typed decoder observes both, including
// case-insensitive field matches and earlier errors.
type wireWriter struct {
	text []byte
	at   int
	out  []byte
	// numberErr is the first number MessagePack has no form for. Writing goes
	// on, because nesting too deep is reported ahead of it.
	numberErr error
	counts    []longCount
}

// longCount is the number of elements of a container whose head has no room
// for it: head is the head's place in the output, and size how many bytes the
// number takes after it.
type longCount struct {
	head, size, count int
}

func (w *wireWriter) value(depth int) error {
	switch w.text[w.at] {
	case '{', '[':
		err := w.container(depth)
		return err
	case '"':
		w.string()
	case 't':
		w.literal("true", msgpcode.True)
	case 'f':
		w.literal("false", msgpcode.False)
	case 'n':
		w.literal("null", msgpcode.Nil)
	default:
		err := w.number()
		if err != nil && w.numberErr == nil {
			w.numberErr = err
		}
	}
	return nil
}

func (w *wireWriter) literal(text string, code byte) {
	w.at += len(text)
	w.out = append(w.out, code)
}

// container writes an array or a map. MessagePack puts the number of elements
// first and JSON doesn't have it, so the head is filled in at the end, and a
// number that takes more bytes is left to insertCounts.
func (w *wireWriter) container(depth int) error {
	if depth >= maxJSONDepth {
		err := fmt.Errorf("nesting exceeds %d", maxJSONDepth)
		return err
	}
	isMap := w.text[w.at] == '{'
	end := byte(']')
	if isMap {
		end = '}'
	}
	w.at++
	head := len(w.out)
	w.out = append(w.out, 0)
	count := 0
	for w.text[w.at] != end {
		if count > 0 {
			w.at++ // the comma
		}
		if isMap {
			w.string()
			w.at++ // the colon
		}
		err := w.value(depth + 1)
		if err != nil {
			return err
		}
		count++
	}
	w.at++
	fixed, short, long := msgpcode.FixedArrayLow, msgpcode.Array16, msgpcode.Array32
	if isMap {
		fixed, short, long = msgpcode.FixedMapLow, msgpcode.Map16, msgpcode.Map32
	}
	switch {
	case count < 16:
		w.out[head] = fixed | byte(count)
	case count <= math.MaxUint16:
		w.out[head] = short
		w.counts = append(w.counts, longCount{head, 2, count})
	default:
		w.out[head] = long
		w.counts = append(w.counts, longCount{head, 4, count})
	}
	return nil
}

// insertCounts puts the long counts in their places. It works back from the
// end and moves each byte once: inserting a count as its container ends would
// move what lies inside once for every container around it.
func (w *wireWriter) insertCounts() {
	slices.SortFunc(w.counts, func(a, b longCount) int {
		order := b.head - a.head
		return order
	})
	added := 0
	for _, c := range w.counts {
		added += c.size
	}
	end := len(w.out)
	w.out = slices.Grow(w.out, added)[:end+added]
	for _, c := range w.counts {
		body := c.head + 1
		copy(w.out[body+added:], w.out[body:end])
		added -= c.size
		end = body
		count := w.out[body+added:]
		if c.size == 2 {
			binary.BigEndian.PutUint16(count, uint16(c.count))
			continue
		}
		binary.BigEndian.PutUint32(count, uint32(c.count))
	}
}

func (w *wireWriter) string() {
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
		_ = json.Unmarshal(quoted[:end+1], &decoded) // json.Marshal wrote it
		content = []byte(decoded)
	}
	size := len(content)
	switch {
	case size < 32:
		w.out = append(w.out, msgpcode.FixedStrLow|byte(size))
	case size <= math.MaxUint8:
		w.out = append(w.out, msgpcode.Str8, byte(size))
	case size <= math.MaxUint16:
		w.out = append(w.out, msgpcode.Str16)
		w.out = binary.BigEndian.AppendUint16(w.out, uint16(size))
	default:
		w.out = append(w.out, msgpcode.Str32)
		w.out = binary.BigEndian.AppendUint32(w.out, uint32(size))
	}
	w.out = append(w.out, content...)
}

func (w *wireWriter) number() error {
	rest := w.text[w.at:]
	end := 0
	isFloat := false
	for end < len(rest) && rest[end] != ',' && rest[end] != ']' && rest[end] != '}' {
		switch rest[end] {
		case '.', 'e', 'E':
			isFloat = true
		}
		end++
	}
	w.at += end
	literal := string(rest[:end])
	if !isFloat && literal != "-0" {
		// Preserve the complete signed/unsigned integer range rather than
		// routing integers through float64, which loses bits above 2^53.
		i, err := strconv.ParseInt(literal, 10, 64)
		if err == nil {
			w.integer(i)
			return nil
		}
		u, err := strconv.ParseUint(literal, 10, 64)
		if err == nil {
			w.unsigned(u)
			return nil
		}
		// encoding/json writes a float64 from 2^64 up to 1e21 in integer
		// syntax. Only that float's own spelling is sent as the float: it
		// decodes to the same float64 over both codecs and no integer
		// target accepts it over either. Any other integer this large
		// would round, so it is refused.
		f, err := strconv.ParseFloat(literal, 64)
		matched := err == nil && strconv.FormatFloat(f, 'f', -1, 64) == literal
		if !matched {
			err = fmt.Errorf("msgpack JSON integer is outside the 64-bit range and is not a float64 as encoding/json writes one")
			return err
		}
		w.float(f)
		return nil
	}
	// A fraction or exponent makes the number a float: MessagePack's
	// float carries that, as JSON's syntax does for a typed decoder,
	// so an integer target refuses it over both codecs.
	f, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		err = fmt.Errorf("msgpack JSON number: %w", err)
		return err
	}
	if !exactFloat(literal, f) {
		err = fmt.Errorf("msgpack JSON number: an integer written with a fraction or exponent has no exact float64 form; write it as an integer")
		return err
	}
	w.float(f)
	return nil
}

func (w *wireWriter) float(f float64) {
	bits := math.Float64bits(f)
	w.out = append(w.out, msgpcode.Double)
	w.out = binary.BigEndian.AppendUint64(w.out, bits)
}

func (w *wireWriter) integer(i int64) {
	switch {
	case i >= 0:
		w.unsigned(uint64(i))
	case i >= -32:
		w.out = append(w.out, byte(i)) // the code is the number
	case i >= math.MinInt8:
		w.out = append(w.out, msgpcode.Int8, byte(i))
	case i >= math.MinInt16:
		w.out = append(w.out, msgpcode.Int16)
		w.out = binary.BigEndian.AppendUint16(w.out, uint16(i))
	case i >= math.MinInt32:
		w.out = append(w.out, msgpcode.Int32)
		w.out = binary.BigEndian.AppendUint32(w.out, uint32(i))
	default:
		w.out = append(w.out, msgpcode.Int64)
		w.out = binary.BigEndian.AppendUint64(w.out, uint64(i))
	}
}

func (w *wireWriter) unsigned(u uint64) {
	switch {
	case u <= math.MaxInt8:
		w.out = append(w.out, byte(u)) // the code is the number
	case u <= math.MaxUint8:
		w.out = append(w.out, msgpcode.Uint8, byte(u))
	case u <= math.MaxUint16:
		w.out = append(w.out, msgpcode.Uint16)
		w.out = binary.BigEndian.AppendUint16(w.out, uint16(u))
	case u <= math.MaxUint32:
		w.out = append(w.out, msgpcode.Uint32)
		w.out = binary.BigEndian.AppendUint32(w.out, uint32(u))
	default:
		w.out = append(w.out, msgpcode.Uint64)
		w.out = binary.BigEndian.AppendUint64(w.out, u)
	}
}

// exactFloat reports whether f, the float64 nearest a JSON number literal
// written with a fraction or exponent, carries the value the literal names
// whenever that value is an integer in the 64-bit range, the values an
// integer-valued receiver could hold exactly. Fractions and integers
// outside that range round to float64 over both codecs, so they pass.
func exactFloat(literal string, f float64) bool {
	integer, ok := integerLiteral(literal)
	if !ok {
		return true
	}
	i, err := strconv.ParseInt(integer, 10, 64)
	if err == nil {
		matched := f >= math.MinInt64 && f < math.MaxInt64 && int64(f) == i
		return matched
	}
	u, err := strconv.ParseUint(integer, 10, 64)
	if err == nil {
		matched := f >= 0 && f < math.MaxUint64 && uint64(f) == u
		return matched
	}
	return true
}

// integerLiteral returns, in decimal, the integer a JSON number literal
// denotes when it denotes a non-zero integer of at most 20 digits, the most
// a 64-bit integer has. It works on the literal's digits, so an exponent of
// any size costs nothing.
func integerLiteral(literal string) (string, bool) {
	sign, s := "", literal
	rest, ok := strings.CutPrefix(s, "-")
	if ok {
		sign, s = "-", rest
	}
	exponent := 0
	i := strings.IndexAny(s, "eE")
	if i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil || e > 1<<20 || e < -(1<<20) {
			return "", false // no 20-digit integer has an exponent this large
		}
		exponent, s = e, s[:i]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return "", false // zero, which float64 holds exactly
	}
	// The value is significant × 10^shift.
	shift := exponent - len(fraction) + len(digits) - len(significant)
	if shift < 0 || len(significant)+shift > 20 {
		return "", false
	}
	text := sign + significant + strings.Repeat("0", shift)
	return text, true
}

func (jsonCodec) Decode(data []byte, v any) error {
	text, err := jsonText(data)
	if err != nil {
		err = fmt.Errorf("msgpack JSON document: %w", err)
		return err
	}
	err = json.Unmarshal(text, v)
	return err
}

// jsonText returns the JSON text of the MessagePack document data.
func jsonText(data []byte) ([]byte, error) {
	r := limit.NewReader(data)
	dec := wire.GetDecoder()
	defer wire.PutDecoder(dec)
	dec.Reset(r)
	// JSON is the longer form of most documents.
	w := textWriter{dec: dec, out: make([]byte, 0, 2*len(data))}
	err := w.value()
	if err != nil {
		return nil, err
	}
	rLen := r.Len()
	if rLen != 0 {
		err = fmt.Errorf("trailing data")
		return nil, err
	}
	if w.formErr != nil {
		return nil, w.formErr
	}
	return w.out, nil
}

// textWriter writes a MessagePack document as the JSON text json.Marshal would
// write for its values. dec must read a limit.Reader: the reader checks each
// value's header as PeekCode takes its first byte, so the nesting this recurses
// on and the lengths it allocates for are already within bounds.
type textWriter struct {
	dec *wire.Decoder
	out []byte
	raw []byte // the last binary value
	// formErr is the first value JSON has no form for. Reading goes on, because
	// damage to the document is reported ahead of it.
	formErr error
}

func (w *textWriter) value() error {
	c, err := w.dec.PeekCode()
	if err != nil {
		return err
	}
	switch {
	case msgpcode.IsFixedArray(c) || c == msgpcode.Array16 || c == msgpcode.Array32:
		err = w.array()
		return err
	case msgpcode.IsFixedMap(c) || c == msgpcode.Map16 || c == msgpcode.Map32:
		err = w.object()
		return err
	case msgpcode.IsString(c):
		err = w.string()
		return err
	case msgpcode.IsBin(c):
		err = w.binary()
		return err
	case msgpcode.IsExt(c):
		err = w.timestamp()
		return err
	case c >= msgpcode.Float && c <= msgpcode.Int64, msgpcode.IsFixedNum(c):
		err = w.number(c)
		return err
	}
	// nil, a boolean, or a code MessagePack doesn't define, which fails.
	constant, err := w.dec.DecodeInterface()
	if err != nil {
		return err
	}
	w.marshal(constant)
	return nil
}

// number writes the number whose code is c.
func (w *textWriter) number(c byte) error {
	switch {
	case c == msgpcode.Float:
		f, err := w.dec.DecodeFloat32()
		if err != nil {
			return err
		}
		w.float(float64(f), 32)
	case c == msgpcode.Double:
		f, err := w.dec.DecodeFloat64()
		if err != nil {
			return err
		}
		w.float(f, 64)
	case c >= msgpcode.Uint8 && c <= msgpcode.Uint64:
		u, err := w.dec.DecodeUint64()
		if err != nil {
			return err
		}
		w.out = strconv.AppendUint(w.out, u, 10)
	default:
		i, err := w.dec.DecodeInt64()
		if err != nil {
			return err
		}
		w.out = strconv.AppendInt(w.out, i, 10)
	}
	return nil
}

func (w *textWriter) array() error {
	n, err := w.dec.DecodeArrayLen()
	if err != nil {
		return err
	}
	w.out = append(w.out, '[')
	for i := range n {
		if i > 0 {
			w.out = append(w.out, ',')
		}
		err = w.value()
		if err != nil {
			return err
		}
	}
	w.out = append(w.out, ']')
	return nil
}

func (w *textWriter) object() error {
	n, err := w.dec.DecodeMapLen()
	if err != nil {
		return err
	}
	w.out = append(w.out, '{')
	for i := range n {
		if i > 0 {
			w.out = append(w.out, ',')
		}
		c, err := w.dec.PeekCode()
		if err != nil {
			return err
		}
		if !msgpcode.IsString(c) {
			err = fmt.Errorf("map key is not a JSON string")
			return err
		}
		err = w.string()
		if err != nil {
			return err
		}
		w.out = append(w.out, ':')
		err = w.value()
		if err != nil {
			return err
		}
	}
	w.out = append(w.out, '}')
	return nil
}

func (w *textWriter) string() error {
	n, err := w.dec.DecodeBytesLen()
	if err != nil {
		return err
	}
	start := len(w.out)
	w.out = append(w.out, '"')
	w.out = slices.Grow(w.out, n+1)
	w.out = w.out[:start+1+n]
	content := w.out[start+1:]
	err = w.dec.ReadFull(content)
	if err != nil {
		return err
	}
	if !utf8.Valid(content) {
		err = fmt.Errorf("invalid UTF-8 string")
		return err
	}
	if isPlain(content) {
		w.out = append(w.out, '"')
		return nil
	}
	text := string(content)
	w.out = w.out[:start]
	w.marshal(text)
	return nil
}

// isPlain reports whether json.Marshal writes s, which is valid UTF-8, between
// quotes as it is. It escapes what HTML and JavaScript would read, U+2028 and
// U+2029 included.
func isPlain(s []byte) bool {
	for i, b := range s {
		switch {
		case b < ' ', b == '"', b == '\\', b == '<', b == '>', b == '&':
			return false
		case b == 0xe2 && s[i+1] == 0x80 && s[i+2]&^1 == 0xa8:
			return false
		}
	}
	return true
}

func (w *textWriter) binary() error {
	n, err := w.dec.DecodeBytesLen()
	if err != nil {
		return err
	}
	w.raw = slices.Grow(w.raw[:0], n)[:n]
	err = w.dec.ReadFull(w.raw)
	if err != nil {
		return err
	}
	w.out = append(w.out, '"')
	w.out = base64.StdEncoding.AppendEncode(w.out, w.raw)
	w.out = append(w.out, '"')
	return nil
}

// timestamp reads an extension. Timestamps have a standard JSON form. Decoding
// them explicitly means arbitrary process-global native extension callbacks
// never run.
func (w *textWriter) timestamp() error {
	at, err := w.dec.DecodeTime()
	if err != nil {
		return err
	}
	w.marshal(at.UTC())
	return nil
}

// float writes f, which has the given size in bits, as encoding/json does.
func (w *textWriter) float(f float64, bits int) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		w.marshal(f) // refuses it
		return
	}
	format := byte('f')
	size := math.Abs(f)
	tiny, huge := 1e-6, 1e21
	if bits == 32 {
		tiny, huge = float64(float32(tiny)), float64(float32(huge))
	}
	if size != 0 && (size < tiny || size >= huge) {
		format = 'e'
	}
	start := len(w.out)
	w.out = strconv.AppendFloat(w.out, f, format, -1, bits)
	// AppendFloat writes two digits of an exponent at least: 1e-09 for 1e-9.
	last := len(w.out) - 1
	if format == 'e' && w.out[last-1] == '0' && w.out[last-3] == 'e' {
		w.out = slices.Delete(w.out, last-1, last)
	}
	// A MessagePack float stays a float in JSON syntax, so an integer
	// target refuses 1000.0 over this codec as it does over JSON. -0
	// is how encoding/json writes a negative-zero float64, which this
	// codec encodes as a float.
	text := w.out[start:]
	if !bytes.ContainsAny(text, ".e") && string(text) != "-0" {
		w.out = append(w.out, ".0"...)
	}
}

// marshal writes v through encoding/json.
func (w *textWriter) marshal(v any) {
	text, err := json.Marshal(v)
	if err != nil {
		if w.formErr == nil {
			w.formErr = err
		}
		return
	}
	w.out = append(w.out, text...)
}
