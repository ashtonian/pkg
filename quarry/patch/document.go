package patch

import (
	"bytes"
	"encoding/json"
	"iter"
	"maps"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
)

// An operation's value is held in one of two forms. A path whose Go type
// fixes its value's shape (a scalar, a struct, a typed map or slice) holds the
// value normalized to that type. Everywhere else — members inside a
// document, an interface-typed field, a path with no Go type — it holds the
// decoded JSON document: map[string]any, []any, string, bool, json.Number
// and nil, as decodeJSONDocument reads the encoding SQL stores. Policy, SQL
// and apply read that one form, so a typed Go value (a map[string]string, a
// struct) cannot hide members from a constraint that SQL then writes.
//
// Either way the value is the operation's own: no map or slice of it is the
// caller's, so a caller changing what it parsed changes nothing the patch
// holds, and Apply gives each result its own copy (assignValue). The one
// exception is a field typed as an interface with methods, which no
// document decodes into: it holds the value it was given.

// maxDocumentDepth is the nesting the JSON decoder reads a request body to
// (encoding/json/jsontext's limit); a Go value nested deeper, or holding
// itself, is read back through its encoding, which refuses it.
const maxDocumentDepth = 10000

// documentValue is v in the decoded JSON document form, the operation's
// own: a copy of v when it already is one, else v read back through its
// JSON encoding. A value JSON cannot hold (NaN, a channel, a map holding
// itself) is an error.
func documentValue(v any) (any, error) {
	doc, ok := copyDocument(v, 0)
	if ok {
		return doc, nil
	}
	value, err := documentOf(v)
	return value, err
}

// copyDocument is a copy of v when v is a decoded JSON document all the way
// down, within maxDocumentDepth, and false otherwise.
func copyDocument(v any, depth int) (any, bool) {
	if depth > maxDocumentDepth {
		return nil, false
	}
	switch x := v.(type) {
	case nil, string, bool, json.Number:
		return v, true
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			c, ok := copyDocument(e, depth+1)
			if !ok {
				return nil, false
			}
			out[k] = c
		}
		return out, true
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			c, ok := copyDocument(e, depth+1)
			if !ok {
				return nil, false
			}
			out[i] = c
		}
		return out, true
	}
	return nil, false
}

// documentWithin reports whether value, an operation's value as it holds
// it, nests at most limit arrays and objects deep as JSON writes it. A Go
// value other than a decoded document or a scalar (a json.RawMessage, a
// struct a server passed) is measured by its JSON encoding.
func documentWithin(value any, limit int) (bool, error) {
	switch v := value.(type) {
	case nil, string, bool, json.Number:
		within := limit >= 0
		return within, nil
	case map[string]any:
		within, err := membersWithin(maps.Values(v), limit)
		return within, err
	case []any:
		within, err := membersWithin(slices.Values(v), limit)
		return within, err
	}
	kind := reflect.TypeOf(value).Kind()
	scalar := (kind >= reflect.Bool && kind <= reflect.Float64) || kind == reflect.String
	if scalar {
		within := limit >= 0
		return within, nil
	}
	doc, err := documentOf(value)
	if err != nil {
		return false, err
	}
	within, err := documentWithin(doc, limit)
	return within, err
}

// membersWithin reports whether a container of members nests at most limit
// levels deep: one for itself, the rest for its deepest member.
func membersWithin(members iter.Seq[any], limit int) (bool, error) {
	if limit < 1 {
		return false, nil
	}
	for member := range members {
		within, err := documentWithin(member, limit-1)
		if err != nil || !within {
			return false, err
		}
	}
	return true, nil
}

// untypedElements is the value of an array path with no Go type: a scalar
// element stays as the dialect binds it, a composite one (a map, a struct, a
// slice) becomes its document, so its members are what policy reads.
func untypedElements(v any) (any, error) {
	items, ok := core.AnySlice(v)
	if !ok {
		elements, err := untypedElement(v)
		return elements, err
	}
	out := make([]any, len(items))
	for i, item := range items {
		e, err := untypedElement(item)
		if err != nil {
			return nil, err
		}
		out[i] = e
	}
	return out, nil
}

// untypedElement is one element of an array path with no Go type, as
// untypedElements holds it.
func untypedElement(v any) (any, error) {
	k := reflect.ValueOf(v)
	for k.Kind() == reflect.Pointer && !k.IsNil() {
		k = k.Elem()
	}
	kind := k.Kind()
	switch kind {
	case reflect.Map, reflect.Struct, reflect.Slice, reflect.Array:
		matched := k.Kind() == reflect.Slice && k.Type().Elem().Kind() == reflect.Uint8
		if matched {
			// Bound as the bytes it holds, a copy the operation owns.
			if k.IsNil() {
				return v, nil
			}
			c := reflect.MakeSlice(k.Type(), k.Len(), k.Len())
			reflect.Copy(c, k)
			element := c.Interface()
			return element, nil
		}
		element, err := documentValue(v)
		return element, err
	}
	return v, nil
}

// documentOf is v as encoding/json decodes its encoding, numbers kept as
// written: a value the fold owns and may change.
func documentOf(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc any
	err = decodeJSONDocument(raw, &doc)
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// decodeJSONDocument decodes raw as a document, numbers kept as written.
func decodeJSONDocument(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := dec.Decode(dst)
	return err
}

// asDocument is value as a decoded JSON document holds it: a
// json.RawMessage decoded, a Go slice as []any, anything else as it is.
func asDocument(value any) any {
	switch v := value.(type) {
	case map[string]any, []any, nil, string, bool:
		return v
	case json.RawMessage:
		var doc any
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		err := dec.Decode(&doc)
		if err != nil {
			return value
		}
		return doc
	}
	items, ok := core.AnySlice(value)
	if ok {
		return items
	}
	return value
}
