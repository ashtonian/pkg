package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// jsonParser parses .json config files: one JSON object, read as
// encoding/json reads it, keeping what a plain decode into map[string]any
// loses. An integer decodes as an integer, as it does from YAML, rather than
// as a float64 that cannot hold every int64. A key set twice in one object
// fails rather than the last one silently winning. An error opens with the
// line it is on, so the file's ParseError names it.
type jsonParser struct{}

// jsonMaxDepth bounds nesting, and with it the reader's recursion: not every
// supported Go release's decoder bounds it for the token API.
const jsonMaxDepth = 1000

var errJSONEnd = errors.New("unexpected end of JSON input")

func (jsonParser) Unmarshal(b []byte) (map[string]any, error) {
	v, err := readJSON(b, jsonReader.document)
	if err != nil {
		return nil, err
	}
	entries := v.(map[string]any)
	return entries, nil
}

// parseJSON reads b as one JSON value of any kind — a format:"json" field's
// string — as jsonParser reads a file.
func parseJSON(b []byte) (any, error) {
	v, err := readJSON(b, jsonReader.only)
	return v, err
}

func readJSON[T any](b []byte, read func(jsonReader) (T, error)) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := read(jsonReader{dec: dec})
	if err != nil {
		err = fmt.Errorf("line %d: %w", jsonLine(b, dec.InputOffset()), err)
		return nil, err
	}
	return v, nil
}

func (jsonParser) Marshal(m map[string]any) ([]byte, error) {
	data, err := json.Marshal(m)
	return data, err
}

type jsonReader struct {
	dec *json.Decoder
}

// document reads the one object a file holds, and nothing after it.
func (r jsonReader) document() (map[string]any, error) {
	v, err := r.only()
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		err = errors.New("a config file holds a JSON object")
		return nil, err
	}
	return m, nil
}

// only reads one value, and nothing after it.
func (r jsonReader) only() (any, error) {
	v, err := r.value(0)
	if err != nil {
		return nil, err
	}
	_, err = r.dec.Token()
	if !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		err = errors.New("data after the JSON value")
		return nil, err
	}
	return v, nil
}

// token is the next token, where the input may not end.
func (r jsonReader) token() (json.Token, error) {
	tok, err := r.dec.Token()
	if err == io.EOF {
		return nil, errJSONEnd
	}
	return tok, err
}

func (r jsonReader) value(depth int) (any, error) {
	if depth >= jsonMaxDepth {
		err := fmt.Errorf("JSON nested more than %d deep", jsonMaxDepth)
		return nil, err
	}
	tok, err := r.token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '{' {
			var object map[string]any
			object, err = r.object(depth)
			return object, err
		}
		if t == '[' {
			var array []any
			array, err = r.array(depth)
			return array, err
		}
		err = fmt.Errorf("unexpected %q", rune(t))
		return nil, err
	case json.Number:
		var number any
		number, err = jsonNumber(t)
		return number, err
	default: // string, bool, nil
		return t, nil
	}
}

func (r jsonReader) object(depth int) (map[string]any, error) {
	m := map[string]any{}
	for r.dec.More() {
		tok, err := r.token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			err = fmt.Errorf("unexpected %v where an object key belongs", tok)
			return nil, err
		}
		_, dup := m[key]
		if dup {
			err = fmt.Errorf("key %q is set twice in one object", key)
			return nil, err
		}
		m[key], err = r.value(depth + 1)
		if err != nil {
			return nil, err
		}
	}
	_, err := r.token() // the closing brace
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (r jsonReader) array(depth int) ([]any, error) {
	list := []any{}
	for r.dec.More() {
		v, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	_, err := r.token() // the closing bracket
	if err != nil {
		return nil, err
	}
	return list, nil
}

// jsonNumber is n as the YAML parser would type it: int when it is an
// integer that fits, int64 or uint64 when it is one that does not, float64
// for decimal or exponent notation. Larger integer literals are refused.
func jsonNumber(n json.Number) (any, error) {
	s := string(n)
	i, err := strconv.ParseInt(s, 10, 64)
	if err == nil {
		if int64(int(i)) == i {
			number := int(i)
			return number, nil
		}
		return i, nil
	}
	u, err := strconv.ParseUint(s, 10, 64)
	if err == nil {
		return u, nil
	}
	if !strings.ContainsAny(s, ".eE") {
		err = errors.New("integer out of range")
		return nil, err
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		err = errors.New("number out of range")
		return nil, err
	}
	return f, nil
}

// jsonLine is the line of the token the decoder failed on, or failed after:
// where the last token it returned ends (off), past the separators that
// follow. A SyntaxError's own offset is not used; Go releases place it
// differently.
func jsonLine(b []byte, off int64) int {
	i := int(min(max(off, 0), int64(len(b))))
	for i < len(b) && strings.IndexByte(" \t\r\n,:", b[i]) >= 0 {
		i++
	}
	line := bytes.Count(b[:i], []byte("\n")) + 1
	return line
}
