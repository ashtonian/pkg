package filter

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// A scalar array's elements are read and compared unboxed, each as the
// core.Scalar it compares as, wherever the array is held: an array
// column's Document (arrayDocument), which DecodeArray reads an array's
// stored JSON text into; a []any of a column's elements a Row holds; and a
// path's array member of a document. Every comparison of an element —
// `$contains`, and a `$some` / `$none` condition on the element, nested in
// `$and`, `$or` and `$not` or not — orders that Scalar against an operand
// read once (CompiledFilter) by core.CompareScalars, which every scalar
// comparison of the evaluator reduces to.

// scalarReading is how a value a filter compares unboxed is read, from a
// row and from a filter value alike.
type scalarReading uint8

const (
	// readNone is a column's value, compared boxed (compareLeaf).
	readNone scalarReading = iota
	// readColumn is an array column's element, read as a value of its type
	// (core.ScalarOf).
	readColumn
	// readMember is a document member, a path's or a scalar array path's
	// element, read in its member type (readPathScalar, canonicalMember).
	readMember
)

// readingOf is how a comparison on f reads its value unboxed: a scalar
// array's element as elements, its array's reading, says; a path's member,
// an element path's among them, in its member type; a column's boxed.
func readingOf(f *FieldSchema, elements scalarReading) scalarReading {
	switch {
	case f == nil || f.Relation != nil || !core.IsKeyType(f.DataType):
		return readNone
	case isElement(f):
		return elements
	case f.Path != nil:
		return readMember
	}
	return readNone
}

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

// errNoMemberOperand is a filter value no document member compares with
// unboxed: one of no canonical value in the member's type, or a decimal's
// NaN or infinity, which compareLeaf decides on the member boxed.
var errNoMemberOperand = errors.New("no member operand")

// operandScalar is lit, a filter value compared with a value of type t, as
// reading reads it: a member's operand in its member type
// (canonicalMember), an element's as a value of its type (core.ScalarOf).
// NULL is an error, as is a value of no Scalar.
func operandScalar(reading scalarReading, t core.TypeInfo, lit any) (core.Scalar, error) {
	if reading == readMember {
		s, ok := canonicalMember(t.Type, lit)
		if !ok {
			return core.Scalar{}, errNoMemberOperand
		}
		return s, nil
	}
	return core.ScalarOf(t, lit)
}

// boxedScalar is s, a value of type t as reading reads it, in Row's domain:
// a member's as PathValue holds it (boxedMember), an element's as
// ColumnValue holds it (core.Scalar.Value).
func boxedScalar(s core.Scalar, t core.TypeInfo, reading scalarReading) any {
	if reading == readMember {
		return boxedMember(s, t.Type)
	}
	return s.Value(t)
}

// sameScalar reports a and b, two values of one type, are equal: ordered
// equal by core.CompareScalars, the one order every comparison holds.
func sameScalar(a, b core.Scalar) bool {
	c, ok := core.CompareScalars(a, b)
	return ok && c == 0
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
		return Document{}, fmt.Errorf("read array: %d bytes, above the %d a document holds", len(text), uint64(maxDocumentBytes))
	}
	b := arrayBuilder{text: text, nodes: make([]node, 1, 1+len(elements))}
	for i, e := range elements {
		n, err := b.element(elem, e)
		if err != nil {
			return Document{}, fmt.Errorf("read array: element %d: %w", i, err)
		}
		b.nodes = append(b.nodes, n)
	}
	b.nodes[0] = node{kind: nodeArray, flags: columnElements, at: 1, n: uint32(len(elements)), value: uint64(len(text))}
	data := text
	if len(b.arena) > 0 {
		if uint64(len(text))+uint64(len(b.arena)) > maxDocumentBytes {
			return Document{}, fmt.Errorf("read array: %d bytes read, above the %d a document holds", len(text)+len(b.arena), uint64(maxDocumentBytes))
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
			return node{}, elementTypeError(elem, e)
		}
		n := node{kind: nodeFalse}
		if x {
			n.kind = nodeTrue
		}
		return n, nil
	case core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal:
		return b.number(elem, e)
	}
	s, err := core.ScalarOf(elem, e)
	if err != nil {
		return node{}, err
	}
	n := node{kind: nodeString}
	n.at, n.n = b.span(s.Text())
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
			return node{}, elementTypeError(elem, e)
		}
		n.flags, n.value = numberInt, uint64(x)
	case uint64:
		if elem.Type != core.FieldTypeInt {
			return node{}, elementTypeError(elem, e)
		}
		n.flags, n.value = numberUint, x
		if x <= math.MaxInt64 {
			n.flags = numberInt
		}
	case float64:
		if elem.Type != core.FieldTypeFloat {
			return node{}, elementTypeError(elem, e)
		}
		n.flags, n.value = numberFloat, math.Float64bits(x)
	case string:
		if elem.Type != core.FieldTypeDecimal {
			return node{}, elementTypeError(elem, e)
		}
		if core.NonFinite(elem.Type, x) {
			n.at, n.n = b.span(x)
			return n, nil
		}
	default:
		return node{}, elementTypeError(elem, e)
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
	return fmt.Errorf("a %s element is held as %s", elem.Type, gowalker.TypeText(reflect.TypeOf(e)))
}

