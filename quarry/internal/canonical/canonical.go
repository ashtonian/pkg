// Package canonical is the one form two stored values of one value share.
// SQLite's dialect stores every document and array in it, so a UNIQUE
// column, which compares text there, holds equal ones equal as a jsonb
// column does. An update compares a column by it to ask whether its write
// changes a row: the one rule SQLite's change predicate
// (filter.SQLiteDialect, through the parse_canonical function quarrysql
// registers) and patch.ComposedPatch.Apply both follow, whatever text
// another writer stored.
package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/decimals"
)

// SQLiteFunc is the SQLite function filter.SQLiteDialect calls and
// quarrysql registers: Value, of the stored value and its Kind's name.
const SQLiteFunc = "parse_canonical"

// Kind is how the stored values of a column compare, by the name SQLite's
// function receives: Document; a value type whose text can spell one value
// more than one way ("decimal", "uuid", "timestamp", "date", "time",
// "interval", "inet", "cidr", "macaddr"); or a native array, "array" and
// its element type ("array:uuid"), or "array" alone for elements of no
// scalar type.
type Kind string

// Document compares a JSON document as jsonb's equality does: its members
// whatever their order and spacing, and a number by its value, exactly,
// whatever its length.
const Document Kind = "document"

const arrayKind = "array"

// IsArray reports whether k compares a native array.
func (k Kind) IsArray() bool {
	isArray := k == arrayKind || strings.HasPrefix(string(k), arrayKind+":")
	return isArray
}

// KindOf is how a column of type t compares, false for one compared as it
// is stored: text, an integer, a float or a boolean, whose stored value is
// its value, and a geo or untyped column, which has no other.
func KindOf(t core.TypeInfo) (Kind, bool) {
	switch {
	case core.IsDocument(t.Type) || t.SQLType.IsJSON():
		return Document, true
	case t.Type == core.FieldTypeArray:
		if core.IsKeyType(t.Elem) {
			kind := Kind(arrayKind + ":" + string(t.Elem))
			return kind, true
		}
		return Kind(arrayKind), true
	case valueType(t.Type):
		kind := Kind(t.Type)
		return kind, true
	}
	return "", false
}

// StoredKind is KindOf for a column's value as a row stores it: false too
// for a column whose type writes its own value (core.TypeInfo.WritesItself),
// whose text may read as a document and be none, such as the code "1.10".
func StoredKind(t core.TypeInfo) (Kind, bool) {
	if t.WritesItself() {
		return "", false
	}
	kind, ok := KindOf(t)
	return kind, ok
}

// ParseKind is the Kind named name, false for a name no Kind has.
func ParseKind(name string) (Kind, bool) {
	kind := Kind(name)
	if kind == Document || name == arrayKind || valueType(core.FieldType(name)) {
		return kind, true
	}
	elem, found := strings.CutPrefix(name, arrayKind+":")
	ok := found && core.IsKeyType(core.FieldType(elem))
	return kind, ok
}

// valueType reports whether t is a type whose stored text can spell one
// value more than one way: "1.50" and "1.5", a UUID in either case, a
// timestamp in any offset.
func valueType(t core.FieldType) bool {
	switch t {
	case core.FieldTypeDecimal, core.FieldTypeUUID, core.FieldTypeTimestamp, core.FieldTypeDate, core.FieldTypeTime,
		core.FieldTypeInterval, core.FieldTypeInet, core.FieldTypeCIDR, core.FieldTypeMACAddr:
		return true
	}
	return false
}

// Text is v, a non-NULL stored value of a column compared as kind — in the
// form a row stores it (core.StorageValue), or as SQLite hands it to a
// function — in the form two values of one value share:
//
//   - Document: the document v's JSON text holds (Decode) as encoding/json
//     writes one, its members sorted and unspaced, and each number in the
//     one spelling of its value (numberForm): 100, 1e2 and 100.0 as 100,
//     -0 as 0. The form's length is linear in v's.
//   - an array: the array v's JSON text holds, unspaced, each element in
//     its type's canonical value (core.NormalizeStored), as PostgreSQL's
//     typed array holds it: a UUID in lower case, a timestamp at its
//     instant, a float by its value as a float64 holds it, -0 as 0, which
//     float8[] equates; an element that holds no value of its type as
//     written, and an element of no scalar type as a document.
//   - a decimal: its canonical decimal text (core.DecimalText), as
//     parse_decimal reads an INTEGER, a REAL or TEXT (decimals.Value).
//   - any other Kind: the canonical text of the value v holds
//     (core.NormalizeStored).
//
// A v that holds no value of kind is an error. Text is idempotent: the
// form of a form is itself.
func Text(kind Kind, v any) (string, error) {
	switch {
	case kind == Document:
		stored, isText := v.(string)
		if isText && inForm(stored) {
			return stored, nil
		}
		text, err := documentForm(v)
		return text, err
	case kind.IsArray():
		elems, err := Decode(v)
		if err != nil {
			return "", err
		}
		_, elem, _ := strings.Cut(string(kind), ":")
		text, err := encode(elements(core.FieldType(elem), elems))
		return text, err
	case kind == Kind(core.FieldTypeDecimal):
		text, ok := decimals.Value(v)
		if !ok {
			err := fmt.Errorf("%s holds no decimal", gowalker.TypeText(reflect.TypeOf(v)))
			return "", err
		}
		return text, nil
	}
	normalized, err := core.NormalizeStored(core.FieldType(kind), reflect.Invalid, v)
	if err != nil {
		return "", err
	}
	text, ok := normalized.(string)
	if !ok {
		err = fmt.Errorf("%s has no canonical text", kind)
		return "", err
	}
	return text, nil
}

