//go:build unit

package filter

import (
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// evaluateEach is node's truth on row, a row stored by column, read each
// way a plan reads a row: by column (ColumnRow), by position (PositionRow)
// and as a Row of the domain values ColumnRow.Value reads. The three must
// agree, failing alike.
func evaluateEach(t *testing.T, node *FilterNode, row map[string]any) (Truth, error) {
	t.Helper()
	names := slices.Sorted(maps.Keys(row))
	cols := ColumnRow(func(c ColumnRef) (any, bool) {
		v, ok := row[c.Column]
		return v, ok
	})
	positions := func(c ColumnRef) (int, bool) {
		at := slices.Index(names, c.Column)
		ok := at >= 0
		return at, ok
	}
	byPosition := PositionRow(func(i int) any {
		v := row[names[i]]
		return v
	})

	want, wantErr := Evaluate(node, cols)
	at, err := CompileFilterAt(node, positions)
	require.NoError(t, err)
	got, gotErr := at.EvaluateAt(byPosition)
	assert.Equal(t, wantErr != nil, gotErr != nil, "by position: %v, by column: %v", gotErr, wantErr)
	assert.Equal(t, want, got, "by position, %v", row)
	got, gotErr = Evaluate(node, RowFunc(cols.Value))
	assert.Equal(t, wantErr != nil, gotErr != nil, "in the domain: %v, by column: %v", gotErr, wantErr)
	assert.Equal(t, want, got, "in the domain, %v", row)
	return want, wantErr
}

// A compiled comparison, set or text match gives SQL's truth on every row,
// however it is read: sets of each kind of key type, NULL members and
// values, a float32 column's members at its precision, decimals by value,
// a path's members as JSON numbers, UUIDs and timestamps however spelled,
// and NaN, which equals NaN as it does in PostgreSQL.
func TestCompiledFilter_Truths(t *testing.T) {
	field := func(dt core.FieldType, kind reflect.Kind) *FieldSchema {
		f := &FieldSchema{ExternalName: "v", Column: "v", DataType: dt, NumberKind: kind}
		return f
	}
	node := func(f *FieldSchema, op FilterOperator, value any) *FilterNode {
		n := &FilterNode{Field: f, Op: op, Value: value}
		return n
	}
	ints := field(core.FieldTypeInt, reflect.Int64)
	floats := field(core.FieldTypeFloat, reflect.Float64)
	floats32 := field(core.FieldTypeFloat, reflect.Float32)
	decimals := field(core.FieldTypeDecimal, reflect.Invalid)
	uuids := field(core.FieldTypeUUID, reflect.Invalid)
	stamps := field(core.FieldTypeTimestamp, reflect.Invalid)
	strs := field(core.FieldTypeString, reflect.Invalid)
	bools := field(core.FieldTypeBool, reflect.Invalid)
	path := &FieldSchema{ExternalName: "n", DataType: core.FieldTypeInt, NumberKind: reflect.Int64, Path: &JSONPath{Column: "v", Segments: []string{"n"}}}
	id := "0f8fad5b-d9cb-469f-a165-70867728950e"
	at := time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("", 2*3600))

	type row struct {
		value any
		want  Truth
	}
	tests := []struct {
		name string
		node *FilterNode
		rows []row
	}{
		{"ints", node(ints, OpIn, []any{int64(1), int64(2), int64(300)}), []row{{int64(1), True}, {int64(300), True}, {int64(5), False}, {nil, Unknown}}},
		{"ints with a NULL member", node(ints, OpIn, []any{int64(1), nil}), []row{{int64(1), True}, {int64(2), Unknown}, {nil, Unknown}}},
		{"ints not in, a NULL member", node(ints, OpNin, []any{int64(1), nil}), []row{{int64(1), False}, {int64(2), Unknown}, {nil, Unknown}}},
		{"ints not in", node(ints, OpNin, []any{int64(1), int64(2)}), []row{{int64(1), False}, {int64(3), True}, {nil, Unknown}}},
		{"in no members", node(ints, OpIn, []any{}), []row{{int64(1), False}, {nil, False}}},
		{"not in no members", node(ints, OpNin, []any{}), []row{{int64(1), True}, {nil, True}}},
		{"NULL members alone", node(ints, OpIn, []any{nil}), []row{{int64(1), Unknown}, {nil, Unknown}}},
		{"floats and their integers", node(floats, OpIn, []any{int64(2), 2.5}), []row{{2.0, True}, {2.5, True}, {3.0, False}}},
		{"float32 members at its precision", node(floats32, OpIn, []any{0.1}), []row{{float64(float32(0.1)), True}, {0.2, False}}},
		{"NaN equals NaN", node(floats, OpIn, []any{math.NaN(), 1.0}), []row{{1.0, True}, {2.0, False}, {math.NaN(), True}}},
		{"NaN and infinity are values", node(floats, OpIn, []any{1.0}), []row{{math.NaN(), False}, {math.Inf(1), False}, {1.0, True}}},
		{"decimals by value", node(decimals, OpIn, []any{"1.50", "2"}), []row{{"1.5", True}, {"2.00", True}, {"3", False}}},
		{"a path's JSON numbers", node(path, OpIn, []any{int64(1), int64(2)}), []row{
			{`{"n":1}`, True}, {`{"n":1.0}`, True}, {`{"n":2e0}`, True}, {`{"n":3}`, False}, {`{"n":"1"}`, Unknown}, {`{}`, Unknown}, {nil, Unknown},
		}},
		{"a path's comparison", node(path, OpGt, int64(1)), []row{{`{"n":1.5}`, True}, {`{"n":1}`, False}, {`{"m":2}`, Unknown}}},
		{"UUIDs however spelled", node(uuids, OpIn, []any{"0F8FAD5B-D9CB-469F-A165-70867728950E"}), []row{{id, True}, {"6ba7b810-9dad-11d1-80b4-00c04fd430c8", False}}},
		{"timestamps by instant", node(stamps, OpIn, []any{at}), []row{{"2026-01-02T03:04:05.000000000Z", True}, {"2026-01-02T03:04:05.000000001Z", False}}},
		{"strings", node(strs, OpIn, []any{"a", "b"}), []row{{"a", True}, {"c", False}, {nil, Unknown}}},
		{"booleans", node(bools, OpIn, []any{true}), []row{{true, True}, {false, False}, {nil, Unknown}}},
		{"greater than", node(ints, OpGt, int64(2)), []row{{int64(3), True}, {int64(2), False}, {nil, Unknown}}},
		{"not equal", node(ints, OpNe, int64(1)), []row{{int64(1), False}, {int64(2), True}, {nil, Unknown}}},
		{"a NULL operand", node(ints, OpEq, nil), []row{{int64(1), Unknown}, {nil, Unknown}}},
		{"NULL", node(ints, OpNull, nil), []row{{int64(0), False}, {nil, True}}},
		{"not NULL", node(ints, OpNotNull, nil), []row{{int64(0), True}, {nil, False}}},
		{"like", node(strs, OpLike, "a%"), []row{{"abc", True}, {"bac", False}, {nil, Unknown}}},
		{"ilike", node(strs, OpILike, "A%"), []row{{"abc", True}, {"bac", False}}},
		{"contains", node(strs, OpContains, "b"), []row{{"abc", True}, {"ac", False}, {nil, Unknown}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, r := range tt.rows {
				got, err := evaluateEach(t, tt.node, map[string]any{"v": r.value})
				require.NoError(t, err, "%#v", r.value)
				assert.Equal(t, r.want, got, "%#v", r.value)
			}
		})
	}
}

