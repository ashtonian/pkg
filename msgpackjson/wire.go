package msgpackjson

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"time"
	"unicode/utf8"
)

// errTruncated reports a document that ends inside a value, or a length
// header that promises more than the document holds.
var errTruncated = fmt.Errorf("truncated: %w", io.ErrUnexpectedEOF)

// MessagePack's format bytes, and the operands the fix formats pack into
// their low bits.
const (
	codePositiveHigh  = 0x7f
	codeFixMap        = 0x80
	codeFixMapHigh    = 0x8f
	codeFixArray      = 0x90
	codeFixArrayHigh  = 0x9f
	codeFixString     = 0xa0
	codeFixStringHigh = 0xbf
	codeNil           = 0xc0
	codeFalse         = 0xc2
	codeTrue          = 0xc3
	codeBinary8       = 0xc4
	codeBinary16      = 0xc5
	codeBinary32      = 0xc6
	codeExt8          = 0xc7
	codeExt16         = 0xc8
	codeExt32         = 0xc9
	codeFloat32       = 0xca
	codeFloat64       = 0xcb
	codeUint8         = 0xcc
	codeUint16        = 0xcd
	codeUint32        = 0xce
	codeUint64        = 0xcf
	codeInt8          = 0xd0
	codeInt16         = 0xd1
	codeInt32         = 0xd2
	codeInt64         = 0xd3
	codeFixExt1       = 0xd4
	codeFixExt2       = 0xd5
	codeFixExt4       = 0xd6
	codeFixExt8       = 0xd7
	codeFixExt16      = 0xd8
	codeString8       = 0xd9
	codeString16      = 0xda
	codeString32      = 0xdb
	codeArray16       = 0xdc
	codeArray32       = 0xdd
	codeMap16         = 0xde
	codeMap32         = 0xdf
	codeNegativeLow   = 0xe0

	fixContainerMax = 0x0f
	fixStringMax    = 0x1f
)

// timestampExtension is the extension type MessagePack reserves for times,
// -1, as the byte that carries it.
const timestampExtension = 0xff

// The seconds of the first and last instant RFC 3339 can write in UTC: a
// time outside them has no JSON form.
const (
	minTimestamp = -62167219200
	maxTimestamp = 253402300799
)

type wireKind uint8

const (
	wireInvalid wireKind = iota
	wireNil
	wireBool
	wireInt
	wireUint
	wireFloat32
	wireFloat64
	wireString
	wireBinary
	wireExtension
	wireArray
	wireMap
)

// head is the start of one value: its kind and either the scalar it holds
// (a bool as 0 or 1, an integer in two's complement, a float's bits) or the
// count of what follows: bytes, elements or members.
type head struct {
	kind wireKind
	n    uint64
}

// operands lists the formats from 0xc0 to 0xdf, the ones that don't pack
// their operand into the format byte: the kind, and the bytes the operand
// takes.
var operands = [...]struct { //nolint:gochecknoglobals // a constant table
	kind  wireKind
	width uint8
}{
	0:                      {wireNil, 0}, // codeNil
	codeFalse - codeNil:    {wireBool, 0},
	codeTrue - codeNil:     {wireBool, 0},
	codeBinary8 - codeNil:  {wireBinary, 1},
	codeBinary16 - codeNil: {wireBinary, 2},
	codeBinary32 - codeNil: {wireBinary, 4},
	codeExt8 - codeNil:     {wireExtension, 1},
	codeExt16 - codeNil:    {wireExtension, 2},
	codeExt32 - codeNil:    {wireExtension, 4},
	codeFloat32 - codeNil:  {wireFloat32, 4},
	codeFloat64 - codeNil:  {wireFloat64, 8},
	codeUint8 - codeNil:    {wireUint, 1},
	codeUint16 - codeNil:   {wireUint, 2},
	codeUint32 - codeNil:   {wireUint, 4},
	codeUint64 - codeNil:   {wireUint, 8},
	codeInt8 - codeNil:     {wireInt, 1},
	codeInt16 - codeNil:    {wireInt, 2},
	codeInt32 - codeNil:    {wireInt, 4},
	codeInt64 - codeNil:    {wireInt, 8},
	codeFixExt1 - codeNil:  {wireExtension, 0},
	codeFixExt2 - codeNil:  {wireExtension, 0},
	codeFixExt4 - codeNil:  {wireExtension, 0},
	codeFixExt8 - codeNil:  {wireExtension, 0},
	codeFixExt16 - codeNil: {wireExtension, 0},
	codeString8 - codeNil:  {wireString, 1},
	codeString16 - codeNil: {wireString, 2},
	codeString32 - codeNil: {wireString, 4},
	codeArray16 - codeNil:  {wireArray, 2},
	codeArray32 - codeNil:  {wireArray, 4},
	codeMap16 - codeNil:    {wireMap, 2},
	codeMap32 - codeNil:    {wireMap, 4},
}