// span is where the Document's data holds s: in the text, where it is
// written within the next element's reach, or appended to the arena.
func (b *arrayBuilder) span(s string) (uint32, uint32) {
	end := min(len(b.text), b.at+len(s)+maxElementGap)
	k := strings.Index(b.text[b.at:end], s)
	if k >= 0 {
		at := b.at + k
		b.at = at + len(s)
		return uint32(at), uint32(len(s))
	}
	at := len(b.text) + len(b.arena)
	b.arena = append(b.arena, s...)
	return uint32(at), uint32(len(s))
}

// columnElements reports d is an array column's Document (arrayDocument).
func (d *Document) columnElements() bool {
	n, ok := d.entry(d.top())
	return ok && n.flags&columnElements != 0
}

// columnScalar is n, an element entry of an array column's Document, as
// the Scalar it compares as: core.ScalarOf's of the value it was laid out
// from.
func (d *Document) columnScalar(n *node) core.Scalar {
	switch n.kind {
	case nodeTrue:
		return core.BoolScalar(true)
	case nodeFalse:
		return core.BoolScalar(false)
	case nodeString:
		return core.TextScalar(d.str(n))
	}
	switch {
	case n.flags&numberInt != 0:
		return core.IntScalar(int64(n.value))
	case n.flags&numberUint != 0:
		return core.UintScalar(n.value)
	case n.flags&numberFloat != 0:
		return core.FloatScalar(math.Float64frombits(n.value))
	}
	return core.DecimalScalar(d.str(n))
}

// columnKey is n's facet key, an element entry of an array column's
// Document: its canonical text; ok is false for a float's or a decimal's
// NaN or infinity, which has none.
func (d *Document) columnKey(n *node) (string, bool) {
	switch n.kind {
	case nodeTrue:
		return "true", true
	case nodeFalse:
		return "false", true
	case nodeString:
		return d.str(n), true
	}
	if n.flags&numberDecimal == 0 {
		return "", false
	}
	return d.str(n), true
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
		return scalarArray{}, fmt.Errorf("field %s: elements of %s: a Row holds an array as ColumnValue reads it, a Document or a []any of its elements", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
	}
	root := &d.nodes[d.root]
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
		return columnArray(f, v)
	}
	items, ok := v.([]any)
	if !ok {
		return scalarArray{}, fmt.Errorf("field %s: elements of %s: a Row holds an array path as PathValue reads it, a []any", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
	}
	a := scalarArray{items: items, field: f, reading: readMember}
	return a, nil
}

func (a *scalarArray) len() int {
	if a.doc != nil {
		return int(a.to - a.from)
	}
	return len(a.items)
}

// scalar is element i as the array's reading reads it. present is false
// for an element of no value of its type: a path's member of another type,
// or a NULL a Row holds.
func (a *scalarArray) scalar(i int) (s core.Scalar, present bool, err error) {
	if a.doc != nil {
		e := a.from + uint32(i)
		if a.reading == readMember {
			return readPathScalar(a.doc.scalarAt(e), a.field.Elem)
		}
		return a.doc.columnScalar(&a.doc.nodes[e]), true, nil
	}
	item := a.items[i]
	if a.reading == readMember {
		return readPathScalar(scalarOf(item), a.field.Elem)
	}
	if item == nil {
		return core.Scalar{}, false, nil
	}
	s, err = core.ScalarOf(elementInfo(a.field), item)
	return s, err == nil, err
}

// elementRow is s, an element of the array, as ElementRow holds it, boxed,
// for a condition the evaluator does not decide on s itself.
func (a *scalarArray) elementRow(s core.Scalar) ElementRow {
	r := ElementRow{Element: boxedScalar(s, elementInfo(a.field), a.reading)}
	return r
}

