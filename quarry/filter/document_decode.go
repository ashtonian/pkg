package filter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ashtonian/pkg/quarry/core"
)

// DecodeDocument reads data, JSON text, as every reader of a document reads
// it: empty text, text of white space alone and JSON null are the JSON
// null document. The Document holds a copy of data.
//
// It accepts the text encoding/json's Decoder decodes, with its numbers as
// json.Number: one JSON value, of at most 10,000 nested objects and arrays,
// and whatever follows it unread, so "01" is 0 and "truex" true, as the
// Decoder reads them; a string's bytes that are not UTF-8, and an escaped
// surrogate that is not half of a pair, read as U+FFFD. Its error names
// the offset of the text it refuses.
func DecodeDocument(data []byte) (Document, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return Document{}, nil
	}
	document, err := readDocumentText(string(data))
	return document, err
}

// DecodeDocumentString is DecodeDocument of text, which the Document shares
// rather than copies: text and the values it holds as they are written are
// read in place. Where reading it takes more than text holds — a string
// written with escapes, a number written other than canonically — the
// Document holds a copy of text beside what reading it adds.
func DecodeDocumentString(text string) (Document, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return Document{}, nil
	}
	documentString, err := readDocumentText(text)
	return documentString, err
}

// maxDocumentDepth is the most objects and arrays a document nests, as
// encoding/json's decoder bounds them.
const maxDocumentDepth = 10_000

// maxDocumentBytes is the most a Document holds, its text and its arena:
// entries address it by uint32. It is above jsonb's limit of 256 MiB, so a
// document a database holds is never refused here.
const maxDocumentBytes = math.MaxUint32

// Parsers kept between reads hold at most these many entries and arena
// bytes; a larger document's parser is left to the collector, so a pooled
// parser never pins more than a few MiB.
const (
	maxPooledNodes = 1 << 16
	maxPooledArena = 1 << 20
)

//nolint:gochecknoglobals // scratch parsers reused across reads, as encoding/json pools its encoders; no read sees another's state
var documentParsers = sync.Pool{New: func() any {
	p := new(documentParser)
	return p
}}

// documentParser reads one JSON text into a Document's entries. It is
// pooled, so a write that reads a document allocates the Document alone.
type documentParser struct {
	text string
	pos  int
	// depth is how many objects and arrays enclose the value being read.
	depth int
	// nodes are the document's entries as they are laid out: the root's,
	// then each container's run of members or elements as it closes.
	nodes []node
	// pending are the members and elements of the containers being read,
	// innermost last.
	pending []node
	arena   []byte
}

var errDocumentEnd = errors.New("unexpected end of JSON input")

func readDocumentText(text string) (Document, error) {
	if uint64(len(text)) > maxDocumentBytes {
		err := fmt.Errorf("decode document: %d bytes, above the %d a document holds", len(text), uint64(maxDocumentBytes))
		return Document{}, err
	}
	p, _ := documentParsers.Get().(*documentParser)
	defer p.release()
	p.text = text
	p.nodes = append(p.nodes, node{}) // the root's, filled in once it is read
	// What follows the value is not read, as encoding/json's Decoder reads
	// one value.
	root, err := p.value()
	if err != nil {
		err = fmt.Errorf("decode document: %w", err)
		return Document{}, err
	}
	p.nodes[0] = root
	data := text
	if len(p.arena) > 0 {
		if uint64(len(text))+uint64(len(p.arena)) > maxDocumentBytes {
			err = fmt.Errorf("decode document: %d bytes read, above the %d a document holds", len(text)+len(p.arena), uint64(maxDocumentBytes))
			return Document{}, err
		}
		var b strings.Builder
		b.Grow(len(text) + len(p.arena))
		b.WriteString(text)
		b.Write(p.arena)
		data = b.String()
	}
	doc := Document{data: data, nodes: slices.Clone(p.nodes), text: uint32(len(text))}
	return doc, nil
}