// Stored is v, a value of a column of type t in core.StorageValue's form,
// as SQLite stores it: JSON quarry encoded, a document or an array, in its
// Text form, so that equal ones are stored as one text, and anything else as
// it is: so is text that is no JSON, which only a driver.Valuer held in an
// interface writes to such a column.
func Stored(t core.TypeInfo, v any) any {
	kind, ok := StoredKind(t)
	if v == nil || !ok || kind != Document && !kind.IsArray() {
		return v
	}
	text, err := Text(kind, v)
	if err != nil {
		return v
	}
	return text
}

// Value is v, a SQLite value of a column compared as kind, in its Text
// form, which SQLite's dialect stores a patched document in and its change
// predicate compares; NULL is NULL.
//
// A document or an array that holds no JSON value — text or a BLOB that is
// not one JSON value, or not valid UTF-8 — is an error, as PostgreSQL's
// cast to jsonb refuses a text column's and Apply refuses one: no form
// decides whether a write changes it, and a merge or member write cannot
// read it.
//
// A scalar that holds no value of kind — a BLOB, as parse_decimal reads
// one, or text that does not parse, such as a legacy midnight timestamp in
// a date column — is v itself, compared as stored, as Apply compares it: it
// equals another value only where the two are one as stored, since every
// form is a value of kind and Text is idempotent, so the write that stores
// quarry's form counts as a change.
func Value(kind Kind, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if kind == Document || kind.IsArray() {
		text, err := Text(kind, v)
		return text, err
	}
	_, blob := v.([]byte)
	if blob {
		return v, nil
	}
	text, err := Text(kind, v)
	if err != nil {
		return v, nil
	}
	return text, nil
}

// Decode is the JSON value v, a stored document's or array's text,
// decoded with each number as written (json.Number); nil for NULL. A value
// that is not text, text that is not valid UTF-8, which encoding/json
// would read as U+FFFD, text that is not one JSON value, and a value
// followed by more text are errors.
func Decode(v any) (any, error) {
	var text []byte
	switch d := v.(type) {
	case nil:
		return nil, nil
	case string:
		text = []byte(d)
	case []byte:
		text = d
	case json.RawMessage:
		text = d
	default:
		err := fmt.Errorf("a stored document is JSON text, not %s", gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	if !utf8.Valid(text) {
		err := errors.New("decoding the stored document: its text is not valid UTF-8")
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	var doc any
	err := dec.Decode(&doc)
	if err != nil {
		err = fmt.Errorf("decoding the stored document: %w", err)
		return nil, err
	}
	_, err = dec.Token()
	if !errors.Is(err, io.EOF) {
		err = errors.New("decoding the stored document: text follows its value")
		return nil, err
	}
	return doc, nil
}

// documentForm is Text for the Document v holds.
func documentForm(v any) (string, error) {
	doc, err := Decode(v)
	if err != nil {
		return "", err
	}
	text, err := encode(numerics(doc))
	return text, err
}

// encode is doc's JSON text as encoding/json writes it, members sorted and
// unspaced, which is how core.StorageValue writes a map.
func encode(doc any) (string, error) {
	data, err := json.Marshal(doc)
	if err != nil {
		err = fmt.Errorf("encoding the stored document: %w", err)
		return "", err
	}
	text := string(data)
	return text, nil
}

// numerics is doc, a decoded document, with each number in its form
// (numberForm), rewritten in place.
func numerics(doc any) any {
	switch d := doc.(type) {
	case map[string]any:
		for k, v := range d {
			d[k] = numerics(v)
		}
	case []any:
		for i, v := range d {
			d[i] = numerics(v)
		}
	case json.Number:
		form := numberForm(d)
		return form
	}
	return doc
}

// elements is doc, a decoded array, with each element in its canonical
// value as a value of elem (core.NormalizeStored), rewritten in place. An
// element that holds none is kept as written, and the elements of an array
// of no scalar type are documents (numerics).
func elements(elem core.FieldType, doc any) any {
	if !core.IsKeyType(elem) {
		doc = numerics(doc)
		return doc
	}
	elems, ok := doc.([]any)
	if !ok {
		return doc
	}
	for i, e := range elems {
		if e == nil {
			continue
		}
		normalized, err := core.NormalizeStored(elem, reflect.Invalid, e)
		if err != nil {
			continue
		}
		f, isFloat := normalized.(float64)
		if isFloat && f == 0 {
			normalized = 0.0 // -0 equals it and is written apart
		}
		elems[i] = normalized
	}
	return elems
}
