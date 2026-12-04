package quarryopenapi

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// shapes builds the JSON Schema of Go types as encoding/json writes them,
// which is how quarry's answers encode rows (quarry.Row, filter.Page and
// client's answers): each struct's members by their json names, a
// ,string number or bool as a string, a nil pointer, slice or map as null,
// and a leaf typed as quarry types a document member (core.MemberTypeOf),
// so a row's member is described as the schema document describes it.
type shapes struct {
	// walking are the struct types being described, so a type that holds
	// itself is described as an object the second time instead of
	// without end.
	walking map[reflect.Type]bool
}

func newShapes() *shapes {
	s := &shapes{walking: make(map[reflect.Type]bool)}
	return s
}

// rawJSON is the type of a member holding any JSON.
var rawJSON = reflect.TypeFor[json.RawMessage]() //nolint:gochecknoglobals // read-only

// row is the schema of t, a row type, as an answer encodes it: an object
// whose members are all optional, since a field mask leaves members out.
func (s *shapes) row(t reflect.Type) (*Schema, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind != reflect.Struct {
		err := fmt.Errorf("quarryopenapi: a row is a struct, not %s", gowalker.TypeText(t))
		return nil, err
	}
	schema, err := s.object(t)
	return schema, err
}

// of is the schema of a value of t; quoted is a struct field's ,string
// option, which writes a number or bool as a string.
func (s *shapes) of(t reflect.Type, quoted bool) (*Schema, error) {
	kind := t.Kind()
	if kind == reflect.Pointer {
		elem, err := s.of(t.Elem(), quoted)
		if err != nil {
			return nil, err
		}
		pointer := nullable(elem)
		return pointer, nil
	}
	info := core.MemberTypeOf(t)
	leaf := leafType(info.Type)
	if leaf {
		v := value{dataType: info.Type}
		numeric := info.NumberKind != reflect.Invalid
		if numeric {
			v.numberKind = info.NumberKind.String()
		}
		scalarQuoted := quoted && (info.Type == core.FieldTypeInt || info.Type == core.FieldTypeFloat || info.Type == core.FieldTypeBool)
		if scalarQuoted {
			v.wire = core.WireString
		}
		leafSchema := v.schema()
		return leafSchema, nil
	}
	// A type that writes its own JSON writes what its method does, which
	// no reflection can tell.
	custom := core.MarshalsJSON(t)
	if custom {
		anything := &Schema{}
		return anything, nil
	}
	switch kind {
	case reflect.Slice, reflect.Array:
		schema, err := s.sequence(t)
		return schema, err
	case reflect.Map:
		schema, err := s.mapping(t)
		return schema, err
	case reflect.Struct:
		schema, err := s.object(t)
		return schema, err
	}
	// An interface holds whatever JSON its value writes.
	anything := &Schema{}
	return anything, nil
}

// leafType reports that a member of type ft is a scalar, typed by ft
// alone, rather than a document walked by its Go type.
func leafType(ft core.FieldType) bool {
	switch ft {
	case core.FieldTypeJSON, core.FieldTypeObject, core.FieldTypeAny, core.FieldTypeArray, core.FieldTypeGeo:
		return false
	}
	return true
}

// sequence is a slice's or an array's schema: a JSON array of its
// elements, null for a nil slice, base64 text for bytes, and any JSON for
// a json.RawMessage.
func (s *shapes) sequence(t reflect.Type) (*Schema, error) {
	if t == rawJSON {
		anything := &Schema{}
		return anything, nil
	}
	slice := t.Kind() == reflect.Slice
	bytes := slice && t.Elem().Kind() == reflect.Uint8
	if bytes {
		text := &Schema{Type: Types{"string"}, ContentEncoding: "base64"}
		nilBytes := nullable(text)
		return nilBytes, nil
	}
	items, err := s.of(t.Elem(), false)
	if err != nil {
		return nil, err
	}
	array := &Schema{Type: Types{"array"}, Items: items}
	if !slice {
		length := t.Len()
		array.MinItems, array.MaxItems = &length, &length
		return array, nil
	}
	nilSlice := nullable(array)
	return nilSlice, nil
}

// mapping is a map's schema: an object whose members are its values, null
// for a nil map.
func (s *shapes) mapping(t reflect.Type) (*Schema, error) {
	values, err := s.of(t.Elem(), false)
	if err != nil {
		return nil, err
	}
	object := &Schema{Type: Types{"object"}}
	if values.boolean == nil && !isEmptySchema(values) {
		object.AdditionalProperties = values
	}
	nilMap := nullable(object)
	return nilMap, nil
}

// object is a struct's schema: its members by their json names, each
// optional.
func (s *shapes) object(t reflect.Type) (*Schema, error) {
	if s.walking[t] {
		recursive := &Schema{Type: Types{"object"}}
		return recursive, nil
	}
	s.walking[t] = true
	defer delete(s.walking, t)
	fields, err := core.JSONFieldsOf(t)
	if err != nil {
		err = fmt.Errorf("quarryopenapi: %s: %w", gowalker.TypeText(t), err)
		return nil, err
	}
	object := &Schema{Type: Types{"object"}, Properties: make(map[string]*Schema, fields.Len())}
	for f := range fields.Fields() {
		if f.Hidden() {
			continue
		}
		quoted := f.HasFieldNameOption("string")
		member, err := s.of(f.Type(), quoted)
		if err != nil {
			err = fmt.Errorf("quarryopenapi: %s.%s: %w", gowalker.TypeText(t), f.GoName(), err)
			return nil, err
		}
		object.Properties[f.External()] = member
	}
	return object, nil
}

// isEmptySchema reports that s admits every value: no keyword constrains
// it.
func isEmptySchema(s *Schema) bool {
	data, err := json.Marshal(s)
	empty := err == nil && string(data) == "{}"
	return empty
}