// release returns p to the pool, emptied, unless it grew past what a pooled
// parser keeps.
func (p *documentParser) release() {
	if cap(p.nodes) > maxPooledNodes || cap(p.pending) > maxPooledNodes || cap(p.arena) > maxPooledArena {
		return
	}
	*p = documentParser{nodes: p.nodes[:0], pending: p.pending[:0], arena: p.arena[:0]}
	documentParsers.Put(p)
}

func isJSONSpace(c byte) bool {
	ok := c == ' ' || c == '\t' || c == '\n' || c == '\r'
	return ok
}

func (p *documentParser) skipSpace() {
	for p.pos < len(p.text) && isJSONSpace(p.text[p.pos]) {
		p.pos++
	}
}

// refuse is the error for the byte at offset at, which the text holds where
// context says it may not.
func (p *documentParser) refuse(at int, context string) error {
	err := fmt.Errorf("invalid character %s %s at offset %d", quoteChar(p.text[at]), context, at)
	return err
}

// quoteChar quotes c as encoding/json's errors do.
func quoteChar(c byte) string {
	switch c {
	case '\'':
		return `'\''`
	case '"':
		return `'"'`
	}
	s := strconv.Quote(string(rune(c)))
	char := "'" + s[1:len(s)-1] + "'"
	return char
}

// value reads the value at p.pos.
func (p *documentParser) value() (node, error) {
	p.skipSpace()
	if p.pos >= len(p.text) {
		return node{}, errDocumentEnd
	}
	c := p.text[p.pos]
	switch {
	case c == '{':
		container, err := p.container(nodeObject)
		return container, err
	case c == '[':
		container, err := p.container(nodeArray)
		return container, err
	case c == '"':
		at, n, err := p.string()
		s := node{kind: nodeString, at: at, n: n}
		return s, err
	case c == 't':
		literal, err := p.literal("true", nodeTrue)
		return literal, err
	case c == 'f':
		literal, err := p.literal("false", nodeFalse)
		return literal, err
	case c == 'n':
		literal, err := p.literal("null", nodeNull)
		return literal, err
	case c == '-' || isDigit(c):
		number, err := p.number()
		return number, err
	}
	err := p.refuse(p.pos, "looking for beginning of value")
	return node{}, err
}

func isDigit(c byte) bool {
	ok := '0' <= c && c <= '9'
	return ok
}

// container reads an object or an array. Its members or elements are read
// onto pending, then laid out as one run of entries when it closes: an
// object's sorted by key, a duplicated key keeping its last value.
func (p *documentParser) container(kind nodeKind) (node, error) {
	start := p.pos
	p.pos++
	p.depth++
	if p.depth > maxDocumentDepth {
		err := p.refuse(start, "exceeded max depth")
		return node{}, err
	}
	mark := len(p.pending)
	closing, after := byte(']'), "after array element"
	if kind == nodeObject {
		closing, after = '}', "after object key:value pair"
	}
	p.skipSpace()
	if p.pos < len(p.text) && p.text[p.pos] == closing {
		p.pos++
	} else {
		for {
			v, err := p.containedValue(kind)
			if err != nil {
				return node{}, err
			}
			p.pending = append(p.pending, v)
			p.skipSpace()
			if p.pos >= len(p.text) {
				return node{}, errDocumentEnd
			}
			c := p.text[p.pos]
			p.pos++
			if c == closing {
				break
			}
			if c != ',' {
				err = p.refuse(p.pos-1, after)
				return node{}, err
			}
		}
	}
	p.depth--
	run := p.pending[mark:]
	if kind == nodeObject {
		run = p.members(run)
	}
	first := len(p.nodes)
	p.nodes = append(p.nodes, run...)
	p.pending = p.pending[:mark]
	n := node{kind: kind, at: uint32(first), n: uint32(len(run)), value: uint64(start)<<32 | uint64(p.pos-start)}
	return n, nil
}

