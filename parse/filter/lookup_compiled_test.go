//go:build unit

package filter

import (
	"database/sql"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
)

// A compiled lookup condition answers MatchLookupRow's answer, or fails
// where it fails, on every row: typed sets by their columns' canonical
// values — a UUID however it is held, integers of any width, decimals by
// value — NULL values and columns, a value the database cannot read, a
// missing column, keys of several columns, and untyped sets, which it
// matches as MatchLookupRow does.
func TestCompiledLookupCond_AgreesWithMatchLookupRow(t *testing.T) {
	id := uuid.MustParse("0f8fad5b-d9cb-469f-a165-70867728950e")
	other := uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8")
	uuids := []core.TypeInfo{{Type: core.FieldTypeUUID}}
	ints := []core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int64}}
	decimals := []core.TypeInfo{{Type: core.FieldTypeDecimal}}
	pairTypes := []core.TypeInfo{ints[0], {Type: core.FieldTypeString}}
	tests := []struct {
		name    string
		cond    *LookupCond
		indexed bool
		rows    []map[string]any
	}{
		{
			"UUIDs however held", WhereIn("v", id, nil, "not a uuid").typed(uuids), true,
			[]map[string]any{{"v": id.String()}, {"v": "0F8FAD5B-D9CB-469F-A165-70867728950E"}, {"v": other}, {"v": nil}, {"v": "x"}},
		},
		{
			"integers of any width", WhereIn("v", int32(7), uint64(9)).typed(ints), true,
			[]map[string]any{{"v": int64(7)}, {"v": int8(9)}, {"v": int64(8)}, {"v": sql.NullInt64{}}, {"v": 7.0}},
		},
		{
			"decimals by value", WhereIn("v", "1.50").typed(decimals), true,
			[]map[string]any{{"v": "1.5"}, {"v": 1.5}, {"v": "2"}},
		},
		{
			"a missing column", WhereIn("v", int64(1)).typed(ints), true,
			[]map[string]any{{"w": int64(1)}},
		},
		{
			"untyped", WhereIn("v", int64(1), "a"), false,
			[]map[string]any{{"v": int64(1)}, {"v": 1.0}, {"v": "a"}, {"v": "b"}},
		},
		{
			"keys", WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}, core.Key{int32(2), "y"}, core.Key{nil, "z"}).typed(pairTypes), true,
			[]map[string]any{{"a": int64(1), "b": "x"}, {"a": int16(2), "b": "y"}, {"a": int64(1), "b": "y"}, {"a": nil, "b": "z"}, {"a": int64(1)}},
		},
		{
			"a key of another width", WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}, core.Key{int64(2)}).typed(pairTypes), false,
			[]map[string]any{{"a": int64(1), "b": "x"}, {"a": int64(2), "b": "y"}, {"a": nil, "b": "y"}},
		},
		{
			"untyped keys", WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}), false,
			[]map[string]any{{"a": int64(1), "b": "x"}, {"a": 1.0, "b": "x"}, {"a": int64(2), "b": "x"}},
		},
		{
			"within a disjunction", WhereAny(WhereEq("w", int64(1)), WhereIn("v", int64(2)).typed(ints)), true,
			[]map[string]any{{"v": int64(2), "w": int64(0)}, {"v": int64(3), "w": int64(1)}, {"v": int64(3), "w": int64(0)}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compiled := CompileLookupCond(tt.cond)
			set := tt.cond
			if len(set.Or) > 0 {
				set = set.Or[1]
			}
			indexed := compiled.valueSet(set) != nil || compiled.keySet(set) != nil
			assert.Equal(t, tt.indexed, indexed, "indexed")
			for _, row := range tt.rows {
				column := func(name string) (any, bool) {
					v, ok := row[name]
					return v, ok
				}
				want, wantErr := MatchLookupRow(tt.cond, column)
				got, err := compiled.Match(column)
				if wantErr != nil {
					require.Error(t, err, "%v", row)
					continue
				}
				require.NoError(t, err, "%v", row)
				assert.Equal(t, want, got, "%v", row)
			}
		})
	}
}

// A compiled set matches a row's value without allocating, however many
// values it holds.
func TestCompiledLookupCond_MatchesWithoutAllocating(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	values := make([]any, 1000)
	for i := range values {
		values[i] = int64(i * 3)
	}
	ints := []core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int64}}
	pairTypes := []core.TypeInfo{ints[0], {Type: core.FieldTypeString}}
	row := map[string]any{"v": int64(2997), "a": int64(2), "b": "y"}
	column := func(name string) (any, bool) {
		v, ok := row[name]
		return v, ok
	}
	for name, cond := range map[string]*LookupCond{
		"values": WhereIn("v", values...).typed(ints),
		"keys":   WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}, core.Key{int64(2), "y"}).typed(pairTypes),
	} {
		compiled := CompileLookupCond(cond)
		ok, err := compiled.Match(column)
		require.NoError(t, err)
		require.True(t, ok, name)
		allocs := testing.AllocsPerRun(100, func() { _, _ = compiled.Match(column) })
		assert.Zero(t, allocs, name)
	}
}
