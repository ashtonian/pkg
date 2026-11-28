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

	"github.com/ashtonian/pkg/parse/core"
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
	if len(bytes.TrimSpace(data)) == 0 {
		return Document{}, nil
	}
	return readDocumentText(string(data))
}

// DecodeDocumentString is DecodeDocument of text, which the Document shares
// rather than copies: text and the values it holds as they are written are
// read in place. Where reading it takes more than text holds — a string
// written with escapes, a number written other than canonically — the
// Document holds a copy of text beside what reading it adds.
func DecodeDocumentString(text string) (Document, error) {
	if strings.TrimSpace(text) == "" {
		return Document{}, nil
	}
	return readDocumentText(text)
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

var documentParsers = sync.Pool{New: func() any { return new(documentParser) }} //nolint:gochecknoglobals // scratch parsers reused across reads, as encoding/json pools its encoders; no read sees another's state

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
		return Document{}, fmt.Errorf("decode document: %d bytes, above the %d a document holds", len(text), uint64(maxDocumentBytes))
	}
	p, _ := documentParsers.Get().(*documentParser)
	defer p.release()
	p.text = text
	p.nodes = append(p.nodes, node{}) // the root's, filled in once it is read
	// What follows the value is not read, as encoding/json's Decoder reads
	// one value.
	root, err := p.value()
	if err != nil {
		return Document{}, fmt.Errorf("decode document: %w", err)
	}
	p.nodes[0] = root
	data := text
	if len(p.arena) > 0 {
		if uint64(len(text))+uint64(len(p.arena)) > maxDocumentBytes {
			return Document{}, fmt.Errorf("decode document: %d bytes read, above the %d a document holds", len(text)+len(p.arena), uint64(maxDocumentBytes))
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

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func (p *documentParser) skipSpace() {
	for p.pos < len(p.text) && isJSONSpace(p.text[p.pos]) {
		p.pos++
	}
}

// refuse is the error for the byte at offset at, which the text holds where
// context says it may not.
func (p *documentParser) refuse(at int, context string) error {
	return fmt.Errorf("invalid character %s %s at offset %d", quoteChar(p.text[at]), context, at)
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
	return "'" + s[1:len(s)-1] + "'"
}

// value reads the value at p.pos.
func (p *documentParser) value() (node, error) {
	p.skipSpace()
	if p.pos >= len(p.text) {
		return node{}, errDocumentEnd
	}
	switch c := p.text[p.pos]; {
	case c == '{':
		return p.container(nodeObject)
	case c == '[':
		return p.container(nodeArray)
	case c == '"':
		at, n, err := p.string()
		s := node{kind: nodeString, at: at, n: n}
		return s, err
	case c == 't':
		return p.literal("true", nodeTrue)
	case c == 'f':
		return p.literal("false", nodeFalse)
	case c == 'n':
		return p.literal("null", nodeNull)
	case c == '-' || isDigit(c):
		return p.number()
	}
	return node{}, p.refuse(p.pos, "looking for beginning of value")
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// container reads an object or an array. Its members or elements are read
// onto pending, then laid out as one run of entries when it closes: an
// object's sorted by key, a duplicated key keeping its last value.
func (p *documentParser) container(kind nodeKind) (node, error) {
	start := p.pos
	p.pos++
	p.depth++
	if p.depth > maxDocumentDepth {
		return node{}, p.refuse(start, "exceeded max depth")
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
				return node{}, p.refuse(p.pos-1, after)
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
		return p.value()
	}
	p.skipSpace()
	if p.pos >= len(p.text) {
		return node{}, errDocumentEnd
	}
	if p.text[p.pos] != '"' {
		return node{}, p.refuse(p.pos, "looking for beginning of object key string")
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
		return node{}, p.refuse(p.pos, "after object key")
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
	return append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

// arenaOffset is the offset in data of the arena's next byte.
func (p *documentParser) arenaOffset() uint32 { return uint32(len(p.text) + len(p.arena)) }

// span is data[at:at+n] while the document is read: the text's, or the
// arena's, copied.
func (p *documentParser) span(at, n uint32) string {
	if int(at) < len(p.text) {
		return p.text[at : at+n]
	}
	at -= uint32(len(p.text))
	return string(p.arena[at : at+n])
}

func (p *documentParser) key(v *node) string {
	if v.flags&keyLong == 0 {
		return p.span(v.keyAt, uint32(v.keyLen))
	}
	record := p.span(v.keyAt, 8)
	return p.span(uint32At(record, 0), uint32At(record, 4))
}

// members sorts an object's members by key, stably, and keeps the last of
// a duplicated key's, as encoding/json and jsonb keep it. Members written
// in key order, as encoding/json writes a map's, are left as they are.
func (p *documentParser) members(run []node) []node {
	byKey := func(a, b node) int { return strings.Compare(p.key(&a), p.key(&b)) }
	if !slices.IsSortedFunc(run, byKey) {
		slices.SortStableFunc(run, byKey)
	}
	kept := run[:0]
	for i := range run {
		if i+1 < len(run) && p.key(&run[i]) == p.key(&run[i+1]) {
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
			return node{}, p.refuse(at, fmt.Sprintf("in literal %s (expecting %s)", word, quoteChar(word[i])))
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
			return uint32(start), uint32(i - start), nil
		}
		if c == '\\' || c < 0x20 || c >= utf8.RuneSelf {
			return p.unescaped(start, i)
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
				return uint32(start), uint32(i - start), nil
			}
			p.arena = append(p.arena, p.text[from:i]...)
			return uint32(len(p.text) + out), uint32(len(p.arena) - out), nil
		case c == '\\':
			diverge(i)
			next, err := p.escape(i)
			if err != nil {
				return 0, 0, err
			}
			i, from = next, next
		case c < 0x20:
			return 0, 0, p.refuse(i, "in string literal")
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
	switch c := p.text[i+1]; c {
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
		return 0, p.refuse(i+1, "in string escape code")
	}
	return i + 2, nil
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
			return 0, p.refuse(k, `in \u hexadecimal character escape`)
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
		return rune(c - '0'), true
	case 'a' <= c && c <= 'f':
		return rune(c-'a') + 10, true
	case 'A' <= c && c <= 'F':
		return rune(c-'A') + 10, true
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
	switch c := p.text[i]; {
	case c == '0':
		i++
	case isDigit(c):
		i = p.digits(i)
	default:
		return node{}, p.refuse(i, "in numeric literal")
	}
	if i < len(p.text) && p.text[i] == '.' {
		i++
		if i >= len(p.text) {
			return node{}, errDocumentEnd
		}
		if !isDigit(p.text[i]) {
			return node{}, p.refuse(i, "after decimal point in numeric literal")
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
			return node{}, p.refuse(i, "in exponent of numeric literal")
		}
		i = p.digits(i)
	}
	p.pos = i
	return p.numberValue(start, p.text[start:i]), nil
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
		return uint32(start + k), uint32(len(canonical))
	}
	at := p.arenaOffset()
	p.arena = append(p.arena, canonical...)
	return at, uint32(len(canonical))
}

// decodeJSON decodes text as encoding/json decodes a document, numbers as
// json.Number: the generic tree a reader that needs one is given.
func decodeJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out any
	err := dec.Decode(&out)
	if err != nil {
		return nil, fmt.Errorf("decode document: %w", err)
	}
	return out, nil
}
