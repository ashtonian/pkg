package msgpackjson

import (
	"encoding/json"
	"errors"
	"unicode/utf16"
	"unicode/utf8"
)

// errJSONSyntax marks JSON text that is not one valid value.
var errJSONSyntax = errors.New("invalid JSON text")

// appendJSONText writes the value a JSON document holds: what a MarshalJSON
// method returned, or a json.RawMessage. MessagePack puts a container's
// count ahead of its members, so one pass checks the text and counts every
// container and a second writes it.
func (e *encoder) appendJSONText(doc []byte) error {
	e.counts = e.counts[:0]
	start := skipSpace(doc, 0)
	end, err := e.countJSON(doc, start, e.depth)
	rest := skipSpace(doc, end)
	if err == nil && rest != len(doc) {
		err = errJSONSyntax
	}
	if errors.Is(err, errJSONSyntax) {
		err = jsonSyntaxError(doc)
	}
	if err != nil {
		return err
	}
	writer := jsonWriter{doc: doc, counts: e.counts, out: e.buf}
	_, err = writer.value(start)
	e.buf = writer.out
	return err
}

// jsonSyntaxError describes invalid JSON text in encoding/json's words.
func jsonSyntaxError(doc []byte) error {
	var raw json.RawMessage
	err := json.Unmarshal(doc, &raw)
	if err == nil {
		err = errJSONSyntax
	}
	return err
}

// countJSON checks the value at doc[i], appends the count of every container
// in it to counts in the order they open, and returns the index after it.
func (e *encoder) countJSON(doc []byte, i, depth int) (int, error) {
	if i >= len(doc) {
		return i, errJSONSyntax
	}
	switch doc[i] {
	case '{', '[':
		end, err := e.countMembers(doc, i, depth)
		return end, err
	case '"':
		end, err := scanJSONString(doc, i)
		return end, err
	case 't':
		end, err := scanLiteral(doc, i, "true")
		return end, err
	case 'f':
		end, err := scanLiteral(doc, i, "false")
		return end, err
	case 'n':
		end, err := scanLiteral(doc, i, "null")
		return end, err
	default:
		end, ok := scanNumber(doc, i)
		if !ok {
			return i, errJSONSyntax
		}
		return end, nil
	}
}

func (e *encoder) countMembers(doc []byte, i, depth int) (int, error) {
	if depth == maxJSONDepth {
		return i, errNesting
	}
	object := doc[i] == '{'
	closing := byte(']')
	if object {
		closing = '}'
	}
	index := len(e.counts)
	e.counts = append(e.counts, 0)
	i = skipSpace(doc, i+1)
	if i < len(doc) && doc[i] == closing {
		i++
		return i, nil
	}
	for {
		if object {
			if i >= len(doc) || doc[i] != '"' {
				return i, errJSONSyntax
			}
			end, err := scanJSONString(doc, i)
			if err != nil {
				return i, err
			}
			i = skipSpace(doc, end)
			if i >= len(doc) || doc[i] != ':' {
				return i, errJSONSyntax
			}
			i = skipSpace(doc, i+1)
		}
		end, err := e.countJSON(doc, i, depth+1)
		if err != nil {
			return i, err
		}
		e.counts[index]++
		i = skipSpace(doc, end)
		if i >= len(doc) {
			return i, errJSONSyntax
		}
		switch doc[i] {
		case closing:
			i++
			return i, nil
		case ',':
			i = skipSpace(doc, i+1)
		default:
			return i, errJSONSyntax
		}
	}
}

func skipSpace(doc []byte, i int) int {
	for i < len(doc) && (doc[i] == ' ' || doc[i] == '\n' || doc[i] == '\t' || doc[i] == '\r') {
		i++
	}
	return i
}

func scanLiteral(doc []byte, i int, literal string) (int, error) {
	end := i + len(literal)
	if end > len(doc) || string(doc[i:end]) != literal {
		return i, errJSONSyntax
	}
	return end, nil
}

// scanJSONString checks the string at doc[i] and returns the index after it.
func scanJSONString(doc []byte, i int) (int, error) {
	for i++; i < len(doc); i++ {
		c := doc[i]
		switch {
		case c == '"':
			i++
			return i, nil
		case c < ' ':
			return i, errJSONSyntax
		case c != '\\':
			continue
		}
		i++
		if i >= len(doc) {
			return i, errJSONSyntax
		}
		switch doc[i] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		case 'u':
			_, ok := hexRune(doc, i+1)
			if !ok {
				return i, errJSONSyntax
			}
			i += 4
		default:
			return i, errJSONSyntax
		}
	}
	return i, errJSONSyntax
}

