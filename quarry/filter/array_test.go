//go:build unit

package filter

import (
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// mustDocument is text read as a document's Document.
func mustDocument(t *testing.T, text string) *Document {
	t.Helper()
	d, err := DecodeDocumentString(text)
	require.NoError(t, err)
	document := &d
	return document
}

// heldElements are d's elements, an array column f's Document, boxed as
// ColumnValue holds a slice's.
func heldElements(t *testing.T, f *FieldSchema, d *Document) []any {
	t.Helper()
	a, err := columnArray(f, d)
	require.NoError(t, err)
	out := make([]any, 0, a.len())
	for i := range a.len() {
		s, present, err := a.scalar(i)
		require.NoError(t, err)
		require.True(t, present)
		out = append(out, s.Value(elementInfo(f)))
	}
	return out
}

// An array column's JSON text is read as a Document (DecodeArray) whose
// every element is the Scalar the element's value compares as, keyed as a
// facet keys the value, and boxed back to that value: what ColumnValue
// reads the same text as. ColumnValue returns the Document as it is.
func TestArrayDocument(t *testing.T) {
	array := func(elem core.FieldType, kind reflect.Kind) *FieldSchema {
		f := &FieldSchema{ExternalName: "f", DataType: core.FieldTypeArray, Elem: elem, NumberKind: kind}
		return f
	}
	for _, tt := range []struct {
		name  string
		field *FieldSchema
		text  string
		// arena reports a span the text does not hold as written.
		arena bool
	}{
		{"strings", array(core.FieldTypeString, reflect.Invalid), `["a","b","a,b",""]`, false},
		{"a NULL element is none", array(core.FieldTypeString, reflect.Invalid), `["a",null,"b"]`, false},
		{"an escaped string", array(core.FieldTypeString, reflect.Invalid), `["a\"b"]`, true},
		{"UUIDs, lower-cased", array(core.FieldTypeUUID, reflect.Invalid), `["0198A3C2-7A1E-7C00-8000-000000000001"]`, true},
		{"timestamps, canonical", array(core.FieldTypeTimestamp, reflect.Invalid), `["2026-01-02T03:04:05Z"]`, true},
		{"dates", array(core.FieldTypeDate, reflect.Invalid), `["2026-01-02"]`, false},
		{"integers", array(core.FieldTypeInt, reflect.Int64), `[1,-2,9223372036854775807]`, false},
		{"unsigned integers above int64", array(core.FieldTypeInt, reflect.Uint64), `[18446744073709551615,3]`, false},
		{"floats written past their precision", array(core.FieldTypeFloat, reflect.Float64), `[1.0000000000000000001,2.5,-0]`, true},
		{"float32s at their precision", array(core.FieldTypeFloat, reflect.Float32), `[0.1,16777217]`, true},
		{"decimals by canonical text", array(core.FieldTypeDecimal, reflect.Invalid), `[1.50,"2",1e2,"NaN","-Infinity"]`, true},
		{"booleans", array(core.FieldTypeBool, reflect.Invalid), `[true,false]`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			decoded, err := DecodeArray(tt.field, tt.text)
			require.NoError(t, err)
			doc := &decoded
			require.True(t, doc.columnElements())
			assert.Equal(t, tt.text, doc.Text())
			assert.Equal(t, tt.arena, len(doc.data) > len(tt.text), "arena")
			held, present, err := ColumnValue(tt.field, doc)
			require.NoError(t, err)
			require.True(t, present)
			assert.Same(t, doc, held, "ColumnValue returns the Document as it is")

			want, present, err := ColumnValue(tt.field, tt.text)
			require.NoError(t, err)
			require.True(t, present)
			values, ok := want.([]any)
			require.True(t, ok, "JSON text reads as a []any")
			assert.Equal(t, values, heldElements(t, tt.field, doc), "elements boxed as ColumnValue reads them")

			a, err := columnArray(tt.field, doc)
			require.NoError(t, err)
			require.Equal(t, len(values), a.len())
			for i, v := range values {
				s, present, err := a.scalar(i)
				require.NoError(t, err)
				require.True(t, present)
				of, err := core.ScalarOf(elementInfo(tt.field), v)
				require.NoError(t, err)
				assert.Equal(t, of, s, "element %d (%v) is the Scalar its value compares as", i, v)
				key, keyed, err := a.key(i)
				require.NoError(t, err)
				nonFinite := core.NonFinite(tt.field.Elem, v)
				assert.Equal(t, !nonFinite, keyed, "element %d (%v) keyed", i, v)
				if nonFinite {
					continue
				}
				wantKey, err := core.CanonicalText(elementInfo(tt.field), v)
				require.NoError(t, err)
				assert.Equal(t, wantKey, key, "element %d (%v) facet key is its canonical text", i, v)
			}
		})
	}
}

