package core

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// Key is a row's key: one value per key column, in the order the resource
// declares its key columns. A one-column key holds one value.
type Key []any

// KeyText is a key's text, as includes and facets name a row by it: a
// one-column key's value as text, a longer key the compact JSON array of
// its values' texts (`["w1","a"]`). Over the canonical values of string,
// UUID and integer columns — as NormalizeScalar gives them, or as the
// database casts them to text — two keys have one text exactly when the
// database holds them equal; KeyTextOf gives any key that text.
//
// The array is the text PostgreSQL's array_to_json and SQLite's json_array
// write, so a statement can name a row by the same text: only `"`, `\` and
// control characters are escaped, the latter as \b, \f, \n, \r, \t or
// \u00xx.
func KeyText(key Key) string {
	texts := make([]string, len(key))
	for i, v := range key {
		texts[i] = keyValueText(v)
	}
	keyText := joinKeyTexts(texts)
	return keyText
}

// NormalizeKey is key with each value in its column's canonical form,
// paired by position with types: read as the database holds it
// (StoredValue), so a driver.Valuer stands for the value it writes, then
// normalized as its column's type (NormalizeScalar). It is the one rule a
// key is bound and compared by — an update's target, the owner of the
// relation rows it writes, a relation's member, a key set's key — so two
// spellings of one key (an int32 and a uint64, a UUID in either case) name
// one row wherever they are bound. A key of another number of values than
// types is an error; a value that is NULL, of no scalar type (IsKeyType)
// or one its column's type cannot hold is a *KeyValueError naming its
// position.
func NormalizeKey(types []TypeInfo, key Key) (Key, error) {
	if len(key) != len(types) {
		err := fmt.Errorf("%d values for the %d key columns", len(key), len(types))
		return nil, err
	}
	out := make(Key, len(key))
	for i, v := range key {
		n, err := normalizeKeyValue(types[i], v)
		if err != nil {
			keyErr := &KeyValueError{Index: i, Err: err}
			return nil, keyErr
		}
		out[i] = n
	}
	return out, nil
}

// KeyValueError is a key value NormalizeKey refuses: Index is its position
// in the key, which a caller names its column by.
type KeyValueError struct {
	Index int
	Err   error
}

func (e *KeyValueError) Error() string {
	msg := fmt.Sprintf("key value %d: %v", e.Index, e.Err)
	return msg
}

func (e *KeyValueError) Unwrap() error { return e.Err }

// normalizeKeyValue is one value of a key in its column's canonical form
// (NormalizeKey): a database enum's (t.Enum) one of its labels.
func normalizeKeyValue(t TypeInfo, v any) (any, error) {
	if !IsKeyType(t.Type) {
		err := fmt.Errorf("a %s value is no key value", t.Type)
		return nil, err
	}
	stored, _, err := StoredValue(v)
	if err != nil {
		return nil, err
	}
	// NULL is nil here, which NormalizeScalar refuses for every key type.
	normalized, err := NormalizeScalar(t.Type, t.NumberKind, stored)
	if err != nil || t.Enum == nil {
		return normalized, err
	}
	_, err = ScalarOf(t, normalized)
	if err != nil {
		return nil, err
	}
	return normalized, nil
}

// KeyTextOf is KeyText of key, each value read as its column's type,
// paired by position with types: the canonical text (CanonicalText) of
// each value of the key NormalizeKey gives. Two keys a database holds have
// one text exactly when it holds them equal, and it is the text a
// statement names their row by. PostgreSQL holds a timestamp at the
// microsecond, so a key bound there is held as filter's
// Dialect.StoredKeyValue gives it.
func KeyTextOf(types []TypeInfo, key Key) (string, error) {
	normalized, err := NormalizeKey(types, key)
	if err != nil {
		valueErr, ok := errors.AsType[*KeyValueError](err)
		if ok && len(key) == 1 {
			return "", valueErr.Err
		}
		return "", err
	}
	text, err := NormalizedKeyText(types, normalized)
	if err != nil {
		return "", err
	}
	return text, nil
}

// NormalizedKeyText is KeyTextOf of key, a key NormalizeKey gave for types,
// read without normalizing it again: a caller that holds a key normalized,
// to bind or order it, names it by the text KeyTextOf gives it.
func NormalizedKeyText(types []TypeInfo, key Key) (string, error) {
	if len(key) != len(types) {
		err := fmt.Errorf("%d values for the %d key columns", len(key), len(types))
		return "", err
	}
	texts := make([]string, len(key))
	for i, v := range key {
		text, err := normalizedText(types[i], v)
		if err != nil {
			err = fmt.Errorf("key value %d: %w", i, err)
			return "", err
		}
		texts[i] = text
	}
	text := joinKeyTexts(texts)
	return text, nil
}

// normalizedText is the text of a normalized key value n of type t
// (CanonicalText), written as its Scalar writes it (Scalar.CanonicalText).
// An interval's Scalar is its IntervalKey, which spells no text, so its
// text is the canonical text NormalizeScalar wrote.
func normalizedText(t TypeInfo, n any) (string, error) {
	interval, isText := n.(string)
	if isText && t.Type == FieldTypeInterval {
		return interval, nil
	}
	s, ok := normalizedScalar(t.Type, n)
	if !ok {
		err := fmt.Errorf("%s value %s has no canonical text", t.Type, gowalker.TypeText(reflect.TypeOf(n)))
		return "", err
	}
	sCanonicalText, err := s.CanonicalText(t)
	return sCanonicalText, err
}

func joinKeyTexts(texts []string) string {
	if len(texts) == 1 {
		keyTexts := texts[0]
		return keyTexts
	}
	var b strings.Builder
	b.WriteByte('[')
	for i, text := range texts {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSONText(&b, text)
	}
	b.WriteByte(']')
	keyTexts := b.String()
	return keyTexts
}

func keyValueText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		valueText := string(x)
		return valueText
	case fmt.Stringer:
		valueText := x.String()
		return valueText
	default:
		valueText := fmt.Sprintf("%v", v)
		return valueText
	}
}

func writeJSONText(b *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\b':
			b.WriteString(`\b`)
		case c == '\f':
			b.WriteString(`\f`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < 0x20:
			b.WriteString(`\u00`)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
}
