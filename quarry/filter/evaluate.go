package filter

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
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
	s := fmt.Sprintf("Truth(%d)", uint8(t))
	return s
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
func (r RowFunc) Value(f *FieldSchema) (any, bool, error) {
	v, ok, err := r(f)
	return v, ok, err
}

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
		columnRef := columnOf(p.Table, p.Column, p.Expr)
		return columnRef
	}
	columnRef := columnOf(f.Table, f.Column, f.Expr)
	return columnRef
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
	s := c.Table + "." + c.Column
	return s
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
		err := columnError(f, column)
		return nil, false, err
	}
	v, ok := r(column)
	if !ok {
		err := columnError(f, column)
		return nil, false, err
	}
	if f.Path != nil {
		pathValue, matched, err := PathValue(v, f)
		return pathValue, matched, err
	}
	columnValue, matched, err := ColumnValue(f, v)
	return columnValue, matched, err
}

// column is the Go value the row holds under the column f reads.
func (r ColumnRow) column(f *FieldSchema) (any, error) {
	column := f.ColumnRef()
	if column.Column == "" && column.Expr == "" {
		err := columnError(f, column)
		return nil, err
	}
	v, ok := r(column)
	if !ok {
		err := columnError(f, column)
		return nil, err
	}
	return v, nil
}

// columnError is why a row holds no value of f under column.
func columnError(f *FieldSchema, column ColumnRef) error {
	if column.Column == "" && column.Expr == "" {
		err := fmt.Errorf("field %s names no column", f.ExternalName)
		return err
	}
	err := fmt.Errorf("field %s: the row has no column %q", f.ExternalName, column)
	return err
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
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return nil, false, err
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
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return nil, false, err
		}
		return doc, true, nil
	case f.DataType == core.FieldTypeArray:
		arrayValue, ok, err := columnArrayValue(f, v)
		return arrayValue, ok, err
	case f.DataType == core.FieldTypeGeo || f.DataType == core.FieldTypeAny:
		return v, true, nil
	}
	scalar, present, err := core.StoredScalar(f.DataType, f.NumberKind, v)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return nil, false, err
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
		err := fmt.Errorf("field %s: an array column holds a slice or a JSON array, got %s", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
		return nil, false, err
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
	reading := elementReading(f)
	if reading != readColumn || !core.IsKeyType(f.Elem) {
		err := fmt.Errorf("field %s: decode array: not a column array of an ordered element type (%s of %q)", f.ExternalName, f.DataType, f.Elem)
		return Document{}, err
	}
	decoded, err := decodeJSON(text)
	if err != nil {
		err = fmt.Errorf("field %s: decode array: %w", f.ExternalName, err)
		return Document{}, err
	}
	items, ok := decoded.([]any)
	if !ok {
		err = fmt.Errorf("field %s: decode array: the text holds no JSON array", f.ExternalName)
		return Document{}, err
	}
	elements, _, err := columnElementValues(f, items)
	if err != nil {
		return Document{}, err
	}
	doc, err := arrayDocument(elementInfo(f), text, elements)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return Document{}, err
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
		ok := e == item
		return ok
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
	kind := rv.Kind()
	switch kind {
	case reflect.Map, reflect.Slice:
		isNil := rv.IsNil()
		return isNil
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
// Evaluate compiles root (CompileFilter) and evaluates row, so it refuses
// a filter CompileFilter refuses, whatever the row; a backend evaluating
// many rows compiles the filter once.
func Evaluate(root *FilterNode, row Row) (Truth, error) {
	compiled, err := CompileFilter(root)
	if err != nil {
		return False, err
	}
	truth, err := compiled.Evaluate(row)
	return truth, err
}

// kleene is an $and's or an $or's truth as its children's are folded in:
// a False child decides an $and, a True child an $or; otherwise an Unknown
// child leaves it Unknown.
type kleene struct {
	decides Truth
	unknown bool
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
	undecided := truthOf(k.decides == False)
	return undecided
}

// negated is $not's truth of t: Unknown stays Unknown.
func negated(t Truth) Truth {
	if t == Unknown {
		return t
	}
	truth := truthOf(t == False)
	return truth
}

// documentArray is the elements of v, JSON array document f's value in
// Row's domain, decoded JSON: an array's, none for a document that is not
// an array. Any other value is an error, so a document a Row holds in
// another form never reads as one without elements.
func documentArray(f *FieldSchema, v any) ([]any, error) {
	items, ok := v.([]any)
	if ok {
		return items, nil
	}
	if isDecodedJSON(v) {
		return nil, nil
	}
	err := fmt.Errorf("field %s: elements of %s: a Row holds a document as decoded JSON or a Document", f.ExternalName, gowalker.TypeText(reflect.TypeOf(v)))
	return nil, err
}

// isDecodedJSON reports a value of a type decoded JSON holds: an object,
// an array, a string, a bool, nil, or a number as jsonNumber reads a
// member (json.Number, or a Go number as encoding/json writes one).
func isDecodedJSON(v any) bool {
	switch v.(type) {
	case nil, map[string]any, []any, string, bool:
		return true
	}
	ok := core.IsNumber(v)
	return ok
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
		ok := r.Element != nil
		return r.Element, ok, nil
	}
	if !isElementPath(f) {
		err := fmt.Errorf("field %s is not an element path", f.ExternalName)
		return nil, false, err
	}
	elem := r.Element
	d, held := asDocument(elem)
	if held {
		v, present, err := d.pathValue(f.Path.Segments, f.DataType, f.Elem)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return nil, false, err
		}
		return v, present, nil
	}
	obj, ok := elem.(map[string]any)
	if !ok {
		if isDecodedJSON(elem) {
			return nil, false, nil
		}
		err := fmt.Errorf("field %s: element %s is not decoded JSON", f.ExternalName, gowalker.TypeText(reflect.TypeOf(elem)))
		return nil, false, err
	}
	v, present, err := decodedPathValue(obj, f.Path.Segments, f.DataType, f.Elem)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return nil, false, err
	}
	return v, present, nil
}
