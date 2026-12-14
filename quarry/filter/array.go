package filter

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// A scalar array's elements are read unboxed, each as the core.Scalar it
// compares as, wherever the array is held: a []any of a column's elements
// a Row holds, and a path's array member of a document. A filter
// (CompiledFilter), a facet and a sort key read them through scalarArray.

// scalarReading is how a scalar array's elements are read.
type scalarReading uint8

const (
	// readColumn is an array column's element, read as a value of its type
	// (core.ScalarOf).
	readColumn scalarReading = iota
	// readMember is a scalar array path's element, read in its member type
	// (readPathScalar).
	readMember
)

// scalarInfo is the type a value of f, a scalar field, is read as.
func scalarInfo(f *FieldSchema) core.TypeInfo {
	t := core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind}
	return t
}

// elementInfo is the type an element of f, a scalar array, is read as.
func elementInfo(f *FieldSchema) core.TypeInfo {
	t := core.TypeInfo{Type: f.Elem, NumberKind: f.NumberKind}
	return t
}

// scalarArray is the elements of field, a scalar array, read as reading
// reads them: entries from:to of doc, a path's array member, or items, a
// []any a Row holds. It is read once per row, so it holds the field rather
// than a copy of its element type.
type scalarArray struct {
	doc      *Document
	from, to uint32
	items    []any
	field    *FieldSchema
	reading  scalarReading
}

// columnArray is v, array column f's value in Row's domain (ColumnValue's),
// as a scalarArray: a []any of its elements. Any other value is an error,
// so an array a Row holds in another form never reads as one without
// elements.
func columnArray(f *FieldSchema, v any) (scalarArray, error) {
	items, ok := v.([]any)
	if !ok {
		err := fmt.Errorf("field %s: elements of %s: a Row holds an array as ColumnValue reads it, a []any of its elements", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
		return scalarArray{}, err
	}
	a := scalarArray{items: items, field: f, reading: readColumn}
	return a, nil
}

// memberArray is entry i of doc, path array f's member (found false for
// none), as a scalarArray: no elements when it is no array.
func memberArray(f *FieldSchema, doc *Document, i uint32, found bool) scalarArray {
	a := scalarArray{field: f, reading: readMember}
	n, ok := doc.entry(i)
	if found && ok && n.kind == nodeArray {
		a.doc, a.from, a.to = doc, n.at, n.at+n.n
	}
	return a
}

// readArray is v, scalar array f's value in Row's domain, as a
// scalarArray: a column's as columnArray reads it, a path's as PathValue
// holds it, a []any of its members of its element type.
func readArray(f *FieldSchema, v any) (scalarArray, error) {
	if f.Path == nil {
		array, err := columnArray(f, v)
		return array, err
	}
	items, ok := v.([]any)
	if !ok {
		err := fmt.Errorf("field %s: elements of %s: a Row holds an array path as PathValue reads it, a []any", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
		return scalarArray{}, err
	}
	a := scalarArray{items: items, field: f, reading: readMember}
	return a, nil
}

func (a *scalarArray) len() int {
	if a.doc != nil {
		n := int(a.to - a.from)
		return n
	}
	n := len(a.items)
	return n
}

// scalar is element i as the array's reading reads it. present is false
// for an element of no value of its type: a path's member of another type,
// or a NULL a Row holds.
func (a *scalarArray) scalar(i int) (s core.Scalar, present bool, err error) {
	if a.doc != nil {
		e := a.from + uint32(i)
		s, present, err = readPathScalar(a.doc.scalarAt(e), a.field.Elem)
		return s, present, err
	}
	item := a.items[i]
	if a.reading == readMember {
		s, present, err = readPathScalar(scalarOf(item), a.field.Elem)
		return s, present, err
	}
	if item == nil {
		return core.Scalar{}, false, nil
	}
	s, err = core.ScalarOf(elementInfo(a.field), item)
	present = err == nil
	return s, present, err
}

// key is element i's facet key as FacetKeys keys it; ok is false for an
// element of none.
func (a *scalarArray) key(i int) (string, bool, error) {
	if a.doc != nil {
		e := a.from + uint32(i)
		facetKey, key, err := memberFacetKey(a.doc.scalarAt(e), a.field.Elem)
		return facetKey, key, err
	}
	if a.reading == readMember {
		facetKey, key, err := memberFacetKey(scalarOf(a.items[i]), a.field.Elem)
		return facetKey, key, err
	}
	facetKey, key, err := valueFacetKey(elementInfo(a.field), a.items[i])
	return facetKey, key, err
}

// present reports the array holds an element of a value of its type.
func (a *scalarArray) present() (bool, error) {
	for i := range a.len() {
		_, present, err := a.scalar(i)
		if err != nil || present {
			return present, err
		}
	}
	return false, nil
}