// containedValue reads an array's next element, or an object's next member
// with its key.
func (p *documentParser) containedValue(kind nodeKind) (node, error) {
	if kind == nodeArray {
		containedValue, err := p.value()
		return containedValue, err
	}
	p.skipSpace()
	if p.pos >= len(p.text) {
		return node{}, errDocumentEnd
	}
	if p.text[p.pos] != '"' {
		err := p.refuse(p.pos, "looking for beginning of object key string")
		return node{}, err
	}
	keyAt, keyLen, err := p.string()
	if err != nil {
		return node{}, err
	}
	p.skipSpace()
	if p.pos >= len(p.text) {
		return node{}, errDocumentEnd
	}
	if p.text[p.pos] != ':' {
		err = p.refuse(p.pos, "after object key")
		return node{}, err
	}
	p.pos++
	v, err := p.value()
	if err != nil {
		return node{}, err
	}
	p.setKey(&v, keyAt, keyLen)
	return v, nil
}

// setKey gives member v the key at data[at:at+n], recording a key too long
// for keyLen in the arena.
func (p *documentParser) setKey(v *node, at, n uint32) {
	if n <= math.MaxUint16 {
		v.keyAt, v.keyLen = at, uint16(n)
		return
	}
	v.flags |= keyLong
	v.keyAt = p.arenaOffset()
	p.arena = appendUint32(p.arena, at)
	p.arena = appendUint32(p.arena, n)
}

func appendUint32(b []byte, v uint32) []byte {
	b = append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	return b
}

// arenaOffset is the offset in data of the arena's next byte.
func (p *documentParser) arenaOffset() uint32 {
	arenaOffset := uint32(len(p.text) + len(p.arena))
	return arenaOffset
}

// span is data[at:at+n] while the document is read: the text's, or the
// arena's, copied.
func (p *documentParser) span(at, n uint32) string {
	if int(at) < len(p.text) {
		span := p.text[at : at+n]
		return span
	}
	at -= uint32(len(p.text))
	span := string(p.arena[at : at+n])
	return span
}

func (p *documentParser) key(v *node) string {
	if v.flags&keyLong == 0 {
		key := p.span(v.keyAt, uint32(v.keyLen))
		return key
	}
	record := p.span(v.keyAt, 8)
	key := p.span(uint32At(record, 0), uint32At(record, 4))
	return key
}

// members sorts an object's members by key, stably, and keeps the last of
// a duplicated key's, as encoding/json and jsonb keep it. Members written
// in key order, as encoding/json writes a map's, are left as they are.
func (p *documentParser) members(run []node) []node {
	byKey := func(a, b node) int {
		compare := strings.Compare(p.key(&a), p.key(&b))
		return compare
	}
	if !slices.IsSortedFunc(run, byKey) {
		slices.SortStableFunc(run, byKey)
	}
	kept := run[:0]
	for i := range run {
		matched := i+1 < len(run) && p.key(&run[i]) == p.key(&run[i+1])
		if matched {
			continue
		}
		kept = append(kept, run[i])
	}
	return kept
}

// literal reads true, false or null.
func (p *documentParser) literal(word string, kind nodeKind) (node, error) {
	for i := 1; i < len(word); i++ {
		at := p.pos + i
		if at >= len(p.text) {
			return node{}, errDocumentEnd
		}
		if p.text[at] != word[i] {
			err := p.refuse(at, fmt.Sprintf("in literal %s (expecting %s)", word, quoteChar(word[i])))
			return node{}, err
		}
	}
	p.pos += len(word)
	n := node{kind: kind}
	return n, nil
}

// string reads the string whose opening quote is at p.pos: the span of its
// unescaped text, the text's own when it holds it as it is written, and
// the arena's otherwise. Bytes that are not UTF-8 read as U+FFFD, and so
// does an escaped surrogate that is not half of a pair, as encoding/json
// reads them.
func (p *documentParser) string() (uint32, uint32, error) {
	start := p.pos + 1
	i := start
	for i < len(p.text) {
		c := p.text[i]
		if c == '"' {
			p.pos = i + 1
			n := uint32(start)
			count := uint32(i - start)
			return n, count, nil
		}
		if c == '\\' || c < 0x20 || c >= utf8.RuneSelf {
			unescaped, pUnescaped, err := p.unescaped(start, i)
			return unescaped, pUnescaped, err
		}
		i++
	}
	return 0, 0, errDocumentEnd
}

