package msgpack

import (
	"encoding/base64"
	"math"
	"strconv"
	"time"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// appendJSONValue writes the checked value at pos as JSON text, the form a
// json.RawMessage holds and an UnmarshalJSON method reads, and returns the
// position after the value.
func appendJSONValue(buf, data []byte, pos int) ([]byte, int) {
	h, next, err := readHead(data, pos)
	if err != nil {
		end := len(data)
		return buf, end
	}
	switch h.kind {
	case wireArray:
		buf = append(buf, '[')
		for i := range h.n {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf, next = appendJSONValue(buf, data, next)
		}
		buf = append(buf, ']')
		return buf, next
	case wireMap:
		buf = append(buf, '{')
		for i := range h.n {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf, next = appendJSONValue(buf, data, next)
			buf = append(buf, ':')
			buf, next = appendJSONValue(buf, data, next)
		}
		buf = append(buf, '}')
		return buf, next
	case wireString, wireBinary, wireExtension:
		text, end := readText(data, next, h)
		buf = appendJSONString(buf, text)
		return buf, end
	default:
		buf = appendJSONScalar(buf, h)
		return buf, next
	}
}

func appendJSONScalar(buf []byte, h head) []byte {
	switch h.kind {
	case wireBool:
		buf = strconv.AppendBool(buf, h.n != 0)
	case wireInt:
		buf = strconv.AppendInt(buf, int64(h.n), 10)
	case wireUint:
		buf = strconv.AppendUint(buf, h.n, 10)
	case wireFloat32:
		f := math.Float32frombits(uint32(h.n))
		buf = appendFloatLiteral(buf, float64(f), 32)
	case wireFloat64:
		f := math.Float64frombits(h.n)
		buf = appendFloatLiteral(buf, f, 64)
	default:
		buf = append(buf, "null"...)
	}
	return buf
}

// readText returns the text a string, binary or time value has in a JSON
// document, and the position after the value: a string's own bytes, which
// alias data, base64 or RFC 3339. pos is the position after its head.
func readText(data []byte, pos int, h head) ([]byte, int) {
	length := int(h.n)
	switch h.kind {
	case wireBinary:
		end := pos + length
		text := base64.StdEncoding.AppendEncode(nil, data[pos:end])
		return text, end
	case wireExtension:
		end := pos + 1 + length
		t, err := readTimestamp(data[pos+1 : end])
		if err != nil {
			return nil, end
		}
		text := t.AppendFormat(nil, time.RFC3339Nano)
		return text, end
	default:
		end := pos + length
		text := data[pos:end]
		return text, end
	}
}

// appendJSONString quotes text as encoding/json does, its HTML escapes
// included.
func appendJSONString(buf, text []byte) []byte {
	buf = append(buf, '"')
	start := 0
	for i := 0; i < len(text); {
		c := text[i]
		if c < utf8.RuneSelf {
			if c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			buf = append(buf, text[start:i]...)
			buf = appendEscape(buf, c)
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRune(text[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			buf = append(buf, text[start:i]...)
			buf = append(buf, `�`...)
			start = i + size
		case r == ' ' || r == ' ':
			// Valid JSON, but JavaScript once refused them in a literal.
			buf = append(buf, text[start:i]...)
			buf = append(buf, `\u202`...)
			buf = append(buf, hexDigits[r&0xf])
			start = i + size
		}
		i += size
	}
	buf = append(buf, text[start:]...)
	buf = append(buf, '"')
	return buf
}

func appendEscape(buf []byte, c byte) []byte {
	switch c {
	case '"', '\\':
		buf = append(buf, '\\', c)
	case '\b':
		buf = append(buf, `\b`...)
	case '\f':
		buf = append(buf, `\f`...)
	case '\n':
		buf = append(buf, `\n`...)
	case '\r':
		buf = append(buf, `\r`...)
	case '\t':
		buf = append(buf, `\t`...)
	default:
		buf = append(buf, `\u00`...)
		buf = append(buf, hexDigits[c>>4], hexDigits[c&0xf])
	}
	return buf
}