// hexRune reads the four hexadecimal digits of a \u escape at doc[i].
func hexRune(doc []byte, i int) (rune, bool) {
	if i+4 > len(doc) {
		return 0, false
	}
	var r rune
	for _, c := range doc[i : i+4] {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c -= 'a' - 10
		case c >= 'A' && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}

// scanNumber returns the index after the number at doc[i], and whether one
// is there.
func scanNumber[Text []byte | string](doc Text, i int) (int, bool) {
	if i < len(doc) && doc[i] == '-' {
		i++
	}
	whole := scanDigits(doc, i)
	if whole == i || (doc[i] == '0' && whole > i+1) {
		return i, false
	}
	i = whole
	if i < len(doc) && doc[i] == '.' {
		fraction := scanDigits(doc, i+1)
		if fraction == i+1 {
			return i, false
		}
		i = fraction
	}
	if i < len(doc) && (doc[i] == 'e' || doc[i] == 'E') {
		i++
		if i < len(doc) && (doc[i] == '+' || doc[i] == '-') {
			i++
		}
		exponent := scanDigits(doc, i)
		if exponent == i {
			return i, false
		}
		i = exponent
	}
	return i, true
}

func scanDigits[Text []byte | string](doc Text, i int) int {
	for i < len(doc) && doc[i] >= '0' && doc[i] <= '9' {
		i++
	}
	return i
}

// jsonWriter writes JSON text countJSON has checked.
type jsonWriter struct {
	doc    []byte
	counts []int
	out    []byte
}

// value writes the value at doc[i] and returns the index after it. Only a
// number MessagePack cannot hold fails.
func (w *jsonWriter) value(i int) (int, error) {
	switch w.doc[i] {
	case '{':
		w.out = appendMapHead(w.out, w.counts[0])
		end, err := w.members(i, true)
		return end, err
	case '[':
		w.out = appendArrayHead(w.out, w.counts[0])
		end, err := w.members(i, false)
		return end, err
	case '"':
		end := w.text(i)
		return end, nil
	case 't':
		w.out = append(w.out, codeTrue)
		i += len("true")
		return i, nil
	case 'f':
		w.out = append(w.out, codeFalse)
		i += len("false")
		return i, nil
	case 'n':
		w.out = append(w.out, codeNil)
		i += len("null")
		return i, nil
	default:
		end, _ := scanNumber(w.doc, i)
		out, err := appendNumber(w.out, string(w.doc[i:end]))
		w.out = out
		return end, err
	}
}

func (w *jsonWriter) members(i int, object bool) (int, error) {
	count := w.counts[0]
	w.counts = w.counts[1:]
	i = skipSpace(w.doc, i+1)
	for range count {
		if object {
			i = w.text(i)
			colon := skipSpace(w.doc, i)
			i = skipSpace(w.doc, colon+1)
		}
		end, err := w.value(i)
		if err != nil {
			return end, err
		}
		i = skipSpace(w.doc, end)
		if w.doc[i] == ',' {
			i = skipSpace(w.doc, i+1)
		}
	}
	i++
	return i, nil
}

// text writes the string at doc[i] and returns the index after it.
func (w *jsonWriter) text(i int) int {
	start := i + 1
	end := start
	escaped := false
	for w.doc[end] != '"' {
		if w.doc[end] == '\\' {
			escaped = true
			end++
		}
		end++
	}
	content := w.doc[start:end]
	if escaped {
		content = unescape(content)
	}
	w.out = appendText(w.out, content)
	end++
	return end
}

// unescape returns the text of a checked JSON string's content.
func unescape(content []byte) []byte {
	text := make([]byte, 0, len(content))
	for i := 0; i < len(content); i++ {
		if content[i] != '\\' {
			text = append(text, content[i])
			continue
		}
		i++
		switch content[i] {
		case 'b':
			text = append(text, '\b')
		case 'f':
			text = append(text, '\f')
		case 'n':
			text = append(text, '\n')
		case 'r':
			text = append(text, '\r')
		case 't':
			text = append(text, '\t')
		case 'u':
			r, _ := hexRune(content, i+1)
			i += 4
			if utf16.IsSurrogate(r) {
				pair := rune(utf8.RuneError)
				if i+2 < len(content) && content[i+1] == '\\' && content[i+2] == 'u' {
					low, _ := hexRune(content, i+3)
					pair = utf16.DecodeRune(r, low)
				}
				if pair != utf8.RuneError {
					i += 6
				}
				r = pair
			}
			text = utf8.AppendRune(text, r)
		default:
			text = append(text, content[i])
		}
	}
	return text
}