// unescaped reads the rest of the string started at start from i, the
// first byte that may not read as itself.
func (p *documentParser) unescaped(start, i int) (uint32, uint32, error) {
	// out is the arena offset of the unescaped text once it differs from
	// the string's text, which until then is copied from start.
	out, from := -1, start
	diverge := func(at int) {
		if out < 0 {
			out = len(p.arena)
		}
		p.arena = append(p.arena, p.text[from:at]...)
	}
	for i < len(p.text) {
		c := p.text[i]
		switch {
		case c == '"':
			p.pos = i + 1
			if out < 0 {
				n := uint32(start)
				count := uint32(i - start)
				return n, count, nil
			}
			p.arena = append(p.arena, p.text[from:i]...)
			n := uint32(len(p.text) + out)
			count := uint32(len(p.arena) - out)
			return n, count, nil
		case c == '\\':
			diverge(i)
			next, err := p.escape(i)
			if err != nil {
				return 0, 0, err
			}
			i, from = next, next
		case c < 0x20:
			err := p.refuse(i, "in string literal")
			return 0, 0, err
		case c < utf8.RuneSelf:
			i++
		default:
			r, size := utf8.DecodeRuneInString(p.text[i:])
			if r == utf8.RuneError && size == 1 {
				diverge(i)
				p.arena = utf8.AppendRune(p.arena, unicode.ReplacementChar)
				from = i + 1
			}
			i += size
		}
	}
	return 0, 0, errDocumentEnd
}

// escape appends the character the escape at i writes to the arena, and is
// the offset after it.
func (p *documentParser) escape(i int) (int, error) {
	if i+1 >= len(p.text) {
		return 0, errDocumentEnd
	}
	c := p.text[i+1]
	switch c {
	case '"', '\\', '/':
		p.arena = append(p.arena, c)
	case 'b':
		p.arena = append(p.arena, '\b')
	case 'f':
		p.arena = append(p.arena, '\f')
	case 'n':
		p.arena = append(p.arena, '\n')
	case 'r':
		p.arena = append(p.arena, '\r')
	case 't':
		p.arena = append(p.arena, '\t')
	case 'u':
		r, err := p.hex4(i + 2)
		if err != nil {
			return 0, err
		}
		next := i + 6
		if utf16.IsSurrogate(r) {
			r2, ok := p.escapedHex4(next)
			pair := utf16.DecodeRune(r, r2)
			r = unicode.ReplacementChar
			if ok && pair != unicode.ReplacementChar {
				r, next = pair, next+6
			}
		}
		p.arena = utf8.AppendRune(p.arena, r)
		return next, nil
	default:
		err := p.refuse(i+1, "in string escape code")
		return 0, err
	}
	escape := i + 2
	return escape, nil
}

// hex4 reads the four hexadecimal digits of a \u escape at at.
func (p *documentParser) hex4(at int) (rune, error) {
	var r rune
	for k := at; k < at+4; k++ {
		if k >= len(p.text) {
			return 0, errDocumentEnd
		}
		d, ok := hexDigit(p.text[k])
		if !ok {
			err := p.refuse(k, `in \u hexadecimal character escape`)
			return 0, err
		}
		r = r<<4 | d
	}
	return r, nil
}

// escapedHex4 reads a \u escape at at, ok false when there is none: the
// second half of a surrogate pair, if it follows.
func (p *documentParser) escapedHex4(at int) (rune, bool) {
	if at+6 > len(p.text) || p.text[at] != '\\' || p.text[at+1] != 'u' {
		return 0, false
	}
	var r rune
	for k := at + 2; k < at+6; k++ {
		d, ok := hexDigit(p.text[k])
		if !ok {
			return 0, false
		}
		r = r<<4 | d
	}
	return r, true
}