// readHead reads the head at pos and returns the position after it. The
// count it returns is what the document claims: only check compares it with
// what the document holds.
func readHead(data []byte, pos int) (head, int, error) {
	if pos >= len(data) {
		return head{}, pos, errTruncated
	}
	code := data[pos]
	pos++
	switch {
	case code <= codePositiveHigh:
		h := head{kind: wireUint, n: uint64(code)}
		return h, pos, nil
	case code >= codeNegativeLow:
		h := head{kind: wireInt, n: uint64(int64(int8(code)))}
		return h, pos, nil
	case code <= codeFixMapHigh:
		h := head{kind: wireMap, n: uint64(code & fixContainerMax)}
		return h, pos, nil
	case code <= codeFixArrayHigh:
		h := head{kind: wireArray, n: uint64(code & fixContainerMax)}
		return h, pos, nil
	case code <= codeFixStringHigh:
		h := head{kind: wireString, n: uint64(code & fixStringMax)}
		return h, pos, nil
	}
	format := operands[code-codeNil]
	width := int(format.width)
	if width > len(data)-pos {
		return head{}, pos, errTruncated
	}
	h := head{kind: format.kind}
	operand := data[pos : pos+width]
	switch width {
	case 0:
		switch format.kind {
		case wireInvalid:
			err := fmt.Errorf("format byte 0x%02x is not MessagePack", code)
			return head{}, pos, err
		case wireBool:
			h.n = uint64(code - codeFalse)
		case wireExtension:
			h.n = 1 << (code - codeFixExt1)
		}
	case 1:
		h.n = uint64(operand[0])
	case 2:
		h.n = uint64(binary.BigEndian.Uint16(operand))
	case 4:
		h.n = uint64(binary.BigEndian.Uint32(operand))
	default:
		h.n = binary.BigEndian.Uint64(operand)
	}
	if format.kind == wireInt {
		unused := 64 - 8*width
		h.n = uint64(int64(h.n<<unused) >> unused)
	}
	pos += width
	return h, pos, nil
}

// skip returns the position after the value at pos, in a document check has
// accepted.
func skip(data []byte, pos int) int {
	for pending := uint64(1); pending > 0; pending-- {
		h, next, err := readHead(data, pos)
		if err != nil {
			end := len(data)
			return end
		}
		pos = next
		switch h.kind {
		case wireString, wireBinary:
			pos += int(h.n)
		case wireExtension:
			pos += 1 + int(h.n)
		case wireArray:
			pending += h.n
		case wireMap:
			pending += 2 * h.n
		}
	}
	return pos
}

func appendInt(buf []byte, i int64) []byte {
	switch {
	case i >= 0:
		buf = appendUint(buf, uint64(i))
	case i >= -32:
		buf = append(buf, byte(i))
	case i >= math.MinInt8:
		buf = append(buf, codeInt8, byte(i))
	case i >= math.MinInt16:
		buf = binary.BigEndian.AppendUint16(append(buf, codeInt16), uint16(i))
	case i >= math.MinInt32:
		buf = binary.BigEndian.AppendUint32(append(buf, codeInt32), uint32(i))
	default:
		buf = binary.BigEndian.AppendUint64(append(buf, codeInt64), uint64(i))
	}
	return buf
}

func appendUint(buf []byte, u uint64) []byte {
	if u <= codePositiveHigh {
		buf = append(buf, byte(u))
		return buf
	}
	if u <= math.MaxUint32 {
		buf = appendCount(buf, int64(u), codeUint8, codeUint16, codeUint32)
		return buf
	}
	buf = binary.BigEndian.AppendUint64(append(buf, codeUint64), u)
	return buf
}

func appendFloat(buf []byte, f float64) []byte {
	buf = binary.BigEndian.AppendUint64(append(buf, codeFloat64), math.Float64bits(f))
	return buf
}

