package core

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/ashtonian/pkg/gowalker"
)

// Wire is how a field's values travel in JSON when that differs from its
// data type's own form. The zero Wire is the data type's form.
type Wire string

// WireString is the form encoding/json gives a bool, integer or float field
// tagged json:",string": a JSON string holding the value's JSON text, so a
// 64-bit integer survives a client whose numbers are doubles. Requests give
// such a field's values in the same form: "9007199254740993", not
// 9007199254740993.
const WireString Wire = "string"

// stringOption is encoding/json's field-name tag option that quotes a
// scalar field.
const stringOption = "string"

// Quoted reports whether encoding/json quotes the field: its field-name tag
// carries the string option, and its type — through one unnamed pointer,
// as encoding/json follows — is a bool, integer, float or string that does
// not marshal itself (MarshalsJSON, encoding.TextMarshaler, on the value or
// its pointer). The option is read from the generator's field-name tag, the
// tag quarry names fields by.
func (f *Field) Quoted() bool {
	if !f.HasFieldNameOption(stringOption) {
		return false
	}
	t := f.typ
	matched := t.Name() == "" && t.Kind() == reflect.Pointer
	if matched {
		t = t.Elem()
	}
	if MarshalsJSON(t) || implementsOnValueOrPointer(t, textMarshalerType) {
		return false
	}
	kind := t.Kind()
	switch kind {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64, reflect.String:
		return true
	}
	return false
}

// Wire is the field's wire form: WireString for a bool, integer or float
// field encoding/json quotes (Quoted), else the zero Wire. A quoted string
// field, which encoding/json quotes a second time, keeps the string form:
// quarry compares its text.
func (f *Field) Wire() Wire {
	if !f.Quoted() {
		return ""
	}
	t := f.typ
	matched := t.Name() == "" && t.Kind() == reflect.Pointer
	if matched {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind == reflect.String {
		return ""
	}
	return WireString
}

// MemberWire is the wire form of the struct member path names inside a
// document of Go type t: each segment a member's field-name, through nested
// structs and pointers to them. The zero Wire when the path leaves structs
// (a map or any member) or names no member, which a document's own rules
// then judge.
func (g *SchemaGenerator) MemberWire(t reflect.Type, path []string) (Wire, error) {
	for i, seg := range path {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		kind := t.Kind()
		if kind != reflect.Struct {
			return "", nil
		}
		walk, err := g.StructFields(t)
		if err != nil {
			return "", err
		}
		member, ok := walk.External(seg)
		if !ok {
			return "", nil
		}
		if i == len(path)-1 {
			memberWire := member.Wire()
			return memberWire, nil
		}
		t = member.typ
	}
	return "", nil
}

// FromWire is a request's value for a field of data type t in wire form w,
// ready for NormalizeScalar. The zero Wire passes v through. Under
// WireString:
//
//   - a JSON string holds the value's JSON text: a JSON number for an int or
//     float field (returned as json.Number), true or false for a bool. The
//     syntax is JSON's, stricter than encoding/json's quoted decoding (no
//     "+1", "01", " 1", "NaN"); an integer may be any integral spelling
//     ("1.0", "1e3"), as quarry reads integers anywhere;
//   - a bare JSON number (json.Number, which request bodies decode to) is an
//     error naming the expected form;
//   - a Go number or bool, as code and policy pass, is the value itself;
//   - nil passes through, for the caller's null rules.
func FromWire(w Wire, t FieldType, v any) (any, error) {
	if w != WireString || v == nil {
		return v, nil
	}
	switch x := v.(type) {
	case string:
		value, err := unquote(t, x)
		return value, err
	case json.Number:
		err := fmt.Errorf("expected the value as a JSON string holding it (json:\",string\"), got the bare number %s", x)
		return nil, err
	case bool,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64:
		return v, nil
	}
	err := fmt.Errorf("expected the value as a JSON string holding it (json:\",string\"), got %s", jsonKind(v))
	return nil, err
}

func unquote(t FieldType, s string) (any, error) {
	switch t {
	case FieldTypeInt, FieldTypeFloat:
		_, ok := scanNumber(s)
		if !ok {
			err := fmt.Errorf("%q does not hold a JSON number", s)
			return nil, err
		}
		number := json.Number(s)
		return number, nil
	case FieldTypeBool:
		switch s {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		err := fmt.Errorf("%q does not hold true or false", s)
		return nil, err
	}
	err := fmt.Errorf("a %s field has no string wire form", t)
	return nil, err
}

// ToWire is the canonical value v (int64, uint64, float64 or bool, as
// NormalizeScalar returns them) in wire form w: under WireString, the JSON
// string encoding/json writes for it, so a document holding it decodes back
// into the field. The zero Wire and nil pass v through.
func ToWire(w Wire, v any) (any, error) {
	if w != WireString || v == nil {
		return v, nil
	}
	switch x := v.(type) {
	case int64:
		wire := strconv.FormatInt(x, 10)
		return wire, nil
	case uint64:
		wire := strconv.FormatUint(x, 10)
		return wire, nil
	case float64:
		wire := strconv.FormatFloat(x, 'g', -1, 64)
		return wire, nil
	case bool:
		wire := strconv.FormatBool(x)
		return wire, nil
	}
	err := fmt.Errorf("%s has no string wire form", gowalker.TypeText(reflect.TypeOf(v)))
	return nil, err
}

// jsonKind names a decoded JSON value's kind for messages.
func jsonKind(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	}
	kind := gowalker.TypeText(reflect.TypeOf(v))
	return kind
}
