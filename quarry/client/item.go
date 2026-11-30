package client

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
)

// ErrKeyValue reports a key value no item path can carry: no value at all,
// a value of a type with no text, a non-finite float, or a value whose text
// is "", "." or "..", which URL parsing drops from a path. It wraps the
// cause.
var ErrKeyValue = errors.New("client: a key value no path segment carries")

// ItemPath is the path of the row key names below its collection's path: a
// segment per key value, in key order, each escaped on its own
// (url.PathEscape), so ItemPath("w1", "a/b") is "w1/a%2Fb" and a slash in a
// value stays in its segment. A request to the collection's path, a slash
// and ItemPath reaches the item route the server registers with
// quarryhttp.ItemPattern.
//
// Each value is written as the server reads its column's text
// (quarry.Resource.ParseKey): a string as itself, an integer in decimal, a
// float as its JSON number, a bool as true or false, a Quoted value as its
// value, and a value with a MarshalText method (a UUID, a decimal, a
// time.Time) as the text it marshals. A pointer is refused, nil or not:
// pass the value it points to.
func ItemPath(key ...any) (string, error) {
	if len(key) == 0 {
		err := fmt.Errorf("%w: a key has a value per key column", ErrKeyValue)
		return "", err
	}
	segments := make([]string, len(key))
	for i, v := range key {
		text, err := keyText(v)
		if err != nil {
			err = fmt.Errorf("key value %d: %w", i, err)
			return "", err
		}
		switch text {
		case "", ".", "..":
			err = fmt.Errorf("key value %d: %w: %q", i, ErrKeyValue, text)
			return "", err
		}
		segments[i] = url.PathEscape(text)
	}
	itemPath := strings.Join(segments, "/")
	return itemPath, nil
}

// quoted is a Quoted of any scalar type.
type quoted interface{ quotedValue() any }

func (q Quoted[T]) quotedValue() any { return q.Value }

func keyText(v any) (string, error) {
	// Before the interface cases: a nil pointer's value MarshalText method
	// panics, and a pointer is refused whatever it points to.
	kind := reflect.ValueOf(v).Kind()
	if kind == reflect.Pointer {
		err := fmt.Errorf("%w: a pointer has no key text; pass the value it points to", ErrKeyValue)
		return "", err
	}
	switch v := v.(type) {
	case quoted:
		text, err := keyText(v.quotedValue())
		return text, err
	case encoding.TextMarshaler:
		text, err := v.MarshalText()
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrKeyValue, err)
			return "", err
		}
		s := string(text)
		return s, nil
	}
	rv := reflect.ValueOf(v)
	rvKind := rv.Kind()
	switch rvKind {
	case reflect.String:
		text := rv.String()
		return text, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		text := strconv.FormatInt(rv.Int(), 10)
		return text, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		text := strconv.FormatUint(rv.Uint(), 10)
		return text, nil
	case reflect.Float32, reflect.Float64:
		// encoding/json writes the shortest text at the value's own
		// precision and refuses NaN and the infinities.
		text, err := json.Marshal(v)
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrKeyValue, err)
			return "", err
		}
		s := string(text)
		return s, nil
	case reflect.Bool:
		text := strconv.FormatBool(rv.Bool())
		return text, nil
	}
	if !rv.IsValid() {
		err := fmt.Errorf("%w: nil has no key text", ErrKeyValue)
		return "", err
	}
	// The kind, not the type: an unnamed struct type's text holds its tags,
	// and this package, importing only the standard library, has no
	// gowalker.TypeText to leave them out.
	err := fmt.Errorf("%w: a %s value has no key text", ErrKeyValue, rv.Kind())
	return "", err
}