// A float array's NaN and infinities, which only a slice holds (JSON text
// writes none), are elements of no facet key that compare as
// core.CompareScalars orders them: NaN equal to NaN, after every number.
func TestArrayDocument_NonFiniteFloats(t *testing.T) {
	elem := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}
	doc, err := arrayDocument(elem, "", []any{math.NaN(), math.Inf(1), math.Inf(-1), 3.0})
	require.NoError(t, err)
	f := &FieldSchema{ExternalName: "f", DataType: core.FieldTypeArray, Elem: core.FieldTypeFloat, NumberKind: reflect.Float64}
	a, err := columnArray(f, &doc)
	require.NoError(t, err)
	var keys []string
	for i := range a.len() {
		key, ok, err := a.key(i)
		require.NoError(t, err)
		if ok {
			keys = append(keys, key)
		}
	}
	assert.Equal(t, []string{"3"}, keys)
	nan, _, err := a.scalar(0)
	require.NoError(t, err)
	assert.Equal(t, core.FloatScalar(math.NaN()), nan)
	inf, _, err := a.scalar(1)
	require.NoError(t, err)
	order, ok := core.CompareScalars(nan, inf)
	assert.True(t, ok)
	assert.Equal(t, 1, order, "NaN after +Inf")
	assert.True(t, math.IsNaN(nan.Value(elem).(float64)))
}

// The element type's domain values a Document is laid out from are checked
// against the element type.
func TestArrayDocument_RefusesAnotherType(t *testing.T) {
	for _, tt := range []struct {
		elem core.FieldType
		v    any
	}{
		{core.FieldTypeInt, 1.5},
		{core.FieldTypeFloat, int64(1)},
		{core.FieldTypeDecimal, int64(1)},
		{core.FieldTypeBool, "true"},
	} {
		_, err := arrayDocument(core.TypeInfo{Type: tt.elem}, "", []any{tt.v})
		require.ErrorContains(t, err, "element 0", "%s %T", tt.elem, tt.v)
	}
}

