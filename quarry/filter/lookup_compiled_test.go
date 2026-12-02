//go:build unit

package filter

import (
	"database/sql"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// lookupTable is a lookup table's declared columns, by name: its
// ColumnTypes, and where a row of them read by position holds each.
type lookupTable []struct {
	name string
	typ  core.TypeInfo
}

func (t lookupTable) at(c ColumnRef) (int, bool) {
	for i, col := range t {
		if col.name == c.Column && c.Expr == "" && (c.Table == "" || c.Table == "t") {
			return i, true
		}
	}
	return 0, false
}

func (t lookupTable) types(c ColumnRef) (core.TypeInfo, bool) {
	i, ok := t.at(c)
	if !ok {
		return core.TypeInfo{}, false
	}
	typ := t[i].typ
	return typ, true
}

// lookupColumnTypes are the types of the lookup tables' int64 and text
// columns.
func lookupColumnTypes() (ints, texts core.TypeInfo) {
	ints = core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}
	texts = core.TypeInfo{Type: core.FieldTypeString}
	return ints, texts
}

// A compiled lookup answers MatchLookupRow's answer, or fails where it
// fails, on every row whose columns hold values of their declared types:
// typed sets by their columns' canonical values — a UUID however it is
// held, integers of any width, decimals by value — NULL values and
// columns, a column a row lacks, keys of several columns, and untyped
// conditions, which compare as their columns' declared types.
func TestCompileLookup_AgreesWithMatchLookupRow(t *testing.T) {
	id := uuid.MustParse("0f8fad5b-d9cb-469f-a165-70867728950e")
	other := uuid.MustParse("6ba7b810-9dad-11d1-80b4-00c04fd430c8")
	lookupInts, lookupStrings := lookupColumnTypes()
	uuids := core.TypeInfo{Type: core.FieldTypeUUID}
	decimals := core.TypeInfo{Type: core.FieldTypeDecimal}
	tests := []struct {
		name    string
		cond    *LookupCond
		columns lookupTable
		rows    []map[string]any
	}{
		{
			"UUIDs however held", WhereIn("v", id, nil, other.String()).typed([]core.TypeInfo{uuids}),
			lookupTable{{"v", lookupStrings}},
			[]map[string]any{{"v": id.String()}, {"v": "0F8FAD5B-D9CB-469F-A165-70867728950E"}, {"v": other}, {"v": nil}, {"v": "6ba7b810-9dad-11d1-80b4-00c04fd430c9"}},
		},
		{
			"integers of any width", WhereIn("v", int32(7), uint64(9)).typed([]core.TypeInfo{lookupInts}),
			lookupTable{{"v", lookupInts}},
			[]map[string]any{{"v": int64(7)}, {"v": int8(9)}, {"v": int64(8)}, {"v": sql.NullInt64{}}, {"v": 7.0}},
		},
		{
			"decimals by value", WhereIn("v", "1.50").typed([]core.TypeInfo{decimals}),
			lookupTable{{"v", decimals}},
			[]map[string]any{{"v": "1.5"}, {"v": 1.5}, {"v": "2"}},
		},
		{
			"a column a row lacks", WhereEq("v", int64(1)),
			lookupTable{{"v", lookupInts}},
			[]map[string]any{{"w": int64(1)}},
		},
		{
			"untyped, as the declared type", WhereIn("v", int64(1), int32(2)),
			lookupTable{{"v", lookupInts}},
			[]map[string]any{{"v": int64(1)}, {"v": 2.0}, {"v": int64(3)}, {"v": nil}},
		},
		{
			"untyped text", WhereAll(WhereEq("s", "a"), WhereNotNull("v"), WhereNull("w")),
			lookupTable{{"s", lookupStrings}, {"v", lookupInts}, {"w", lookupStrings}},
			[]map[string]any{{"s": "a", "v": int64(1), "w": nil}, {"s": "a", "v": nil, "w": nil}, {"s": "b", "v": int64(1), "w": nil}, {"s": "a", "v": int64(1), "w": "x"}},
		},
		{
			"keys", WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}, core.Key{int32(2), "y"}, core.Key{nil, "z"}).typed([]core.TypeInfo{lookupInts, lookupStrings}),
			lookupTable{{"a", lookupInts}, {"b", lookupStrings}},
			[]map[string]any{{"a": int64(1), "b": "x"}, {"a": int16(2), "b": "y"}, {"a": int64(1), "b": "y"}, {"a": nil, "b": "z"}, {"a": int64(1)}},
		},
		{
			"untyped keys", WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}),
			lookupTable{{"a", lookupInts}, {"b", lookupStrings}},
			[]map[string]any{{"a": int64(1), "b": "x"}, {"a": 1.0, "b": "x"}, {"a": int64(2), "b": "x"}},
		},
		{
			"no keys", WhereKeyIn([]string{"a", "b"}),
			lookupTable{{"a", lookupInts}, {"b", lookupStrings}},
			[]map[string]any{{"a": int64(1), "b": "x"}},
		},
		{
			"within a disjunction", WhereAny(WhereEq("w", int64(1)), WhereIn("v", int64(2)).typed([]core.TypeInfo{lookupInts})),
			lookupTable{{"v", lookupInts}, {"w", lookupInts}},
			[]map[string]any{{"v": int64(2), "w": int64(0)}, {"v": int64(3), "w": int64(1)}, {"v": int64(3), "w": int64(0)}},
		},
		{
			"every row", nil,
			lookupTable{{"v", lookupInts}},
			[]map[string]any{{"v": int64(1)}},
		},
		{
			"columns of no declared type, as the scalar each value is",
			WhereAll(WhereEq("tenant", "A"), WhereIn("n", int64(1), 2.5), WhereNotNull("tenant")),
			lookupTable{{"tenant", core.TypeInfo{}}, {"n", core.TypeInfo{}}},
			[]map[string]any{
				{"tenant": "A", "n": int64(1)}, {"tenant": "A", "n": 1.0}, {"tenant": "A", "n": 2.5}, {"tenant": "B", "n": int64(1)},
				{"tenant": int64(5), "n": int64(1)}, {"tenant": "A", "n": "1"}, {"tenant": nil, "n": int64(1)}, {"tenant": "A", "n": nil},
			},
		},
		{
			"keys of a column of no declared type", WhereKeyIn([]string{"tenant", "a"}, core.Key{"A", int64(1)}, core.Key{"B", int64(2)}),
			lookupTable{{"tenant", core.TypeInfo{}}, {"a", lookupInts}},
			[]map[string]any{{"tenant": "A", "a": int64(1)}, {"tenant": "B", "a": int64(1)}, {"tenant": int64(1), "a": int64(1)}, {"tenant": nil, "a": int64(2)}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compiled, err := CompileLookup(&Lookup{Table: "t", Where: tt.cond}, tt.columns.types)
			require.NoError(t, err)
			for _, row := range tt.rows {
				column := func(name string) (any, bool) {
					v, ok := row[name]
					return v, ok
				}
				want, wantErr := MatchLookupRow(tt.cond, column)
				truth, err := compiled.Evaluate(ColumnRow(func(c ColumnRef) (any, bool) {
					v, ok := column(c.Column)
					return v, ok
				}))
				if wantErr != nil {
					require.Error(t, err, "%v", row)
					continue
				}
				require.NoError(t, err, "%v", row)
				assert.Equal(t, want, truth == True, "%v", row)
			}
		})
	}
}