// key is element i's facet key as FacetKeys keys it; ok is false for an
// element of none.
func (a *scalarArray) key(i int) (string, bool, error) {
	if a.doc != nil {
		e := a.from + uint32(i)
		if a.reading == readMember {
			return memberFacetKey(a.doc.scalarAt(e), a.field.Elem)
		}
		key, ok := a.doc.columnKey(&a.doc.nodes[e])
		return key, ok, nil
	}
	if a.reading == readMember {
		return memberFacetKey(scalarOf(a.items[i]), a.field.Elem)
	}
	return valueFacetKey(a.items[i], a.field.Elem, a.field.NumberKind)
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

// holds reports an element equals s.
func (a *scalarArray) holds(s core.Scalar) (bool, error) {
	for i := range a.len() {
		e, present, err := a.scalar(i)
		if err != nil {
			return false, err
		}
		if present && sameScalar(e, s) {
			return true, nil
		}
	}
	return false, nil
}

// containsOperand is a `$contains`'s listed elements — its value, a list
// or one — as its array's reading reads them, to compare with the array's:
// want, the non-NULL ones; null, whether one is NULL, which no element
// equals; err, why one has no Scalar.
type containsOperand struct {
	want []core.Scalar
	null bool
	err  error
}

func newContainsOperand(reading scalarReading, elem core.TypeInfo, lit any) *containsOperand {
	listed, isList := core.AnySlice(lit)
	if !isList {
		listed = []any{lit}
	}
	o := &containsOperand{want: make([]core.Scalar, 0, len(listed))}
	for _, w := range listed {
		s, null, err := containedScalar(reading, elem, w)
		if err != nil {
			failed := &containsOperand{err: err}
			return failed
		}
		if null {
			o.null = true
			continue
		}
		o.want = append(o.want, s)
	}
	return o
}

// containedScalar is w, an element a `$contains` lists, as reading reads
// it; null reports it is NULL.
func containedScalar(reading scalarReading, elem core.TypeInfo, w any) (s core.Scalar, null bool, err error) {
	stored, null, err := core.StoredValue(w)
	if err != nil || null {
		return core.Scalar{}, null, err
	}
	s, err = operandScalar(reading, elem, stored)
	return s, false, err
}

// containsOperand is n's, a `$contains` on a scalar array read as reading
// reads it, read once when c compiled n.
func (c *CompiledFilter) containsOperand(n *FilterNode, reading scalarReading) *containsOperand {
	if c != nil {
		o, compiled := c.contains[n]
		if compiled {
			return o
		}
	}
	return newContainsOperand(reading, elementInfo(n.Field), n.Value)
}

// truth is `@>` on a: every listed element equals one of a's. One that is
// NULL equals none. The operand's err is the caller's to decide.
func (o *containsOperand) truth(a *scalarArray) (Truth, error) {
	if o.null {
		return False, nil
	}
	for _, w := range o.want {
		found, err := a.holds(w)
		if err != nil || !found {
			return False, err
		}
	}
	return True, nil
}

// compareColumnArray is n's truth on v, scalar array column n.Field's value
// (present false for NULL): a `$contains`, or a test decidedLeaf decides.
func (c *CompiledFilter) compareColumnArray(n *FilterNode, v any, present bool) (Truth, error) {
	f := n.Field
	t, decided, err := decidedLeaf(f, n.Op, n.Value, present)
	if decided || err != nil {
		return t, err
	}
	if n.Op != OpContains {
		return False, unsupportedOperator(f, n.Op)
	}
	a, err := columnArray(f, v)
	if err != nil {
		return False, err
	}
	o := c.containsOperand(n, readColumn)
	if o.err != nil {
		return False, fmt.Errorf("field %s: %w", f.ExternalName, o.err)
	}
	t, err = o.truth(&a)
	if err != nil {
		return False, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return t, nil
}

// someElement is `$some` / `$none` of n on a: EXISTS / NOT EXISTS of an
// element its condition holds for, or of any element for none. An element
// of no value of its type, a path's of another type, is none.
func (c *CompiledFilter) someElement(n *FilterNode, a *scalarArray) (Truth, error) {
	var cond *FilterNode
	if len(n.Children) > 0 {
		cond = n.Children[0]
	}
	found := false
	for i := range a.len() {
		s, present, err := a.scalar(i)
		if err != nil {
			return False, fmt.Errorf("field %s: %w", n.Field.ExternalName, err)
		}
		if !present {
			continue
		}
		if cond == nil {
			found = true
			break
		}
		t, err := c.elementTruth(cond, s, a)
		if err != nil {
			return False, err
		}
		if t == True {
			found = true
			break
		}
	}
	return truthOf(found == (n.Op == OpSome)), nil
}

// elementTruth is n's truth on s, an element of a, as Evaluate gives it on
// the element's ElementRow: $and, $or and $not of its conditions, a
// comparison of the element itself on s unboxed (compareScalarLeaf), any
// other condition on the element boxed.
func (c *CompiledFilter) elementTruth(n *FilterNode, s core.Scalar, a *scalarArray) (Truth, error) {
	if n == nil {
		return False, errors.New("filter: nil AST node")
	}
	switch n.Op {
	case OpAnd, OpOr:
		if len(n.Children) == 0 {
			return False, fmt.Errorf("filter: %s node has no children", n.Op)
		}
		k := newKleene(n.Op)
		for _, child := range n.Children {
			t, err := c.elementTruth(child, s, a)
			if err != nil {
				return False, err
			}
			if k.add(t) {
				return t, nil
			}
		}
		return k.undecided(), nil
	case OpNot:
		if len(n.Children) != 1 {
			return False, fmt.Errorf("filter: $not node has %d children, want 1", len(n.Children))
		}
		t, err := c.elementTruth(n.Children[0], s, a)
		if err != nil {
			return False, err
		}
		return negated(t), nil
	}
	if comparesValue(n) && isElement(n.Field) {
		return c.compareScalarLeaf(n, s, true, a.reading)
	}
	return c.evaluate(n, a.elementRow(s))
}