// Filtering and faceting an array column held as a Document, as the memory
// store holds one, allocates nothing for any common comparison of its
// elements: `$contains`, a `$some` / `$none` condition on the element,
// nested in $and, $or and $not or not, and a terms facet.
func TestArrayDocument_ReadsWithoutAllocating(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	labels := &FieldSchema{ExternalName: "labels", Column: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString, Facetable: true}
	scores := &FieldSchema{ExternalName: "scores", Column: "scores", DataType: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Int64, Facetable: true}
	weights := &FieldSchema{ExternalName: "weights", Column: "weights", DataType: core.FieldTypeArray, Elem: core.FieldTypeFloat, NumberKind: reflect.Float64}
	read := func(f *FieldSchema, text string) any {
		doc, err := DecodeArray(f, text)
		require.NoError(t, err)
		document := &doc
		return document
	}
	columns := map[string]any{
		"labels":  read(labels, `["x","y","0198a3c2"]`),
		"scores":  read(scores, `[1,20,7,300000]`),
		"weights": read(weights, `[1.0000000000000000001,2.5]`),
	}
	row := ColumnRow(func(c ColumnRef) (any, bool) {
		v, ok := columns[c.Column]
		return v, ok
	})
	order := []string{"labels", "scores", "weights"}
	positions := func(c ColumnRef) (int, bool) {
		at := slices.Index(order, c.Column)
		ok := at >= 0
		return at, ok
	}
	byPosition := PositionRow(func(i int) any {
		column := columns[order[i]]
		return column
	})
	element := func(array *FieldSchema, op FilterOperator, v any) *FilterNode {
		n := &FilterNode{Field: elementOf(array), Op: op, Value: v}
		return n
	}
	some := func(op FilterOperator, array *FieldSchema, cond *FilterNode) *FilterNode {
		n := &FilterNode{Field: array, Op: op, Children: []*FilterNode{cond}}
		return n
	}
	for _, tc := range []struct {
		name string
		node *FilterNode
		want Truth
	}{
		{"contains", &FilterNode{Field: labels, Op: OpContains, Value: []any{"y", "x"}}, True},
		{"contains a number", &FilterNode{Field: scores, Op: OpContains, Value: []any{int64(300000)}}, True},
		{"contains a float written past its precision", &FilterNode{Field: weights, Op: OpContains, Value: []any{1.0}}, True},
		{"contains one absent", &FilterNode{Field: scores, Op: OpContains, Value: []any{int64(1), int64(2)}}, False},
		{"some equal", some(OpSome, labels, element(labels, OpEq, "y")), True},
		{"some in", some(OpSome, scores, element(scores, OpIn, []any{int64(300000), int64(5)})), True},
		{"none in", some(OpNone, labels, element(labels, OpIn, []any{"a", "b"})), True},
		{"some like", some(OpSome, labels, element(labels, OpLike, "0198%")), True},
		{"some in a range", some(OpSome, scores, &FilterNode{Op: OpAnd, Children: []*FilterNode{
			element(scores, OpGte, int64(5)), element(scores, OpLt, int64(10)),
		}}), True},
		{"some on either side", some(OpSome, weights, &FilterNode{Op: OpOr, Children: []*FilterNode{
			element(weights, OpLt, 0.5), element(weights, OpGt, 2.0),
		}}), True},
		{"none unequal", some(OpNone, scores, &FilterNode{Op: OpNot, Children: []*FilterNode{element(scores, OpEq, int64(1))}}), False},
	} {
		compiled, err := CompileFilter(tc.node)
		require.NoError(t, err, tc.name)
		truth, err := compiled.Evaluate(row)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, truth, tc.name)
		uncompiled, err := Evaluate(tc.node, row)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, uncompiled, tc.name)
		allocs := testing.AllocsPerRun(100, func() { _, _ = compiled.Evaluate(row) })
		assert.Zero(t, allocs, tc.name)

		at, err := CompileFilterAt(tc.node, positions)
		require.NoError(t, err, tc.name)
		truth, err = at.EvaluateAt(byPosition)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, truth, tc.name)
		allocs = testing.AllocsPerRun(100, func() { _, _ = at.EvaluateAt(byPosition) })
		assert.Zero(t, allocs, "%s, by position", tc.name)
	}

	schema := &ResourceSchema{Name: "t", Fields: map[string]*FieldSchema{"labels": labels, "scores": scores}}
	counts, err := NewFacetCounts(schema, []FacetRequest{{Field: "labels"}, {Field: "scores"}})
	require.NoError(t, err)
	for _, c := range counts {
		v := columns[c.Field.Column]
		require.NoError(t, c.Add(v))
		allocs := testing.AllocsPerRun(100, func() { _ = c.Add(v) })
		assert.Zero(t, allocs, "facet %s", c.Field.ExternalName)
	}
	// One Add, then AllocsPerRun's warm-up and its 100 runs.
	assert.Equal(t, map[string]int64{"x": 102, "y": 102, "0198a3c2": 102}, counts[0].counts)
}

// A `$contains` listing NULL holds on no array, as no element equals NULL,
// whether the array is a Document or a []any; one listing a value its
// element type does not hold is refused as it is compiled.
func TestArrayDocument_ContainsOperands(t *testing.T) {
	scores := &FieldSchema{ExternalName: "scores", Column: "scores", DataType: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Int64}
	doc, err := DecodeArray(scores, `[1,2]`)
	require.NoError(t, err)
	for _, held := range []any{&doc, []any{int64(1), int64(2)}} {
		truth, err := Evaluate(&FilterNode{Field: scores, Op: OpContains, Value: []any{int64(1), nil}}, valueRow(held))
		require.NoError(t, err)
		assert.Equal(t, False, truth, "%T", held)
	}
	_, err = CompileFilter(&FilterNode{Field: scores, Op: OpContains, Value: []any{"one"}})
	require.ErrorContains(t, err, "field scores")
}

// DecodeArray refuses a field that is no column array of an ordered
// element type, and text that holds no JSON array of its elements.
func TestDecodeArray_Refusals(t *testing.T) {
	labels := &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString}
	for _, tt := range []struct {
		name  string
		field *FieldSchema
		text  string
	}{
		{"a scalar field", &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeString}, `["a"]`},
		{"an array path", &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString, Path: &JSONPath{Column: "doc", Segments: []string{"tags"}}}, `["a"]`},
		{"an element type of no order", &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeJSON}, `[{}]`},
		{"JSON null", labels, `null`},
		{"an object", labels, `{"a":1}`},
		{"no JSON", labels, `["a"`},
		{"an element of another type", labels, `["a",1]`},
	} {
		_, err := DecodeArray(tt.field, tt.text)
		require.ErrorContains(t, err, "field labels", tt.name)
	}
}