func hexDigit(c byte) (rune, bool) {
	switch {
	case '0' <= c && c <= '9':
		n := rune(c - '0')
		return n, true
	case 'a' <= c && c <= 'f':
		n := rune(c-'a') + 10
		return n, true
	case 'A' <= c && c <= 'F':
		n := rune(c-'A') + 10
		return n, true
	}
	return 0, false
}

// number reads the JSON number at p.pos and reads its value: its canonical
// decimal text and the number core.CompareNumbers reads it as.
func (p *documentParser) number() (node, error) {
	start := p.pos
	i := start
	if p.text[i] == '-' {
		i++
	}
	if i >= len(p.text) {
		return node{}, errDocumentEnd
	}
	c := p.text[i]
	switch {
	case c == '0':
		i++
	case isDigit(c):
		i = p.digits(i)
	default:
		err := p.refuse(i, "in numeric literal")
		return node{}, err
	}
	if i < len(p.text) && p.text[i] == '.' {
		i++
		if i >= len(p.text) {
			return node{}, errDocumentEnd
		}
		if !isDigit(p.text[i]) {
			err := p.refuse(i, "after decimal point in numeric literal")
			return node{}, err
		}
		i = p.digits(i)
	}
	if i < len(p.text) && (p.text[i] == 'e' || p.text[i] == 'E') {
		i++
		if i < len(p.text) && (p.text[i] == '+' || p.text[i] == '-') {
			i++
		}
		if i >= len(p.text) {
			return node{}, errDocumentEnd
		}
		if !isDigit(p.text[i]) {
			err := p.refuse(i, "in exponent of numeric literal")
			return node{}, err
		}
		i = p.digits(i)
	}
	p.pos = i
	number := p.numberValue(start, p.text[start:i])
	return number, nil
}

func (p *documentParser) digits(i int) int {
	for i < len(p.text) && isDigit(p.text[i]) {
		i++
	}
	return i
}

// numberValue is the entry of the number literal text written at start:
// its canonical decimal text, where it has one, as its span, found in the
// text where the text holds it, and the number core.CompareNumbers reads it
// as: an integer exactly within int64 or uint64, any other as the float64
// nearest it, none beyond float64's range.
func (p *documentParser) numberValue(start int, text string) node {
	n := node{kind: nodeNumber}
	canonical, err := core.ParseDecimal(text)
	if err != nil { // more digits than a decimal holds: no integer within 64 bits
		n.at, n.n = uint32(start), uint32(len(text))
		f, err := strconv.ParseFloat(text, 64)
		if err == nil {
			n.flags, n.value = numberFloat, math.Float64bits(f)
		}
		return n
	}
	n.flags = numberDecimal
	n.at, n.n = p.decimalSpan(start, text, canonical)
	if !strings.Contains(canonical, ".") {
		i, err := strconv.ParseInt(canonical, 10, 64)
		if err == nil {
			n.flags, n.value = n.flags|numberInt, uint64(i)
			return n
		}
		u, err := strconv.ParseUint(canonical, 10, 64)
		if err == nil {
			n.flags, n.value = n.flags|numberUint, u
			return n
		}
	}
	f, err := strconv.ParseFloat(canonical, 64)
	if err == nil {
		n.flags, n.value = n.flags|numberFloat, math.Float64bits(f)
	}
	return n
}

// decimalSpan is where data holds canonical, the decimal text of the number
// text written at start: within it where it holds it, as "1.5" within
// "1.50", and in the arena otherwise.
func (p *documentParser) decimalSpan(start int, text, canonical string) (uint32, uint32) {
	k := strings.Index(text, canonical)
	if k >= 0 {
		n := uint32(start + k)
		count := uint32(len(canonical))
		return n, count
	}
	at := p.arenaOffset()
	p.arena = append(p.arena, canonical...)
	n := uint32(len(canonical))
	return at, n
}

// decodeJSON decodes text as encoding/json decodes a document, numbers as
// json.Number: the generic tree a reader that needs one is given.
func decodeJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out any
	err := dec.Decode(&out)
	if err != nil {
		err = fmt.Errorf("decode document: %w", err)
		return nil, err
	}
	return out, nil
}
