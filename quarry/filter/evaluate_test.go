//go:build unit

package filter

import (
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

var countField = &FieldSchema{ExternalName: "count", Column: "count", DataType: core.FieldTypeInt}

// valueRow holds count's value; nil is NULL.
func valueRow(v any) Row {
	row := RowFunc(func(*FieldSchema) (any, bool, error) {
		ok := v != nil
		return v, ok, nil
	})
	return row
}

func TestEvaluateThreeValuedLogic(t *testing.T) {
	// $nin: [] and $in: [] are decided without the value; a raw-SQL
	// predicate is unknown.
	tr := &FilterNode{Field: countField, Op: OpNin, Value: []any{}}
	fa := &FilterNode{Field: countField, Op: OpIn, Value: []any{}}
	un := &FilterNode{Op: OpRawSQL, RawSQL: "x > 1"}
	and := func(c ...*FilterNode) *FilterNode {
		filterNode := &FilterNode{Op: OpAnd, Children: c}
		return filterNode
	}
	or := func(c ...*FilterNode) *FilterNode {
		filterNode := &FilterNode{Op: OpOr, Children: c}
		return filterNode
	}
	not := func(c *FilterNode) *FilterNode {
		filterNode := &FilterNode{Op: OpNot, Children: []*FilterNode{c}}
		return filterNode
	}

	tests := []struct {
		name string
		node *FilterNode
		want Truth
	}{
		{"nil root selects", nil, True},
		{"and true true", and(tr, tr), True},
		{"and true unknown", and(tr, un), Unknown},
		{"and false unknown", and(un, fa), False},
		{"or false unknown", or(fa, un), Unknown},
		{"or true unknown", or(un, tr), True},
		{"or false false", or(fa, fa), False},
		{"not true", not(tr), False},
		{"not false", not(fa), True},
		{"not unknown", not(un), Unknown},
		{"membership unresolved", &FilterNode{Field: countField, Op: OpMember}, Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Evaluate(tt.node, valueRow(int64(1)))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestEvaluateNullAndSets(t *testing.T) {
	tests := []struct {
		name  string
		op    FilterOperator
		lit   any
		value any
		want  Truth
	}{
		{"eq NULL", OpEq, int64(1), nil, Unknown},
		{"ne NULL", OpNe, int64(1), nil, Unknown},
		{"nin NULL", OpNin, []any{int64(1)}, nil, Unknown},
		{"in empty NULL", OpIn, []any{}, nil, False},
		{"nin empty NULL", OpNin, []any{}, nil, True},
		{"null on NULL", OpNull, nil, nil, True},
		{"not_null on NULL", OpNotNull, nil, nil, False},
		{"zero is a value", OpNull, nil, int64(0), False},
		{"in with a NULL member, absent", OpIn, []any{int64(1), nil}, int64(2), Unknown},
		{"in with a NULL member, present", OpIn, []any{int64(1), nil}, int64(1), True},
		{"nin with a NULL member, absent", OpNin, []any{int64(1), nil}, int64(2), Unknown},
		{"nin with a NULL member, present", OpNin, []any{int64(1), nil}, int64(1), False},
		{"exact above 2^53", OpEq, int64(9007199254740993), int64(9007199254740992), False},
		{"int against a float member", OpGt, int64(3), 3.5, True},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Evaluate(&FilterNode{Field: countField, Op: tt.op, Value: tt.lit}, valueRow(tt.value))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestEvaluateRefusals(t *testing.T) {
	relation := &FieldSchema{ExternalName: "tags", DataType: core.FieldTypeString, Relation: &core.RelationSchema{}}
	doc := &FieldSchema{ExternalName: "doc", Column: "doc", DataType: core.FieldTypeJSON}
	name := &FieldSchema{ExternalName: "name", Column: "name", DataType: core.FieldTypeString}
	labels := &FieldSchema{ExternalName: "labels", Column: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString}
	items := &FieldSchema{ExternalName: "items", Column: "items", DataType: core.FieldTypeJSON, Elements: &ResourceSchema{}}
	point := &FieldSchema{ExternalName: "loc", Column: "loc", DataType: core.FieldTypeGeo}
	geography := &FieldSchema{ExternalName: "loc", Column: "loc", DataType: core.FieldTypeGeo, GeoConfig: &GeoFieldConfig{StorageType: GeoStorageGeography}}
	tests := []struct {
		name string
		node *FilterNode
		row  Row
		code core.Code // the ParseError code, when coded
	}{
		{"an undefined operator fails on a NULL row too", &FilterNode{Field: countField, Op: OpLike, Value: "a%"}, valueRow(nil), ""},
		{"unresolved $exists", &FilterNode{Field: countField, Op: OpExists, Value: true}, valueRow(nil), ""},
		{"geo on native storage", &FilterNode{Field: geography, Op: OpNear, Value: &GeoDistance{Distance: "1km"}}, valueRow(nil), ECodeGeoNotSupported},
		{"geo without its operand", &FilterNode{Field: point, Op: OpNear}, valueRow(nil), ECodeInvalidGeoCoords},
		{"geo with another operator's operand", &FilterNode{Field: point, Op: OpNear, Value: &GeoPolygon{Points: []GeoPoint{{0, 0}, {1, 1}, {0, 1}}}}, valueRow(`{"lat":0,"lon":0}`), ""},
		{"geo with another operator's operand on a NULL point", &FilterNode{Field: point, Op: OpNear, Value: &GeoPolygon{Points: []GeoPoint{{0, 0}, {1, 1}, {0, 1}}}}, valueRow(nil), ""},
		{"geo on a field that is not geo", &FilterNode{Field: name, Op: OpNear, Value: &GeoDistance{Distance: "1km"}}, valueRow(`{"lat":0,"lon":0}`), ""},
		{"geo within on a document", &FilterNode{Field: doc, Op: OpWithin, Value: &GeoBoundingBox{TopLeft: GeoPoint{Lat: 1, Lon: 0}, BottomRight: GeoPoint{Lat: 0, Lon: 1}}}, valueRow(map[string]any{"lat": 0.5, "lon": 0.5}), ""},
		{"geo on a point that is not JSON", &FilterNode{Field: point, Op: OpNear, Value: &GeoDistance{Distance: "1km"}}, valueRow("{"), ""},
		{"unresolved relation", &FilterNode{Field: relation, Op: OpEq, Value: "x"}, valueRow(nil), ""},
		{"elements of a document without element paths", &FilterNode{Field: doc, Op: OpSome}, valueRow(nil), ""},
		{"a scalar array held outside []any", &FilterNode{Field: labels, Op: OpNone}, valueRow([]string{"a"}), ""},
		{"a scalar array held as its text", &FilterNode{Field: labels, Op: OpNone}, valueRow(`["a"]`), ""},
		{"a scalar array held as a document's", &FilterNode{Field: labels, Op: OpNone}, valueRow(mustDocument(t, `["a"]`)), ""},
		{"a document held outside decoded JSON", &FilterNode{Field: items, Op: OpNone}, valueRow(json.RawMessage(`[{}]`)), ""},
		{"a row value outside the field's domain", &FilterNode{Field: name, Op: OpEq, Value: "a"}, valueRow(int64(1)), ""},
		{"and without children", &FilterNode{Op: OpAnd}, valueRow(nil), ""},
		{"not with two children", &FilterNode{Op: OpNot, Children: []*FilterNode{{Op: OpRawSQL}, {Op: OpRawSQL}}}, valueRow(nil), ""},
		{"a column the row lacks", &FilterNode{Field: name, Op: OpEq, Value: "a"}, ColumnRow(func(ColumnRef) (any, bool) { return nil, false }), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Evaluate(tt.node, tt.row)
			require.Error(t, err)
			if tt.code != "" {
				pe, ok := errors.AsType[*core.ParseError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tt.code.String(), pe.Code)
			}
		})
	}
}

// numericText is a driver.Valuer holding a number as its text.
type numericText string

func (n numericText) Value() (any, error) {
	s := string(n)
	return s, nil
}

// stamp is an application's named string holding a timestamp's text.
type stamp string

func TestColumnValue(t *testing.T) {
	field := func(dt core.FieldType) *FieldSchema {
		field := &FieldSchema{ExternalName: "f", DataType: dt}
		return field
	}
	arrayOf := func(elem core.FieldType) *FieldSchema {
		arrayOf := &FieldSchema{ExternalName: "f", DataType: core.FieldTypeArray, Elem: elem}
		return arrayOf
	}
	at := time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("+02", 2*3600))
	ref := "0198A3C2-7A1E-7C00-8000-000000000001"
	tests := []struct {
		name    string
		field   *FieldSchema
		value   any
		want    any
		present bool
	}{
		{"nil pointer is NULL", field(core.FieldTypeString), (*string)(nil), nil, false},
		{"invalid Valuer is NULL", field(core.FieldTypeString), sql.NullString{}, nil, false},
		{"valid Valuer", field(core.FieldTypeString), sql.NullString{String: "x", Valid: true}, "x", true},
		{"Valuer holding a number as text", field(core.FieldTypeInt), numericText("42"), int64(42), true},
		{"unsigned above int64", &FieldSchema{ExternalName: "f", DataType: core.FieldTypeInt, NumberKind: reflect.Uint64}, uint64(1 << 63), uint64(1 << 63), true},
		{"decimal drops its scale", field(core.FieldTypeDecimal), decimal.RequireFromString("10.00"), "10", true},
		{"time in UTC canonical text", field(core.FieldTypeTimestamp), at, "2026-01-02T03:04:05.000000000Z", true},
		{"a named string's timestamp", field(core.FieldTypeTimestamp), stamp("2026-01-02T05:04:05+02:00"), "2026-01-02T03:04:05.000000000Z", true},
		{"UUID lower-cased", field(core.FieldTypeUUID), ref, "0198a3c2-7a1e-7c00-8000-000000000001", true},
		{"document JSON text", field(core.FieldTypeJSON), json.RawMessage(`{"n":1}`), map[string]any{"n": json.Number("1")}, true},
		{"JSON null document is a value", field(core.FieldTypeJSON), json.RawMessage(`null`), nil, true},
		{"nil document is NULL", field(core.FieldTypeJSON), json.RawMessage(nil), nil, false},
		{"array elements normalize", arrayOf(core.FieldTypeInt), []int32{1, 2}, []any{int64(1), int64(2)}, true},
		{"empty array is a value", arrayOf(core.FieldTypeString), []string{}, []any{}, true},
		{"nil array is NULL", arrayOf(core.FieldTypeString), []string(nil), nil, false},
		{"array held as JSON text", arrayOf(core.FieldTypeString), `["a","b"]`, []any{"a", "b"}, true},
		{"a NULL element after held ones", arrayOf(core.FieldTypeString), []any{"a", nil, "b"}, []any{"a", "b"}, true},
		{"an element to normalize after held ones", arrayOf(core.FieldTypeInt), []any{int64(1), json.Number("2"), int64(3)}, []any{int64(1), int64(2), int64(3)}, true},
		{"JSON text's NULL element after held ones", arrayOf(core.FieldTypeString), `["a",null,"b"]`, []any{"a", "b"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, present, err := ColumnValue(tt.field, tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.present, present)
			assert.Equal(t, tt.want, got)
		})
	}

	x := "x"
	got, present, err := ColumnValue(arrayOf(core.FieldTypeString), []*string{nil, &x})
	require.NoError(t, err)
	assert.True(t, present)
	assert.Equal(t, []any{"x"}, got, "a NULL element is no element, as SQL reads one")

	held := []any{"a", "b"}
	got, present, err = ColumnValue(arrayOf(core.FieldTypeString), held)
	require.NoError(t, err)
	assert.True(t, present)
	list, ok := got.([]any)
	require.True(t, ok)
	assert.Same(t, &held[0], &list[0], "a list whose elements are already their values is read in place")
}

// A hand-built schema's scalar array element, built without newElement,
// takes element conditions in memory and in SQL.
func TestEvaluateHandBuiltElement(t *testing.T) {
	labels := &FieldSchema{
		ExternalName: "labels", Table: "t", Column: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString,
		AllowedOperators: []FilterOperator{OpSome, OpNone},
		Element:          &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeString, AllowedOperators: []FilterOperator{OpEq}},
	}
	schema := &ResourceSchema{Name: "t", Fields: map[string]*FieldSchema{"labels": labels}}
	parsed, err := NewFilterParser(schema, core.DefaultConfig()).Parse(`{"labels":{"$some":{"$eq":"a"}}}`)
	require.NoError(t, err)

	for _, tt := range []struct {
		labels []any
		want   Truth
	}{{[]any{"b", "a"}, True}, {[]any{"b"}, False}} {
		got, err := Evaluate(parsed.Root, valueRow(tt.labels))
		require.NoError(t, err)
		assert.Equal(t, tt.want, got, "%v", tt.labels)
	}
	res, err := NewSQLBuilder(schema, SQLiteDialect{}).Build(parsed)
	require.NoError(t, err)
	assert.Contains(t, res.Where, "json_each(")
	assert.NotContains(t, res.Where, elementColumn, "the element is bound to its alias")
}

func TestEvaluateElementsOfDecodedDocuments(t *testing.T) {
	type item struct {
		Qty int64 `json:"qty" quarry:"filter"`
	}
	type order struct {
		Items []item `json:"items" db:"items" quarry:"filter"`
	}
	schema, err := GenerateFilterSchema[order](core.NewSchemaGenerator())
	require.NoError(t, err)
	parser := NewFilterParser(schema, core.DefaultConfig())
	some, err := parser.Parse(`{"items":{"$some":{"qty":{"$gt":2}}}}`)
	require.NoError(t, err)
	none, err := parser.Parse(`{"items":{"$none":{"qty":{"$gt":2}}}}`)
	require.NoError(t, err)

	tests := []struct {
		name       string
		doc        any // nil is NULL
		some, none Truth
	}{
		// encoding/json decodes numbers to float64 without UseNumber.
		{"Go numbers", []any{map[string]any{"qty": float64(1)}, map[string]any{"qty": float64(3)}}, True, False},
		{"json.Number", []any{map[string]any{"qty": json.Number("1")}}, False, True},
		{"scalar elements have no members", []any{float64(3)}, False, True},
		{"an object is not an array", map[string]any{"qty": float64(3)}, False, True},
		{"a string is not an array", "[]", False, True},
		{"NULL has no elements", nil, False, True},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := RowFunc(func(*FieldSchema) (any, bool, error) {
				ok := tt.doc != nil
				return tt.doc, ok, nil
			})
			got, err := Evaluate(some.Root, row)
			require.NoError(t, err)
			assert.Equal(t, tt.some, got, "$some")
			got, err = Evaluate(none.Root, row)
			require.NoError(t, err)
			assert.Equal(t, tt.none, got, "$none")
		})
	}
}