// appendCount writes n, at most 32 bits, after the format byte of the
// smallest width that holds it. Arrays and maps have no 8-bit form.
func appendCount(buf []byte, n int64, code8, code16, code32 byte) []byte {
	switch {
	case n <= math.MaxUint8 && code8 != 0:
		buf = append(buf, code8, byte(n))
	case n <= math.MaxUint16:
		buf = binary.BigEndian.AppendUint16(append(buf, code16), uint16(n))
	default:
		buf = binary.BigEndian.AppendUint32(append(buf, code32), uint32(n))
	}
	return buf
}

func appendStringHead(buf []byte, n int) []byte {
	if n <= fixStringMax {
		buf = append(buf, codeFixString|byte(n))
		return buf
	}
	buf = appendCount(buf, int64(n), codeString8, codeString16, codeString32)
	return buf
}

func appendArrayHead(buf []byte, n int) []byte {
	if n <= fixContainerMax {
		buf = append(buf, codeFixArray|byte(n))
		return buf
	}
	buf = appendCount(buf, int64(n), 0, codeArray16, codeArray32)
	return buf
}

func appendMapHead(buf []byte, n int) []byte {
	if n <= fixContainerMax {
		buf = append(buf, codeFixMap|byte(n))
		return buf
	}
	buf = appendCount(buf, int64(n), 0, codeMap16, codeMap32)
	return buf
}

func appendBinary(buf, value []byte) []byte {
	buf = appendCount(buf, int64(len(value)), codeBinary8, codeBinary16, codeBinary32)
	buf = append(buf, value...)
	return buf
}

// appendString writes s, each byte that is not UTF-8 replaced by U+FFFD as
// encoding/json replaces it.
func appendString(buf []byte, s string) []byte {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	buf = appendStringHead(buf, len(s))
	buf = append(buf, s...)
	return buf
}

// appendText is appendString for text held as bytes.
func appendText(buf, text []byte) []byte {
	if !utf8.Valid(text) {
		buf = appendString(buf, string(text))
		return buf
	}
	buf = appendStringHead(buf, len(text))
	buf = append(buf, text...)
	return buf
}

// appendTimestamp writes t as the timestamp extension, in the shortest of
// its three forms: 32-bit seconds, 34-bit seconds with nanoseconds, or
// 64-bit seconds with nanoseconds.
func appendTimestamp(buf []byte, t time.Time) []byte {
	seconds, nanoseconds := t.Unix(), uint64(t.Nanosecond())
	switch {
	case seconds>>34 != 0:
		buf = append(buf, codeExt8, 12, timestampExtension)
		buf = binary.BigEndian.AppendUint32(buf, uint32(nanoseconds))
		buf = binary.BigEndian.AppendUint64(buf, uint64(seconds))
	case nanoseconds != 0 || seconds > math.MaxUint32:
		buf = append(buf, codeFixExt8, timestampExtension)
		buf = binary.BigEndian.AppendUint64(buf, nanoseconds<<34|uint64(seconds))
	default:
		buf = append(buf, codeFixExt4, timestampExtension)
		buf = binary.BigEndian.AppendUint32(buf, uint32(seconds))
	}
	return buf
}

// readTimestamp returns the time a timestamp extension's data holds, in UTC.
func readTimestamp(data []byte) (time.Time, error) {
	var seconds int64
	var nanoseconds uint64
	switch len(data) {
	case 4:
		seconds = int64(binary.BigEndian.Uint32(data))
	case 8:
		packed := binary.BigEndian.Uint64(data)
		seconds, nanoseconds = int64(packed&(1<<34-1)), packed>>34
	case 12:
		nanoseconds = uint64(binary.BigEndian.Uint32(data))
		seconds = int64(binary.BigEndian.Uint64(data[4:]))
	default:
		err := fmt.Errorf("timestamp of %d bytes", len(data))
		return time.Time{}, err
	}
	if nanoseconds >= uint64(time.Second) || seconds < minTimestamp || seconds > maxTimestamp {
		err := fmt.Errorf("timestamp of %d seconds and %d nanoseconds has no JSON form", seconds, nanoseconds)
		return time.Time{}, err
	}
	t := time.Unix(seconds, int64(nanoseconds)).UTC()
	return t, nil
}