// A key set is found by its columns' values; a row holding NULL, and a set
// holding a NULL key value, are decided as the set's expansion decides
// them, which may leave a row Unknown.
func TestCompiledFilter_KeySets(t *testing.T) {
	a := &FieldSchema{ExternalName: "a", Table: "t", Column: "a", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
	b := &FieldSchema{ExternalName: "b", Table: "t", Column: "b", DataType: core.FieldTypeString}
	keySet := func(keys ...core.Key) *FilterNode {
		n := &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: "t", Fields: []*FieldSchema{a, b}, Keys: keys}}
		return n
	}
	rows := [][2]any{{int64(1), "x"}, {int64(1), "y"}, {int64(2), "y"}, {nil, "x"}, {nil, "z"}, {int64(3), nil}, {int64(1), nil}}
	for _, tt := range []struct {
		name string
		node *FilterNode
		want []Truth
	}{
		{"keys", keySet(core.Key{int64(1), "x"}, core.Key{int64(2), "y"}), []Truth{True, False, True, Unknown, False, False, Unknown}},
		{"a NULL key value", keySet(core.Key{int64(1), nil}, core.Key{int64(2), "y"}), []Truth{Unknown, Unknown, True, Unknown, Unknown, False, Unknown}},
		{"negated", &FilterNode{Op: OpNot, Children: []*FilterNode{keySet(core.Key{int64(1), "x"})}}, []Truth{False, True, True, Unknown, True, True, Unknown}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for i, r := range rows {
				got, err := evaluateEach(t, tt.node, map[string]any{"a": r[0], "b": r[1]})
				require.NoError(t, err, "%v", r)
				assert.Equal(t, tt.want[i], got, "%v", r)
			}
		})
	}
	_, err := CompileFilter(keySet(core.Key{int64(1)}))
	require.ErrorIs(t, err, ErrPolicyInvalid, "a key of another width")
}

