package filter

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// Truth is the value of a filter on one row under SQL's three-valued logic.
// A row is selected only when its filter is True.
type Truth uint8

const (
	False Truth = iota
	True
	Unknown
)

func (t Truth) String() string {
	switch t {
	case False:
		return "false"
	case True:
		return "true"
	case Unknown:
		return "unknown"
	}
	return fmt.Sprintf("Truth(%d)", uint8(t))
}

func truthOf(b bool) Truth {
	if b {
		return True
	}
	return False
}

// Row is one row a filter is evaluated on. Value is the value of field f in
// the canonical domain filter values are normalized to, and present false
// for SQL NULL:
//
//   - strings, UUIDs (lower-case text), timestamps (core.TimestampLayout
//     text) and dates (civil date text) as string;
//   - integers as int64, or uint64 above math.MaxInt64; floats as finite
//     float64; decimals as canonical text (core.DecimalText);
//   - booleans as bool;
//   - documents decoded from JSON (map[string]any, []any, string, bool, nil,
//     json.Number);
//   - arrays as []any of their elements, each in its element type's
//     domain, or as the Document DecodeArray reads them into;
//   - a geo field's JSONB point as a document, or its JSON text, whose lat
//     and lon members (GeoFieldConfig's keys) hold numbers, or strings
//     holding numbers as PostgreSQL casts them to float8; a member missing,
//     null or holding anything else makes the point NULL.
//
// A path's value is what PathValue reads from its document. ColumnRow reads
// a row stored as Go values into this domain; ColumnValue converts one value.
type Row interface {
	Value(f *FieldSchema) (v any, present bool, err error)
}

// RowFunc adapts a function to Row.
type RowFunc func(f *FieldSchema) (any, bool, error)

// Value calls r.
func (r RowFunc) Value(f *FieldSchema) (any, bool, error) { return r(f) }

// ColumnRef is the stored column a field reads, as a ColumnRow looks it
// up: Column of Table (a path's document column, for a path), or Expr
// alone for a computed field, whose Table and Column are then empty. It
// holds the field's own strings, so a lookup builds no name per row.
type ColumnRef struct {
	Table  string
	Column string
	Expr   string
}

// ColumnRef is the stored column a ColumnRow reads f from: Column of
// Table, a path's document column, or Expr for a computed field.
func (f *FieldSchema) ColumnRef() ColumnRef {
	p := f.Path
	if p != nil {
		return columnOf(p.Table, p.Column, p.Expr)
	}
	return columnOf(f.Table, f.Column, f.Expr)
}

// columnOf is the column a field with these Table, Column and Expr reads.
func columnOf(table, column, expr string) ColumnRef {
	ref := ColumnRef{Table: table, Column: column}
	if expr != "" {
		ref = ColumnRef{Expr: expr}
	}
	return ref
}

// String is the name a row keyed by name holds c under: table.column,
// unquoted (records.name), the bare column without a table, or the
// expression of a computed field.
func (c ColumnRef) String() string {
	switch {
	case c.Expr != "":
		return c.Expr
	case c.Table == "":
		return c.Column
	}
	return c.Table + "." + c.Column
}

// ColumnRow is a Row stored by column: it returns the Go value held under
// the column a field reads (ColumnRef), and false when the row has no such
// column. A missing column is an error, so a misspelt column cannot read
// as NULL. Columns read through ColumnValue, paths through PathValue.
type ColumnRow func(column ColumnRef) (value any, ok bool)

// Value reads f from the row's columns. It reads the column as column
// does, in line: it runs for every row a filter reads, and the call is too
// large to inline.
func (r ColumnRow) Value(f *FieldSchema) (any, bool, error) {
	column := f.ColumnRef()
	if column.Column == "" && column.Expr == "" {
		return nil, false, columnError(f, column)
	}
	v, ok := r(column)
	if !ok {
		return nil, false, columnError(f, column)
	}
	if f.Path != nil {
		return PathValue(v, f)
	}
	return ColumnValue(f, v)
}

