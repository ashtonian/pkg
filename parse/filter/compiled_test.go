//go:build unit

package filter

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
)

// A compiled filter gives Evaluate's truth, or fails where it fails, on
// every row: sets of each kind of key type, NULL members and values, a
// float's integers beyond its precision, a float32 field's members at its
// precision, decimals by value, path members as JSON numbers, UUIDs and
// timestamps however spelled, members and values of no canonical value,
// and key sets with NULL columns or keys.
func TestCompiledFilter_AgreesWithEvaluate(t *testing.T) {
	field := func(dt core.FieldType, kind reflect.Kind) *FieldSchema {
		f := &FieldSchema{ExternalName: "v", Column: "v", DataType: dt, NumberKind: kind}
		return f
	}
	in := func(f *FieldSchema, members ...any) *FilterNode {
		n := &FilterNode{Field: f, Op: OpIn, Value: members}
		return n
	}
	nin := func(f *FieldSchema, members ...any) *FilterNode {
		n := &FilterNode{Field: f, Op: OpNin, Value: members}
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
	path := field(core.FieldTypeInt, reflect.Int64)
	path.Path = &JSONPath{Segments: []string{"n"}}
	beyond := int64(1)<<53 + 1
	id := "0f8fad5b-d9cb-469f-a165-70867728950e"
	at := time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("", 2*3600))

	tests := []struct {
		name    string
		node    *FilterNode
		indexed bool
		values  []any
	}{
		{"ints", in(ints, int64(1), int64(2), int64(300)), true, []any{int64(1), int64(300), int64(5), nil}},
		{"ints with a NULL member", in(ints, int64(1), nil), true, []any{int64(1), int64(2), nil}},
		{"ints not in, a NULL member", nin(ints, int64(1), nil), true, []any{int64(1), int64(2), nil}},
		{"ints not in", nin(ints, int64(1), int64(2)), true, []any{int64(1), int64(3), nil}},
		{"floats beyond their precision", in(floats, beyond), true, []any{float64(beyond - 1), float64(beyond + 1), 2.5}},
		{"members of one canonical value", in(floats, beyond, float64(beyond-1)), true, []any{float64(beyond - 1), float64(beyond + 1)}},
		{"floats and their integers", in(floats, int64(2), 2.5), true, []any{2.0, 2.5, 3.0}},
		{"float32 members at its precision", in(floats32, 0.1), true, []any{float64(float32(0.1)), 0.1, 0.2}},
		{"decimals by value", in(decimals, "1.50", "2"), true, []any{"1.5", "2", "3"}},
		{"a path's JSON numbers", in(path, int64(1), int64(2)), true, []any{json.Number("1"), json.Number("1.0"), json.Number("2e0"), json.Number("3"), int64(2)}},
		{"UUIDs however spelled", in(uuids, "0F8FAD5B-D9CB-469F-A165-70867728950E"), true, []any{id, "0f8fad5bd9cb469fa16570867728950e", "6ba7b810-9dad-11d1-80b4-00c04fd430c8"}},
		{"timestamps by instant", in(stamps, at), true, []any{"2026-01-02T03:04:05.000000000Z", "2026-01-02T03:04:05.000000001Z"}},
		{"strings", in(strs, "a", "b"), true, []any{"a", "c", nil}},
		{"booleans", in(bools, true), true, []any{true, false, nil}},
		{"a member of no canonical value", in(floats, math.NaN(), 1.0), false, []any{1.0, 2.0}},
		{"a value of no canonical value", in(floats, 1.0), true, []any{math.NaN(), math.Inf(1), 1.0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compiled := CompileFilter(tt.node)
			assert.Equal(t, tt.indexed, compiled.memberSet(tt.node) != nil, "indexed")
			for _, v := range tt.values {
				agrees(t, tt.node, compiled, valueRow(v), v)
			}
		})
	}
}

// A key set is found by its columns' canonical values; a row holding NULL
// is evaluated on its expansion, which may leave it unknown, as is a set
// holding a NULL key value.
func TestCompiledFilter_KeySetsAgreeWithEvaluate(t *testing.T) {
	a := &FieldSchema{ExternalName: "a", Table: "t", Column: "a", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}
	b := &FieldSchema{ExternalName: "b", Table: "t", Column: "b", DataType: core.FieldTypeString}
	keySet := func(keys ...core.Key) *FilterNode {
		n := &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: "t", Fields: []*FieldSchema{a, b}, Keys: keys}}
		return n
	}
	pair := func(x, y any) Row {
		return RowFunc(func(f *FieldSchema) (any, bool, error) {
			v := x
			if f == b {
				v = y
			}
			return v, v != nil, nil
		})
	}
	rows := [][2]any{{int64(1), "x"}, {int64(1), "y"}, {int64(2), "y"}, {nil, "x"}, {nil, "z"}, {int64(3), nil}, {int64(1), nil}}
	for _, tt := range []struct {
		name    string
		node    *FilterNode
		indexed bool
	}{
		{"keys", keySet(core.Key{int64(1), "x"}, core.Key{int64(2), "y"}), true},
		{"a NULL key value", keySet(core.Key{int64(1), nil}, core.Key{int64(2), "y"}), false},
		{"negated", &FilterNode{Op: OpNot, Children: []*FilterNode{keySet(core.Key{int64(1), "x"})}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			compiled := CompileFilter(tt.node)
			set := tt.node
			if set.Op == OpNot {
				set = set.Children[0]
			}
			k := compiled.keySet(set)
			require.NotNil(t, k)
			assert.Equal(t, tt.indexed, k.keys != nil, "indexed")
			for _, r := range rows {
				agrees(t, tt.node, compiled, pair(r[0], r[1]), r)
			}
		})
	}
}

// A compiled set reads a row's canonical value without allocating, and
// finds it without comparing it with every member.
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
	key := RowFunc(func(f *FieldSchema) (any, bool, error) {
		if f == a {
			return int64(2), true, nil
		}
		return "y", true, nil
	})
	for _, tc := range []struct {
		name string
		node *FilterNode
		row  Row
	}{
		{"ints", &FilterNode{Field: ints, Op: OpIn, Value: members}, valueRow(int64(6993))},
		{"UUIDs", &FilterNode{Field: uuids, Op: OpIn, Value: []any{"0f8fad5b-d9cb-469f-a165-70867728950e"}}, valueRow("0f8fad5b-d9cb-469f-a165-70867728950e")},
		{"key sets", keys, key},
	} {
		compiled := CompileFilter(tc.node)
		truth, err := compiled.Evaluate(tc.row)
		require.NoError(t, err)
		require.Equal(t, True, truth, tc.name)
		allocs := testing.AllocsPerRun(100, func() { _, _ = compiled.Evaluate(tc.row) })
		assert.Zero(t, allocs, tc.name)
	}
}

// agrees holds compiled to Evaluate's truth and failure on row, which
// value names.
func agrees(t *testing.T, node *FilterNode, compiled *CompiledFilter, row Row, value any) {
	t.Helper()
	want, wantErr := Evaluate(node, row)
	got, err := compiled.Evaluate(row)
	if wantErr != nil {
		require.Error(t, err, "%#v", value)
		return
	}
	require.NoError(t, err, "%#v", value)
	assert.Equal(t, want, got, "%#v", value)
}
