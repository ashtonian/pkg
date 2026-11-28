package filter

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// FacetKeys returns the terms buckets a value of f counts in, keyed as
// BuildFacetQuery keys them, for a backend that counts in Go: none for NULL
// or an absent member, one for a scalar, and each distinct element of a
// list once. v is f's value, or for a JSON path its column's document, read
// as PathValue reads one.
//
// A key is the value's canonical text (core.CanonicalText), the text a
// terms facet's statement keys the column by: a string as itself, a
// boolean as true or false, a number as its canonical decimal text — a
// path member's exactly as written, a float32 field's at float32
// precision — a date as YYYY-MM-DD, a timestamp as core.FormatTimestamp and
// a UUID lower-case and hyphenated, however it is spelled. A float's or a
// decimal's NaN or infinity has none.
func FacetKeys(v any, f *FieldSchema) ([]string, error) {
	if f.Path != nil {
		return pathFacetKeys(v, f)
	}
	if f.DataType != core.FieldTypeArray {
		key, ok, err := columnFacetKey(v, f)
		if err != nil || !ok {
			return nil, err
		}
		return []string{key}, nil
	}
	v, err := core.Deref(v)
	if err != nil {
		return nil, facetKeyError(f, err)
	}
	if v == nil {
		return nil, nil
	}
	a := scalarArray{field: f, reading: readColumn}
	items, isSlice := core.AnySlice(v)
	switch {
	case isSlice:
		a.items = items
	default:
		var err error
		a, err = columnArray(f, v)
		if err != nil {
			return nil, fmt.Errorf("facet %s: %s is not a list", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
		}
	}
	return a.distinctKeys(f)
}

// distinctKeys are the array's elements' facet keys, each once, in the
// order their elements are held.
func (a *scalarArray) distinctKeys(f *FieldSchema) ([]string, error) {
	var keys distinctKeys
	for i := range a.len() {
		key, ok, err := a.key(i)
		if err != nil {
			return nil, facetKeyError(f, err)
		}
		if ok {
			keys.add(key)
		}
	}
	return keys.list, nil
}

// pathFacetKeys is FacetKeys of a JSON path field over doc.
func pathFacetKeys(doc any, f *FieldSchema) ([]string, error) {
	d, err := readDocument(doc)
	if err != nil {
		return nil, fmt.Errorf("facet %s: %w", f.ExternalName, err)
	}
	i, ok := d.path(f.Path.Segments)
	if !ok {
		return nil, nil
	}
	if f.DataType != core.FieldTypeArray {
		key, ok, err := memberFacetKey(d.scalarAt(i), f.DataType)
		if err != nil || !ok {
			return nil, facetKeyError(f, err)
		}
		return []string{key}, nil
	}
	a := memberArray(f, d, i, ok)
	return a.distinctKeys(f)
}

// memberFacetKey is s's key as a member of type t reads it (pathMember):
// its canonical text (core.CanonicalText), a number member exactly as
// written, read without boxing it where the member's text is its key
// (typedMember).
func memberFacetKey(s jsonScalar, t core.FieldType) (string, bool, error) {
	m, present, err := readPathScalar(s, t)
	if err != nil || !present {
		return "", false, err
	}
	switch {
	case t == core.FieldTypeBool:
		return strconv.FormatBool(m.Bool()), true, nil
	case typedMember(t):
		return m.Text(), true, nil
	}
	text, err := core.CanonicalText(memberType(t), boxedMember(m, t))
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// valueFacetKey is a column value's key as a field of type t holds it: its
// canonical text (core.CanonicalText), the text a terms facet's statement
// keys the column by; kind is its Go numeric kind (reflect.Float32 keys at
// float32 precision). The value is read as the column holds it
// (core.StoredScalar). NULL and a float's or a decimal's NaN or infinity
// (core.NonFinite) have none.
func valueFacetKey(v any, t core.FieldType, kind reflect.Kind) (string, bool, error) {
	if !facetKeyTypes[t] {
		return "", false, fmt.Errorf("%s values have no facet key every backend reads alike", t)
	}
	stored, present, err := core.StoredScalar(t, kind, v)
	if err != nil || !present || core.NonFinite(t, stored) {
		return "", false, err
	}
	key, err := core.CanonicalText(core.TypeInfo{Type: t, NumberKind: kind}, stored)
	if err != nil {
		return "", false, err
	}
	return key, true, nil
}

// columnFacetKey is the facet key of v, the value of f's column of a
// scalar type, and false for none (NULL, or a non-finite number).
func columnFacetKey(v any, f *FieldSchema) (string, bool, error) {
	key, ok, err := valueFacetKey(v, f.DataType, f.NumberKind)
	return key, ok, facetKeyError(f, err)
}

func facetKeyError(f *FieldSchema, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("facet %s: %w", f.ExternalName, err)
}

// distinctKeys collects keys in first-seen order, each once.
type distinctKeys struct {
	list []string
	seen map[string]bool
}

func (d *distinctKeys) add(key string) {
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	if !d.seen[key] {
		d.seen[key] = true
		d.list = append(d.list, key)
	}
}