// column is the Go value the row holds under the column f reads.
func (r ColumnRow) column(f *FieldSchema) (any, error) {
	column := f.ColumnRef()
	if column.Column == "" && column.Expr == "" {
		return nil, columnError(f, column)
	}
	v, ok := r(column)
	if !ok {
		return nil, columnError(f, column)
	}
	return v, nil
}

// columnError is why a row holds no value of f under column.
func columnError(f *FieldSchema, column ColumnRef) error {
	if column.Column == "" && column.Expr == "" {
		return fmt.Errorf("field %s names no column", f.ExternalName)
	}
	return fmt.Errorf("field %s: the row has no column %q", f.ExternalName, column)
}

// ColumnValue is a stored column value v of field f in the domain Row
// describes, and false for SQL NULL: a nil pointer, interface, map or slice,
// or a driver.Valuer whose value is nil. A document is a Document (or
// *Document) as it is, or decoded from its JSON text (string, []byte,
// json.RawMessage) or encoding; an array's elements normalize to f.Elem,
// held as a []any, and an array's Document (DecodeArray) is returned as it
// is; a scalar is f's type's stored value (core.StoredScalar: read as the
// database holds it, then normalized as a stored value), so it compares as
// SQL compares it: a time.Time a driver scans a DATE into as its day, a
// float's NaN after +Infinity. The value may be v's own — a Document, or a
// []any whose every element is already its value — so the caller must not
// change it.
func ColumnValue(f *FieldSchema, v any) (any, bool, error) {
	switch d := v.(type) {
	case *Document:
		if d == nil {
			return nil, false, nil
		}
	case Document:
	default:
		var err error
		v, err = core.Deref(v)
		if err != nil {
			return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
		if v == nil || isNilReference(v) {
			return nil, false, nil
		}
	}
	switch {
	case core.IsDocument(f.DataType):
		if holdsDocument(v) {
			return v, true, nil
		}
		doc, err := decodedDocument(v)
		if err != nil {
			return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
		return doc, true, nil
	case f.DataType == core.FieldTypeArray:
		return columnArrayValue(f, v)
	case f.DataType == core.FieldTypeGeo || f.DataType == core.FieldTypeAny:
		return v, true, nil
	}
	scalar, present, err := core.StoredScalar(f.DataType, f.NumberKind, v)
	if err != nil {
		return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return scalar, present, nil
}

// columnArrayValue is ColumnValue of v, a value of array column f other
// than NULL: an array's Document (DecodeArray) as it is, otherwise a []any
// of its elements, each normalized to f.Elem, with a NULL element no
// element, as the SQL element renderings skip it (a PostgreSQL array holds
// NULLs whatever the Go type is). A []any whose every element is already
// its value is returned as it is, as a stored scalar is
// (core.StoredScalar).
func columnArrayValue(f *FieldSchema, v any) (any, bool, error) {
	d, held := asDocument(v)
	if held && d.columnElements() {
		return d, true, nil
	}
	items, ok := core.AnySlice(v)
	if !ok {
		items, ok = jsonArray(v)
	}
	if !ok {
		return nil, false, fmt.Errorf("field %s: an array column holds a slice or a JSON array, got %s", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
	}
	elements, held, err := columnElementValues(f, items)
	if err != nil {
		return nil, false, err
	}
	_, list := v.([]any)
	if held && list {
		return v, true, nil // v holds items; boxing them again would allocate
	}
	return elements, true, nil
}

// DecodeArray reads text, the JSON text of array column f's value as
// SQLite and the memory store hold one, into the Document a filter, a facet
// and ColumnValue read its elements from without decoding it again: each
// element is the value ColumnValue normalizes it to, a NULL element none,
// laid out with no pointer for the collector to scan. A store decodes each
// row's once, as the row is written. It is an error for a field that is no
// scalar array column, for an element type of no order (core.IsKeyType
// false), which only a schema built by hand declares, for text that holds
// no JSON array, and for an element of another type.
func DecodeArray(f *FieldSchema, text string) (Document, error) {
	if elementReading(f) != readColumn || !core.IsKeyType(f.Elem) {
		return Document{}, fmt.Errorf("field %s: decode array: not a column array of an ordered element type (%s of %q)", f.ExternalName, f.DataType, f.Elem)
	}
	decoded, err := decodeJSON(text)
	if err != nil {
		return Document{}, fmt.Errorf("field %s: decode array: %w", f.ExternalName, err)
	}
	items, ok := decoded.([]any)
	if !ok {
		return Document{}, fmt.Errorf("field %s: decode array: the text holds no JSON array", f.ExternalName)
	}
	elements, _, err := columnElementValues(f, items)
	if err != nil {
		return Document{}, err
	}
	doc, err := arrayDocument(elementInfo(f), text, elements)
	if err != nil {
		return Document{}, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return doc, nil
}

// columnElementValues is items, an array column f's elements, each in its
// element type's domain (ColumnValue), NULLs dropped; held reports items
// is that already, and is returned as it is: out stays items until an
// element is not.
func columnElementValues(f *FieldSchema, items []any) (out []any, held bool, err error) {
	elem := &FieldSchema{ExternalName: f.ExternalName, DataType: f.Elem, NumberKind: f.NumberKind}
	for i, item := range items {
		e, present, err := ColumnValue(elem, item)
		if err != nil {
			return nil, false, err
		}
		if out == nil && present && heldElement(e, item) {
			continue
		}
		if out == nil {
			out = make([]any, i, len(items))
			copy(out, items[:i])
		}
		if present {
			out = append(out, e)
		}
	}
	if out == nil {
		return items, true, nil
	}
	return out, false, nil
}

// heldElement reports e, an array element's value, is item, the element as
// the list holds it: a scalar the list already holds as its value. A
// document or list is never held, so no comparison is of values Go cannot
// compare.
func heldElement(e, item any) bool {
	switch e.(type) {
	case string, bool, int64, uint64, float64:
		return e == item
	}
	return false
}

// jsonArray decodes an array held as JSON text, as SQLite stores one, or
// as a Document.
func jsonArray(v any) ([]any, bool) {
	switch v.(type) {
	case string, []byte, json.RawMessage, Document, *Document:
	default:
		return nil, false
	}
	doc, err := decodedDocument(v)
	if err != nil {
		return nil, false
	}
	arr, ok := doc.([]any)
	return arr, ok
}

func isNilReference(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map, reflect.Slice:
		return rv.IsNil()
	}
	return false
}

// Evaluate is the reference evaluator of a filter: the truth SQL gives root
// on row, under the rules the SQL dialects render and filtertest holds every
// backend to. A nil root is True.
//
//   - $and, $or and $not are three-valued; a comparison with a NULL value is
//     Unknown.
//   - $in: [] is False and $nin: [] True, NULL or not.
//   - A key set (PolicyConstraint.Fields under $in) holds where every
//     column equals its position in one of the keys.
//   - Scalars compare in their type's one order (core.CompareCanonical):
//     numbers and decimals by exact value, strings by code point, UUIDs,
//     timestamps and dates by canonical text, booleans as false < true.
//   - Documents compare as jsonb does (core.JSONEqual, JSONContains, JSONHasKey);
//     an array $contains every listed element; $like and $ilike match as
//     MatchLike; $some / $none test a document's elements, or a scalar
//     array's (an array column's, or an array path's elements of its type).
//   - SQL's unknown (OpUnknown) is Unknown; so is a membership or raw-SQL
//     predicate, which therefore never admits a row its SQL would refuse. Resolve memberships and relation predicates first
//     (ResolveMemberships); an unresolved relation predicate is an error.
//   - Geo operators decide a JSONB point as PostGIS does: $near by the
//     WGS 84 geodesic distance (ST_DWithin on geography), $within and
//     $intersects a box or polygon planar in lon/lat, boundary included. A
//     point on native geometry or geography storage is an error (E2115).
//
// Evaluate compares a set's members with the row's value one by one; a
// backend evaluating many rows compiles the filter once (CompileFilter).
func Evaluate(root *FilterNode, row Row) (Truth, error) {
	if root == nil {
		return True, nil
	}
	var uncompiled *CompiledFilter
	return uncompiled.evaluate(root, row)
}

// evaluate is n's truth on row, each set c compiled read through its
// index; a nil c compiled none.
func (c *CompiledFilter) evaluate(n *FilterNode, row Row) (Truth, error) {
	if n == nil {
		return False, errors.New("filter: nil AST node")
	}
	switch n.Op {
	case OpAnd, OpOr:
		return c.evaluateLogical(n, row)
	case OpNot:
		if len(n.Children) != 1 {
			return False, fmt.Errorf("filter: $not node has %d children, want 1", len(n.Children))
		}
		t, err := c.evaluate(n.Children[0], row)
		if err != nil {
			return t, err
		}
		return negated(t), nil
	case OpUnknown, OpRawSQL, OpMember:
		return Unknown, nil
	case OpKeyIn:
		if n.Keys == nil {
			return False, errors.New("filter: key set node has no keys")
		}
		k := c.keySet(n)
		if k != nil {
			return c.evaluateKeySet(k, row)
		}
		return c.evaluate(n.Keys.expand(), row)
	}
	f := n.Field
	if f == nil {
		return False, fmt.Errorf("filter: $%s condition has no field schema", n.Op)
	}
	if f.Relation != nil {
		return False, unresolvableRelation(f, "is evaluated outside SQL only once resolved (ResolveMemberships)")
	}
	if n.Op == OpSome || n.Op == OpNone {
		return c.evaluateElements(n, row)
	}
	if !comparesValue(n) {
		return evaluateGeo(n, row)
	}
	if f.Path != nil {
		doc, held, err := pathDocument(f, row)
		if err != nil {
			return False, err
		}
		if held {
			return c.compareMember(n, doc)
		}
	}
	v, present, err := row.Value(f)
	if err != nil {
		return False, err
	}
	if f.DataType == core.FieldTypeArray && elementReading(f) == readColumn {
		return c.compareColumnArray(n, v, present)
	}
	return compareLeaf(f, n.Op, n.Value, v, present, c.memberSet(n))
}

// comparesValue reports n compares its field's value with its own
// (compareLeaf): a condition on a field of the row's table, no logical,
// key-set, membership or elements node, nor a geo predicate on a geo
// field.
func comparesValue(n *FilterNode) bool {
	switch n.Op {
	case OpAnd, OpOr, OpNot, OpUnknown, OpRawSQL, OpMember, OpKeyIn, OpSome, OpNone:
		return false
	}
	f := n.Field
	if f == nil || f.Relation != nil {
		return false
	}
	return !isGeoOp(n.Op) || f.DataType != core.FieldTypeGeo
}

// evaluateLogical applies Kleene AND / OR: a False (AND) or True (OR) child
// decides; otherwise any Unknown child makes the node Unknown.
func (c *CompiledFilter) evaluateLogical(n *FilterNode, row Row) (Truth, error) {
	if len(n.Children) == 0 {
		return False, fmt.Errorf("filter: %s node has no children", n.Op)
	}
	k := newKleene(n.Op)
	for _, child := range n.Children {
		t, err := c.evaluate(child, row)
		if err != nil {
			return False, err
		}
		if k.add(t) {
			return t, nil
		}
	}
	return k.undecided(), nil
}

// kleene is an $and's or an $or's truth as its children's are folded in:
// a False child decides an $and, a True child an $or; otherwise an Unknown
// child leaves it Unknown.
type kleene struct {
	decides Truth
	unknown bool
}

func newKleene(op FilterOperator) kleene {
	k := kleene{decides: False}
	if op == OpOr {
		k.decides = True
	}
	return k
}

// add folds a child's truth t in, reporting whether t decides the node.
func (k *kleene) add(t Truth) bool {
	switch t {
	case k.decides:
		return true
	case Unknown:
		k.unknown = true
	}
	return false
}

// undecided is the node's truth when no child decides it.
func (k *kleene) undecided() Truth {
	if k.unknown {
		return Unknown
	}
	return truthOf(k.decides == False)
}

// negated is $not's truth of t: Unknown stays Unknown.
func negated(t Truth) Truth {
	if t == Unknown {
		return t
	}
	return truthOf(t == False)
}

// evaluateElements is $some / $none on a JSON array document or a scalar
// array: EXISTS / NOT EXISTS of an element its child holds for. A NULL
// array, or a document that is not an array, has no elements, so the
// predicate is never Unknown.
func (c *CompiledFilter) evaluateElements(n *FilterNode, row Row) (Truth, error) {
	f := n.Field
	if f.Elements == nil {
		if !isScalarArray(f) {
			return False, fmt.Errorf("filter: $%s on %s: the field has no elements", n.Op, f.ExternalName)
		}
		return c.scalarElements(n, row)
	}
	v, present, err := row.Value(f)
	if err != nil {
		return False, err
	}
	if !present {
		return truthOf(n.Op == OpNone), nil
	}
	doc, held := asDocument(v)
	if held {
		return c.documentElements(n, doc)
	}
	elems, err := documentArray(f, v)
	if err != nil {
		return False, err
	}
	child, direct := elementCondition(n)
	found := false
	for _, e := range elems {
		if len(n.Children) == 0 {
			found = true
			break
		}
		var t Truth
		if direct {
			t, err = compareLeaf(child.Field, child.Op, child.Value, e, e != nil, c.memberSet(child))
		} else {
			t, err = c.evaluate(child, ElementRow{Element: e})
		}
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

// scalarElements is `$some` / `$none` of n on a scalar array: a path's
// read in place from the Document the row holds its document in, a
// column's, or a path's the row holds otherwise, from its value.
func (c *CompiledFilter) scalarElements(n *FilterNode, row Row) (Truth, error) {
	f := n.Field
	if f.Path != nil {
		doc, held, err := pathDocument(f, row)
		if err != nil {
			return False, err
		}
		if held {
			i, found := doc.path(f.Path.Segments)
			a := memberArray(f, doc, i, found)
			return c.someElement(n, &a)
		}
	}
	v, present, err := row.Value(f)
	if err != nil {
		return False, err
	}
	if !present {
		return truthOf(n.Op == OpNone), nil
	}
	a, err := readArray(f, v)
	if err != nil {
		return False, err
	}
	return c.someElement(n, &a)
}

// elementCondition is n's condition on each element, nil for none, and
// whether it is a condition on the element itself, which an element is
// compared with directly (compareLeaf), as ElementRow reads it, without
// boxing a row for each element.
func elementCondition(n *FilterNode) (*FilterNode, bool) {
	if len(n.Children) == 0 {
		return nil, false
	}
	child := n.Children[0]
	return child, child != nil && comparesValue(child) && isElement(child.Field)
}

// documentArray is the elements of v, JSON array document f's value in
// Row's domain, decoded JSON: an array's, none for a document that is not
// an array. Any other value is an error, so a document a Row holds in
// another form never reads as one without elements.
func documentArray(f *FieldSchema, v any) ([]any, error) {
	if items, ok := v.([]any); ok {
		return items, nil
	}
	if isDecodedJSON(v) {
		return nil, nil
	}
	return nil, fmt.Errorf("field %s: elements of %s: a Row holds a document as decoded JSON or a Document", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
}

// isDecodedJSON reports a value of a type decoded JSON holds: an object,
// an array, a string, a bool, nil, or a number as jsonNumber reads a
// member (json.Number, or a Go number as encoding/json writes one).
func isDecodedJSON(v any) bool {
	switch v.(type) {
	case nil, map[string]any, []any, string, bool:
		return true
	}
	return core.IsNumber(v)
}

// ElementRow is the Row a `$some` / `$none` condition is evaluated on: one
// element of its array, as Evaluate tests each. Element is an element of a
// JSON array document as DocumentElements decodes it, or of a scalar array
// in its element type's domain, as ColumnValue holds a column's and
// PathValue a path's.
//
// A scalar array's element field (FieldSchema.Element) reads Element
// itself. An element path (a field of FieldSchema.Elements) reads
// Element's member as PathValue reads a document's, and is absent on an
// element that is not an object. Element is already decoded, so a string
// element is a JSON string, never JSON text to decode. A document's element
// is decoded JSON — a map[string]any, []any, string, bool, nil or number
// (json.Number, or a Go number as encoding/json writes one) — or a Document
// (or *Document) holding it; an element path on any other Element is an
// error, as is a field that is neither.
type ElementRow struct{ Element any }

// Value reads f from the element.
func (r ElementRow) Value(f *FieldSchema) (any, bool, error) {
	if isElement(f) {
		return r.Element, r.Element != nil, nil
	}
	if !isElementPath(f) {
		return nil, false, fmt.Errorf("field %s is not an element path", f.ExternalName)
	}
	elem := r.Element
	d, held := asDocument(elem)
	if held {
		v, present, err := d.pathValue(f.Path.Segments, f.DataType, f.Elem)
		if err != nil {
			return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
		return v, present, nil
	}
	obj, ok := elem.(map[string]any)
	if !ok {
		if isDecodedJSON(elem) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("field %s: element %s is not decoded JSON", f.ExternalName, gowalker.TypeText(reflect.TypeOf(elem)))
	}
	v, present, err := decodedPathValue(obj, f.Path.Segments, f.DataType, f.Elem)
	if err != nil {
		return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return v, present, nil
}

// compareLeaf answers one comparison of the row's value v (present false for
// NULL) with the filter's value lit, a `$in` / `$nin` set's through members
// when it was compiled (CompileFilter), nil when not.
func compareLeaf(f *FieldSchema, op FilterOperator, lit, v any, present bool, members *memberIndex) (Truth, error) {
	t, decided, err := decidedLeaf(f, op, lit, present)
	if decided || err != nil {
		return t, err
	}
	switch {
	case core.IsDocument(f.DataType):
		return compareDocument(f, op, lit, v)
	case f.DataType == core.FieldTypeArray:
		return arrayContains(f, lit, v)
	}
	switch op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
		operand, null, err := storedOperand(f, lit)
		if err != nil || null {
			return Unknown, err
		}
		c, err := compareScalar(f, f.DataType, v, operand)
		if err != nil {
			return False, err
		}
		return truthOf(ordered(c, op)), nil
	case OpIn, OpNin:
		if members != nil {
			t, decided, err := members.truth(f, op, v)
			if decided || err != nil {
				return t, err
			}
		}
		return membershipTruth(f, op, lit, v)
	case OpContains, OpLike, OpILike:
		s, ok := v.(string)
		pattern, pok := lit.(string)
		if !ok || !pok {
			return False, fmt.Errorf("field %s: $%s compares strings, got %s and %s", f.ExternalName, op, gowalker.TypeText(reflect.TypeOf(v)), gowalker.TypeText(reflect.TypeOf(lit)))
		}
		if op == OpContains {
			return truthOf(strings.Contains(s, pattern)), nil
		}
		return truthOf(MatchLike(s, pattern, op == OpILike)), nil
	}
	return False, unsupportedOperator(f, op)
}

// decidedLeaf is a comparison's truth where it is decided before the value
// is compared, decided false otherwise: an operator the type does not
// define, which fails on every row, NULL or not; a NULL test; an empty
// set, IN () false and NOT IN () true; and a NULL value, Unknown.
func decidedLeaf(f *FieldSchema, op FilterOperator, lit any, present bool) (Truth, bool, error) {
	if op == OpExists {
		return False, true, fmt.Errorf("field %s: $exists reaches evaluation only as the parser's $null / $not_null", f.ExternalName)
	}
	if !slices.Contains(typeOperators[f.DataType], op) {
		return False, true, unsupportedOperator(f, op)
	}
	switch op {
	case OpNull:
		return truthOf(!present), true, nil
	case OpNotNull:
		return truthOf(present), true, nil
	case OpIn, OpNin:
		set, isList := core.AnySlice(lit)
		if isList && len(set) == 0 {
			return truthOf(op == OpNin), true, nil
		}
	}
	return Unknown, !present, nil
}

// membershipTruth is SQL's `v IN (…)`: True on an equal member; otherwise
// Unknown when a member is NULL, else False. NOT IN is its negation.
func membershipTruth(f *FieldSchema, op FilterOperator, lit, v any) (Truth, error) {
	set, ok := core.AnySlice(lit)
	if !ok {
		return False, fmt.Errorf("field %s: $%s requires an array value, got %s", f.ExternalName, op, gowalker.TypeText(reflect.TypeOf(lit)))
	}
	in, null := False, false
	for _, m := range set {
		member, isNull, err := storedOperand(f, m)
		if err != nil {
			return False, err
		}
		if isNull {
			null = true
			continue
		}
		c, err := compareScalar(f, f.DataType, v, member)
		if err != nil {
			return False, err
		}
		if c == 0 {
			in = True
			break
		}
	}
	if in == False && null {
		return Unknown, nil
	}
	if op == OpNin {
		return truthOf(in == False), nil
	}
	return in, nil
}

// storedOperand is a filter value as the statement binds it
// (core.StoredValue), and whether it is SQL NULL: nil, a nil pointer or a
// NULL Valuer, which no comparison holds for or against.
func storedOperand(f *FieldSchema, lit any) (any, bool, error) {
	operand, null, err := core.StoredValue(lit)
	if err != nil {
		return nil, false, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return operand, null, nil
}

// compareScalar orders a row value against a filter value of type t, both in
// the canonical domain, in the type's one order (core.CompareCanonical). A
// document's number member, which a path's value and its array's elements
// carry as a json.Number (PathValue), compares exactly, as a decimal
// (memberType), as PostgreSQL compares it; a column's number is never one
// (ColumnValue).
func compareScalar(f *FieldSchema, t core.FieldType, v, lit any) (int, error) {
	if !core.IsKeyType(t) {
		return 0, fmt.Errorf("field %s: type %q has no scalar comparison", f.ExternalName, t)
	}
	typ := core.TypeInfo{Type: t, NumberKind: f.NumberKind}
	_, member := v.(json.Number)
	if member {
		typ = memberType(t)
	}
	c, err := core.CompareCanonical(typ, v, lit)
	if err != nil {
		return 0, fmt.Errorf("field %s: %w", f.ExternalName, err)
	}
	return c, nil
}

// ordered applies a comparison operator to c, the sign of value - literal.
func ordered(c int, op FilterOperator) bool {
	switch op {
	case OpEq:
		return c == 0
	case OpNe:
		return c != 0
	case OpGt:
		return c > 0
	case OpGte:
		return c >= 0
	case OpLt:
		return c < 0
	}
	return c <= 0
}

// compareDocument compares a document as jsonb does: decoded JSON as
// core.JSONEqual, JSONContains and JSONHasKey read it, a Document on its
// entries alike (documentTruth).
func compareDocument(f *FieldSchema, op FilterOperator, lit, doc any) (Truth, error) {
	d, held := asDocument(doc)
	if held {
		return documentTruth(f, op, lit, d)
	}
	switch op {
	case OpEq:
		return truthOf(core.JSONEqual(doc, lit)), nil
	case OpNe:
		return truthOf(!core.JSONEqual(doc, lit)), nil
	case OpContains:
		return truthOf(JSONContains(doc, lit)), nil
	case OpHasKey:
		key, ok := lit.(string)
		if !ok {
			return False, hasKeyOperand(f, lit)
		}
		return truthOf(JSONHasKey(doc, key)), nil
	}
	return False, unsupportedOperator(f, op)
}

// arrayContains is an array's `@>` on its elements boxed, a []any: every
// listed element equals one of the array's. It decides an array path's
// members read boxed (compareArrayMember) and an array of no element type;
// a scalar array column's elements are compared unboxed
// (compareColumnArray).
func arrayContains(f *FieldSchema, lit, v any) (Truth, error) {
	want, ok := core.AnySlice(lit)
	if !ok {
		want = []any{lit}
	}
	have, ok := v.([]any)
	if !ok {
		return False, fmt.Errorf("field %s: an array value is []any, got %s", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
	}
	for _, w := range want {
		found := false
		for _, h := range have {
			c, err := compareScalar(f, f.Elem, h, w)
			if err != nil {
				return False, err
			}
			if c == 0 {
				found = true
				break
			}
		}
		if !found {
			return False, nil
		}
	}
	return True, nil
}