// A lookup is refused as it compiles, before any row is read: a column the
// table does not hold, a member of an unanswered lookup, a key of another
// width than its columns and an unknown operator as ErrPolicyInvalid, as
// MatchLookupRow fails on every row; and a value its column's type cannot
// read, as SQL fails binding it.
func TestCompileLookup_Refuses(t *testing.T) {
	lookupInts, lookupStrings := lookupColumnTypes()
	columns := lookupTable{{"v", lookupInts}, {"s", lookupStrings}, {"u", core.TypeInfo{}}}
	for name, cond := range map[string]*LookupCond{
		"a column the table lacks": WhereAll(WhereEq("v", int64(1)), WhereNull("missing")),
		"a key column it lacks":    WhereKeyIn([]string{"v", "missing"}, core.Key{int64(1), "x"}),
		"a member":                 WhereMember("v", &Lookup{Table: "u", Project: "id"}),
		"a key member":             WhereKeyMember([]string{"v", "s"}, &Lookup{Table: "u", ProjectKey: []string{"a", "b"}}),
		"a key of another width":   WhereKeyIn([]string{"v", "s"}, core.Key{int64(1), "x"}, core.Key{int64(2)}),
		"an unknown operator":      {Column: "v", Op: "near"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := CompileLookup(&Lookup{Table: "t", Where: cond}, columns.types)
			require.ErrorIs(t, err, ErrPolicyInvalid)
		})
	}
	for name, cond := range map[string]*LookupCond{
		"text for an integer":    WhereIn("v", int64(1), "a"),
		"not a uuid, typed":      WhereEq("s", "x").typed([]core.TypeInfo{{Type: core.FieldTypeUUID}}),
		"an integer for a key's": WhereKeyIn([]string{"s", "v"}, core.Key{"x", "y"}),
		"no scalar, untyped":     WhereEq("u", struct{ X int }{1}),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := CompileLookup(&Lookup{Table: "t", Where: cond}, columns.types)
			require.Error(t, err)
		})
	}
	_, err := CompileLookup(&Lookup{Table: "t"}, nil)
	require.Error(t, err, "a lookup is compiled with its columns' types")
	_, err = CompileLookupAt(&Lookup{Table: "t"}, nil, columns.types)
	require.Error(t, err, "and by position, with their positions")
}

// A compiled lookup matches a row read by position without allocating,
// however many values its set holds.
func TestCompileLookupAt_MatchesWithoutAllocating(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	values := make([]any, 1000)
	for i := range values {
		values[i] = int64(i * 3)
	}
	lookupInts, lookupStrings := lookupColumnTypes()
	columns := lookupTable{{"v", lookupInts}, {"a", lookupInts}, {"b", lookupStrings}, {"tenant", lookupStrings}, {"untyped", core.TypeInfo{}}}
	row := []any{int64(2997), int64(2), "y", "t1", "t1"}
	at := PositionRow(func(i int) any {
		v := row[i]
		return v
	})
	for name, cond := range map[string]*LookupCond{
		"values":  WhereAll(WhereEq("tenant", "t1"), WhereIn("v", values...)),
		"keys":    WhereKeyIn([]string{"a", "b"}, core.Key{int64(1), "x"}, core.Key{int64(2), "y"}).typed([]core.TypeInfo{lookupInts, lookupStrings}),
		"untyped": WhereAll(WhereEq("untyped", "t1"), WhereIn("v", values...)),
	} {
		compiled, err := CompileLookupAt(&Lookup{Table: "t", Where: cond}, columns.at, columns.types)
		require.NoError(t, err)
		truth, err := compiled.EvaluateAt(at)
		require.NoError(t, err)
		require.Equal(t, True, truth, name)
		allocs := testing.AllocsPerRun(100, func() { _, _ = compiled.EvaluateAt(at) })
		assert.Zero(t, allocs, name)
	}
}
