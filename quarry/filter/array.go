package filter

import (
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// A scalar array's elements are read unboxed, each as the core.Scalar it
// compares as, wherever the array is held: an array column's Document
// (arrayDocument), which DecodeArray reads an array's stored JSON text
// into; a []any of a column's elements a Row holds; and a path's array
// member of a document. A filter (CompiledFilter), a facet and a sort key
// read them through scalarArray.

// scalarReading is how a scalar array's elements are read.
type scalarReading uint8

const (
	// readNone is no scalar array's: a JSON array document's elements are
	// documents.
	readNone scalarReading = iota
	// readColumn is an array column's element, read as a value of its type
	// (core.ScalarOf).
	readColumn
	// readMember is a scalar array path's element, read in its member type
	// (readPathScalar).
	readMember
)

// elementReading is how the elements of f, a field `$contains`, `$some` or
// `$none` tests, are read: a scalar array path's as members, a scalar
// array column's as values of its element type. A JSON array document's
// elements are documents, read as none of these.
func elementReading(f *FieldSchema) scalarReading {
	switch {
	case !isScalarArray(f) || f.Elements != nil:
		return readNone
	case f.Path != nil:
		return readMember
	}
	return readColumn
}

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

// arrayDocument is an array column's Document: text, the JSON text the
// column stores, read as elements, its elements in their type's domain
// (ColumnValue's). Each element is an entry of the value it compares as —
// an int's or a float's number by value (numberInt, numberUint,
// numberFloat), a decimal's number by its canonical text, a text type's
// string, a boolean — whose span is its canonical text
// (core.CanonicalText), the key a facet counts it by. A float's or a
// decimal's NaN or infinity has no key (numberDecimal unset); a decimal's
// span is then PostgreSQL's text for it. A span is found in text where text
// holds it as written; the arena holds the rest. The root is marked
// columnElements, so every reader reads its elements so.
func arrayDocument(elem core.TypeInfo, text string, elements []any) (Document, error) {
	if uint64(len(text)) > maxDocumentBytes {
		err := fmt.Errorf("read array: %d bytes, above the %d a document holds", len(text), uint64(maxDocumentBytes))
		return Document{}, err
	}
	b := arrayBuilder{text: text, nodes: make([]node, 1, 1+len(elements))}
	for i, e := range elements {
		n, err := b.element(elem, e)
		if err != nil {
			err = fmt.Errorf("read array: element %d: %w", i, err)
			return Document{}, err
		}
		b.nodes = append(b.nodes, n)
	}
	b.nodes[0] = node{kind: nodeArray, flags: columnElements, at: 1, n: uint32(len(elements)), value: uint64(len(text))}
	data := text
	if len(b.arena) > 0 {
		if uint64(len(text))+uint64(len(b.arena)) > maxDocumentBytes {
			err := fmt.Errorf("read array: %d bytes read, above the %d a document holds", len(text)+len(b.arena), uint64(maxDocumentBytes))
			return Document{}, err
		}
		var s strings.Builder
		s.Grow(len(text) + len(b.arena))
		s.WriteString(text)
		s.Write(b.arena)
		data = s.String()
	}
	doc := Document{data: data, nodes: b.nodes, text: uint32(len(text))}
	return doc, nil
}

// arrayBuilder lays out an array column's Document (arrayDocument).
type arrayBuilder struct {
	text string
	// at is where the next element's span is looked for in text.
	at    int
	nodes []node
	arena []byte
}

// maxElementGap is how far past where the last span ended the next is
// looked for in the text: room for the separator and quotes JSON writes
// between two elements, so a text written as encoding/json writes an array
// holds every span, and each is found in time of its own length.
const maxElementGap = 8

// element is the entry of e, an element of type elem in its domain.
func (b *arrayBuilder) element(elem core.TypeInfo, e any) (node, error) {
	switch elem.Type {
	case core.FieldTypeBool:
		x, ok := e.(bool)
		if !ok {
			err := elementTypeError(elem, e)
			return node{}, err
		}
		n := node{kind: nodeFalse}
		if x {
			n.kind = nodeTrue
		}
		return n, nil
	case core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal:
		element, err := b.number(elem, e)
		return element, err
	}
	s, err := core.ScalarOf(elem, e)
	if err != nil {
		return node{}, err
	}
	if elem.Type == core.FieldTypeInterval {
		interval, err := b.interval(elem, e, s)
		return interval, err
	}
	n := node{kind: nodeString}
	if core.IsNetworkType(elem.Type) {
		n.flags = networkText
	}
	n.at, n.n = b.span(s.Text())
	return n, nil
}

// interval is the entry of e, an interval element in its domain, its
// canonical text, whose Scalar s holds its key: the text is the element's
// span, as JSON reads it back, and the key is laid out in the arena, so a
// comparison reads it without parsing the text again.
func (b *arrayBuilder) interval(elem core.TypeInfo, e any, s core.Scalar) (node, error) {
	text, ok := e.(string)
	if !ok {
		err := elementTypeError(elem, e)
		return node{}, err
	}
	n := node{kind: nodeString, flags: intervalKey}
	n.at, n.n = b.span(text)
	key := s.Text()
	at := len(b.text) + len(b.arena)
	b.arena = append(b.arena, key...)
	n.value = uint64(at)<<32 | uint64(len(key))
	return n, nil
}

// number is the entry of e, a number element of type elem in its domain:
// an int's int64, or uint64 above math.MaxInt64, a float's float64, a
// decimal's canonical text.
func (b *arrayBuilder) number(elem core.TypeInfo, e any) (node, error) {
	n := node{kind: nodeNumber}
	switch x := e.(type) {
	case int64:
		if elem.Type != core.FieldTypeInt {
			err := elementTypeError(elem, e)
			return node{}, err
		}
		n.flags, n.value = numberInt, uint64(x)
	case uint64:
		if elem.Type != core.FieldTypeInt {
			err := elementTypeError(elem, e)
			return node{}, err
		}
		n.flags, n.value = numberUint, x
		if x <= math.MaxInt64 {
			n.flags = numberInt
		}
	case float64:
		if elem.Type != core.FieldTypeFloat {
			err := elementTypeError(elem, e)
			return node{}, err
		}
		n.flags, n.value = numberFloat, math.Float64bits(x)
	case string:
		if elem.Type != core.FieldTypeDecimal {
			err := elementTypeError(elem, e)
			return node{}, err
		}
		if core.NonFinite(elem.Type, x) {
			n.at, n.n = b.span(x)
			return n, nil
		}
	default:
		err := elementTypeError(elem, e)
		return node{}, err
	}
	if core.NonFinite(elem.Type, e) {
		return n, nil
	}
	key, err := core.CanonicalText(elem, e)
	if err != nil {
		return node{}, err
	}
	n.flags |= numberDecimal
	n.at, n.n = b.span(key)
	return n, nil
}

func elementTypeError(elem core.TypeInfo, e any) error {
	err := fmt.Errorf("a %s element is held as %s", elem.Type, gowalker.TypeText(reflect.TypeOf(e)))
	return err
}

// span is where the Document's data holds s: in the text, where it is
// written within the next element's reach, or appended to the arena.
func (b *arrayBuilder) span(s string) (uint32, uint32) {
	end := min(len(b.text), b.at+len(s)+maxElementGap)
	k := strings.Index(b.text[b.at:end], s)
	if k >= 0 {
		at := b.at + k
		b.at = at + len(s)
		n := uint32(at)
		count := uint32(len(s))
		return n, count
	}
	at := len(b.text) + len(b.arena)
	b.arena = append(b.arena, s...)
	n := uint32(at)
	count := uint32(len(s))
	return n, count
}

// columnElements reports d is an array column's Document (arrayDocument).
func (d *Document) columnElements() bool {
	n, ok := d.entry(d.top())
	matched := ok && n.flags&columnElements != 0
	return matched
}

// columnScalar is n, an element entry of an array column's Document, as
// the Scalar it compares as: core.ScalarOf's of the value it was laid out
// from.
func (d *Document) columnScalar(n *node) core.Scalar {
	switch n.kind {
	case nodeTrue:
		columnScalar := core.BoolScalar(true)
		return columnScalar
	case nodeFalse:
		columnScalar := core.BoolScalar(false)
		return columnScalar
	case nodeString:
		switch {
		case n.flags&networkText != 0:
			columnScalar := core.NetworkScalar(d.str(n))
			return columnScalar
		case n.flags&intervalKey != 0:
			columnScalar := core.IntervalScalar(d.raw(n))
			return columnScalar
		}
		columnScalar := core.TextScalar(d.str(n))
		return columnScalar
	}
	switch {
	case n.flags&numberInt != 0:
		columnScalar := core.IntScalar(int64(n.value))
		return columnScalar
	case n.flags&numberUint != 0:
		columnScalar := core.UintScalar(n.value)
		return columnScalar
	case n.flags&numberFloat != 0:
		columnScalar := core.FloatScalar(math.Float64frombits(n.value))
		return columnScalar
	}
	columnScalar := core.DecimalScalar(d.str(n))
	return columnScalar
}

// columnKey is n's facet key, an element entry of an array column's
// Document of element type elem: its canonical text, a number's as the
// builder wrote it (number) and any other's as its Scalar writes it
// (core.Scalar.CanonicalText); ok is false for a float's or a decimal's
// NaN or infinity, which has none.
func (d *Document) columnKey(n *node, elem core.TypeInfo) (string, bool) {
	if n.kind == nodeNumber {
		if n.flags&numberDecimal == 0 {
			return "", false
		}
		str := d.str(n)
		return str, true
	}
	s := d.columnScalar(n)
	key, err := s.CanonicalText(elem)
	ok := err == nil
	return key, ok
}

// scalarArray is the elements of field, a scalar array, read as reading
// reads them: entries from:to of doc — an array column's Document's, or a
// path's array member's — or items, a []any a Row holds. It is read once
// per row, so it holds the field rather than a copy of its element type.
type scalarArray struct {
	doc      *Document
	from, to uint32
	items    []any
	field    *FieldSchema
	reading  scalarReading
}

// columnArray is v, array column f's value in Row's domain (ColumnValue's),
// as a scalarArray: a Document of its elements, or a []any of them. Any
// other value is an error, so an array a Row holds in another form never
// reads as one without elements.
func columnArray(f *FieldSchema, v any) (scalarArray, error) {
	a := scalarArray{field: f, reading: readColumn}
	items, ok := v.([]any)
	if ok {
		a.items = items
		return a, nil
	}
	d, held := asDocument(v)
	if !held || !d.columnElements() {
		err := fmt.Errorf("field %s: elements of %s: a Row holds an array as ColumnValue reads it, a Document or a []any of its elements", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
		return scalarArray{}, err
	}
	root := &d.nodes[d.top()]
	a.doc, a.from, a.to = d, root.at, root.at+root.n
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
		if a.reading == readMember {
			s, present, err = readPathScalar(a.doc.scalarAt(e), a.field.Elem)
			return s, present, err
		}
		s = a.doc.columnScalar(&a.doc.nodes[e])
		return s, true, nil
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
		if a.reading == readMember {
			facetKey, key, err := memberFacetKey(a.doc.scalarAt(e), a.field.Elem)
			return facetKey, key, err
		}
		key, ok := a.doc.columnKey(&a.doc.nodes[e], elementInfo(a.field))
		return key, ok, nil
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