// A compiled filter refuses what the SQL builders refuse, with their
// error, whatever rows it would read: under a sibling that decides every
// row, and over no rows at all.
func TestCompileFilter_RefusesAsTheSQLBuilders(t *testing.T) {
	doc := &FieldSchema{ExternalName: "doc", Table: "t", Column: "doc", DataType: core.FieldTypeJSON}
	name := &FieldSchema{ExternalName: "name", Table: "t", Column: "name", DataType: core.FieldTypeString}
	count := &FieldSchema{ExternalName: "count", Table: "t", Column: "count", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
	schema := &ResourceSchema{Name: "t", Fields: map[string]*FieldSchema{"doc": doc, "name": name, "count": count}}
	decides := &FilterNode{Field: count, Op: OpNotNull}
	tests := []struct {
		name string
		node *FilterNode
	}{
		{"a nil node", &FilterNode{Op: OpAnd, Children: []*FilterNode{decides, nil}}},
		{"an $or of no children", &FilterNode{Op: OpOr}},
		{"a $not of no children", &FilterNode{Op: OpNot}},
		{"a $not of two children", &FilterNode{Op: OpNot, Children: []*FilterNode{decides, decides}}},
		{"a condition of no field", &FilterNode{Op: OpEq, Value: int64(1)}},
		{"$some on a field of no elements", &FilterNode{Field: count, Op: OpSome}},
		{"an operator the type does not define", &FilterNode{Field: doc, Op: OpGt, Value: int64(1)}},
		{"$in of no list", &FilterNode{Field: count, Op: OpIn, Value: int64(1)}},
		{"$like of no string", &FilterNode{Field: name, Op: OpLike, Value: int64(1)}},
		{"$like of a pattern ending in its escape", &FilterNode{Field: name, Op: OpLike, Value: `a\`}},
		{"$has_key of no string", &FilterNode{Field: doc, Op: OpHasKey, Value: int64(1)}},
		{"a key set of no keys", &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: "t", Fields: []*FieldSchema{count, name}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewSQLBuilder(schema, PostgresDialect{}).Build(&FilterAST{Root: tt.node})
			require.Error(t, err)
			cause := errors.Unwrap(err)
			require.Error(t, cause, "Build wraps its cause: %v", err)
			_, err = NewSQLBuilder(schema, SQLiteDialect{}).Build(&FilterAST{Root: tt.node})
			require.EqualError(t, err, "filter: building SQL: "+cause.Error(), "SQLite")

			_, err = CompileFilter(tt.node)
			require.EqualError(t, err, cause.Error())
			for _, root := range []*FilterNode{
				{Op: OpOr, Children: []*FilterNode{decides, tt.node}},
				{Op: OpAnd, Children: []*FilterNode{{Field: count, Op: OpNull}, tt.node}},
			} {
				_, err = Evaluate(root, valueRow(nil))
				require.EqualError(t, err, cause.Error(), "under a sibling that decides the row")
			}
		})
	}
}

// A compiled filter reads a row's values without allocating: a set and a
// key set found without comparing the value with every member, a column
// read by position, an element of a path's array.
func TestCompiledFilter_ReadsARowWithoutAllocating(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	ints := &FieldSchema{ExternalName: "n", Column: "n", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
	uuids := &FieldSchema{ExternalName: "u", Column: "u", DataType: core.FieldTypeUUID}
	members := make([]any, 1000)
	for i := range members {
		members[i] = int64(i * 7)
	}
	a := &FieldSchema{ExternalName: "a", Table: "t", Column: "a", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
	b := &FieldSchema{ExternalName: "b", Table: "t", Column: "b", DataType: core.FieldTypeString}
	keys := &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: "t", Fields: []*FieldSchema{a, b}, Keys: []core.Key{{int64(1), "x"}, {int64(2), "y"}}}}
	labels := &FieldSchema{ExternalName: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString, Path: &JSONPath{Column: "attrs", Segments: []string{"labels"}}}
	attrs, err := DecodeDocumentString(`{"labels":["a","b","c"]}`)
	require.NoError(t, err)
	labelIn := &FilterNode{Field: labels, Op: OpSome, Children: []*FilterNode{{Field: elementOf(labels), Op: OpIn, Value: []any{"c", "d"}}}}
	row := map[string]any{"n": int64(6993), "u": "0f8fad5b-d9cb-469f-a165-70867728950e", "a": int64(2), "b": "y", "attrs": &attrs}
	names := slices.Sorted(maps.Keys(row))
	cols := ColumnRow(func(c ColumnRef) (any, bool) {
		v, ok := row[c.Column]
		return v, ok
	})
	positions := func(c ColumnRef) (int, bool) {
		at := slices.Index(names, c.Column)
		ok := at >= 0
		return at, ok
	}
	byPosition := PositionRow(func(i int) any {
		v := row[names[i]]
		return v
	})
	for _, tc := range []struct {
		name string
		node *FilterNode
	}{
		{"ints", &FilterNode{Field: ints, Op: OpIn, Value: members}},
		{"UUIDs", &FilterNode{Field: uuids, Op: OpIn, Value: []any{"0f8fad5b-d9cb-469f-a165-70867728950e"}}},
		{"key sets", keys},
		{"a path array's elements", labelIn},
		{"a conjunction", &FilterNode{Op: OpAnd, Children: []*FilterNode{{Field: ints, Op: OpEq, Value: int64(6993)}, labelIn}}},
	} {
		compiled, err := CompileFilter(tc.node)
		require.NoError(t, err, tc.name)
		truth, err := compiled.Evaluate(cols)
		require.NoError(t, err, tc.name)
		require.Equal(t, True, truth, tc.name)
		allocs := testing.AllocsPerRun(100, func() { _, _ = compiled.Evaluate(cols) })
		assert.Zero(t, allocs, tc.name)

		at, err := CompileFilterAt(tc.node, positions)
		require.NoError(t, err, tc.name)
		truth, err = at.EvaluateAt(byPosition)
		require.NoError(t, err, tc.name)
		require.Equal(t, True, truth, tc.name)
		allocs = testing.AllocsPerRun(100, func() { _, _ = at.EvaluateAt(byPosition) })
		assert.Zero(t, allocs, "%s, by position", tc.name)
	}
}

// A filter compiled by position finds every column it reads as it is
// compiled; one compiled without positions reads no row by position.
func TestCompileFilterAt_Positions(t *testing.T) {
	name := &FieldSchema{ExternalName: "name", Column: "name", DataType: core.FieldTypeString}
	n := &FilterNode{Field: name, Op: OpEq, Value: "a"}
	none := func(ColumnRef) (int, bool) { return 0, false }
	_, err := CompileFilterAt(n, none)
	require.EqualError(t, err, columnError(name, name.ColumnRef()).Error())
	_, err = CompileFilterAt(n, nil)
	require.Error(t, err)

	compiled, err := CompileFilter(n)
	require.NoError(t, err)
	_, err = compiled.EvaluateAt(func(int) any { return "a" })
	require.Error(t, err)

	var all CompiledFilter
	truth, err := all.EvaluateAt(nil)
	require.NoError(t, err)
	assert.Equal(t, True, truth, "the zero CompiledFilter selects every row")
}
