package canonical

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// scannedDepth is the most levels inForm follows below a document's own; one
// nested deeper is left to Decode, which bounds it.
const scannedDepth = 1000

// inForm reports whether text is a document in its form already, read in
// one pass that decodes nothing: the text quarry stored, which most calls
// hold. It decides nothing Text does not: false says only that text has to
// be decoded, as a document spelled otherwise, text that is no JSON, and a
// string holding an escape are.
func inForm(text string) bool {
	s := formScan{text: text}
	ok := s.value(0) && s.at == len(text) && utf8.ValidString(text)
	return ok
}

// formScan reads text from at, each method moving past what it names or
// reporting false.
type formScan struct {
	text string
	at   int
}

func (s *formScan) value(depth int) bool {
	if depth > scannedDepth || s.at == len(s.text) {
		return false
	}
	switch s.text[s.at] {
	case '{':
		ok := s.object(depth)
		return ok
	case '[':
		ok := s.array(depth)
		return ok
	case '"':
		_, ok := s.str()
		return ok
	case 't':
		ok := s.literal("true")
		return ok
	case 'f':
		ok := s.literal("false")
		return ok
	case 'n':
		ok := s.literal("null")
		return ok
	}
	ok := s.number()
	return ok
}

// object reads an object whose names ascend, so none is there twice.
func (s *formScan) object(depth int) bool {
	s.at++
	if s.literal("}") {
		return true
	}
	last := ""
	for first := true; ; first = false {
		name, ok := s.str()
		if !ok || !first && name <= last {
			return false
		}
		last = name
		if !s.literal(":") || !s.value(depth+1) {
			return false
		}
		if s.literal("}") {
			return true
		}
		if !s.literal(",") {
			return false
		}
	}
}

func (s *formScan) array(depth int) bool {
	s.at++
	if s.literal("]") {
		return true
	}
	for {
		if !s.value(depth + 1) {
			return false
		}
		if s.literal("]") {
			return true
		}
		if !s.literal(",") {
			return false
		}
	}
}

func (s *formScan) literal(text string) bool {
	if !strings.HasPrefix(s.text[s.at:], text) {
		return false
	}
	s.at += len(text)
	return true
}

// str reads a string none of whose characters encoding/json escapes.
func (s *formScan) str() (string, bool) {
	if !s.literal(`"`) {
		return "", false
	}
	start := s.at
	for ; s.at < len(s.text); s.at++ {
		c := s.text[s.at]
		switch {
		case c == '"':
			held := s.text[start:s.at]
			s.at++
			return held, true
		case c < ' ', c == '\\', c == '<', c == '>', c == '&':
			return "", false
		case c == lineSeparator[0]:
			rest := s.text[s.at:]
			if strings.HasPrefix(rest, lineSeparator) || strings.HasPrefix(rest, paragraphSeparator) {
				return "", false
			}
		}
	}
	return "", false
}

// The two characters past ASCII that encoding/json escapes.
const (
	lineSeparator      = "\u2028"
	paragraphSeparator = "\u2029"
)

func (s *formScan) number() bool {
	start := s.at
	integer := true
	for ; s.at < len(s.text); s.at++ {
		c := s.text[s.at]
		if '0' <= c && c <= '9' || c == '-' && s.at == start {
			continue
		}
		if !strings.ContainsRune("+-.eE", rune(c)) {
			break
		}
		integer = false
	}
	literal := s.text[start:s.at]
	digits := strings.TrimPrefix(literal, "-")
	if integer && digits != "" && digits[0] != '0' && len(digits) <= maxPaddedZeros {
		return true
	}
	ok := json.Valid([]byte(literal)) && string(numberForm(json.Number(literal))) == literal
	return ok
}
