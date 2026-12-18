//go:build unit

package patch_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// composeSchema has a scalar, a counter, a stamp, a native array and a
// document whose members a patch writes.
func composeSchema(t *testing.T) *patch.PatchSchema {
	t.Helper()
	ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
	s, err := patch.NewPatchSchema("things", map[string]*patch.PathSchema{
		"/name":       {AllowedOps: ops, DataType: core.FieldTypeString, SQLColumn: "name"},
		"/rank":       {AllowedOps: ops, DataType: core.FieldTypeInt, SQLColumn: "rank"},
		"/tags":       {AllowedOps: append(ops, patch.PatchOpArrayAppend), DataType: core.FieldTypeArray, SQLColumn: "tags", GoType: reflect.TypeFor[[]string]()},
		"/doc":        {AllowedOps: ops, DataType: core.FieldTypeJSON, SQLColumn: "doc"},
		"/doc/**":     {AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "doc"},
		"/version":    {AllowedOps: ops, DataType: core.FieldTypeInt, SQLColumn: "version"},
		"/updated_at": {AllowedOps: ops, DataType: core.FieldTypeTimestamp, SQLColumn: "updated_at"},
	})
	require.NoError(t, err)
	return s
}

func composeParse(t *testing.T, body string) *patch.ParsedPatch {
	t.Helper()
	parsed, err := patch.NewParser(composeSchema(t), nil).Parse([]byte(body))
	require.NoError(t, err)
	return parsed
}

// storedRow reads values, a row's stored values by column.
func storedRow(values map[string]any) patch.StoredRow {
	row := func(column string) (any, bool) {
		v, ok := values[column]
		return v, ok
	}
	return row
}

// A composed update assigns its columns in the order BuildPatchSQL's SET
// clause does, and none, the stamp and counters included, when the patch
// assigns no column of its own. Its Touch, the write of a row whose
// memberships it moves, assigns the stamp and counters alone.
func TestComposedPatch_ColumnsAreTheSetClauses(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	opts := []patch.PatchSQLOption{patch.WithAutoTimestamp("updated_at"), patch.WithTimeFunc(func() time.Time { return at }), patch.WithIncrement("version")}
	parsed := composeParse(t, `[{"op":"replace","path":"/rank","value":2},{"op":"add","path":"/doc/x","value":1},{"op":"replace","path":"/name","value":"a"},{"op":"replace","path":"/version","value":9}]`)
	composed, err := patch.ComposePatch(parsed, opts...)
	require.NoError(t, err)
	assert.Equal(t, []string{"rank", "doc", "name", "updated_at", "version"}, composed.Columns())
	built, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{}, opts...)
	require.NoError(t, err)
	var assigned []string
	for _, a := range built.Assignments {
		assigned = append(assigned, a.Column)
	}
	assert.Equal(t, assigned, composed.Columns())
	rendered, err := composed.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.Equal(t, built, rendered, "BuildPatchSQL renders the composed update")

	serverOnly, err := patch.ComposePatch(composeParse(t, `[{"op":"replace","path":"/version","value":9}]`), opts...)
	require.NoError(t, err)
	assert.Empty(t, serverOnly.Columns())
	assert.False(t, serverOnly.Assigns())
	assert.Empty(t, serverOnly.RelationOps())
	nothing, err := serverOnly.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.True(t, nothing.Empty, "an update assigning nothing renders no statement")
	write, err := serverOnly.Apply(storedRow(nil))
	require.NoError(t, err)
	assert.Equal(t, patch.RowWrite{}, write, "an update assigning nothing writes nothing")

	touch := serverOnly.Touch()
	assert.Equal(t, []string{"updated_at", "version"}, touch.Columns())
	assert.True(t, touch.Assigns())
	assert.Empty(t, touch.RelationOps())
	assert.Empty(t, touch.Preconditions())
	touched, err := touch.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.Equal(t, `"updated_at" = ?1, "version" = "version" + 1`, touched.SetClause)
	write, err = touch.Apply(storedRow(map[string]any{"updated_at": nil, "version": int64(3)}))
	require.NoError(t, err)
	assert.Equal(t, []any{"2026-11-27T12:00:00.000000000Z", int64(4)}, write.Values)

	unstamped, err := patch.ComposePatch(composeParse(t, `[{"op":"replace","path":"/version","value":9}]`))
	require.NoError(t, err)
	assert.False(t, unstamped.Touch().Assigns(), "a touch with nothing to stamp or count assigns nothing")
}

// A set is a column the update assigns as its own change: an update whose
// patch assigns nothing writes it, with the stamps and counters, and the
// change predicate compares it, so a row holding its value already is
// unchanged. A set's column is a server column, named once.
func TestComposedPatch_SetsAssignTheirColumns(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stored := "2026-11-27T12:00:00.000000000Z"
	none, err := patch.NewParser(composeSchema(t), nil).ParseOps(nil)
	require.NoError(t, err)
	clock := patch.WithTimeFunc(func() time.Time { return at })

	deleted, err := patch.ComposePatch(none, patch.WithSetTimestamp("deleted_at", at), patch.WithAutoTimestamp("updated_at"), clock, patch.WithIncrement("version"))
	require.NoError(t, err)
	assert.True(t, deleted.Assigns())
	assert.Equal(t, []string{"deleted_at", "updated_at", "version"}, deleted.Columns())
	built, err := deleted.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.False(t, built.Empty)
	assert.Equal(t, []any{stored, stored}, built.Args)
	write, err := deleted.Apply(storedRow(map[string]any{"deleted_at": nil, "updated_at": nil, "version": int64(1)}))
	require.NoError(t, err)
	assert.Equal(t, patch.RowWrite{Values: []any{stored, stored, int64(2)}, Changed: true}, write)

	restored, err := patch.ComposePatch(none, patch.WithSetNull("deleted_at"), patch.WithAutoTimestamp("updated_at"), clock)
	require.NoError(t, err)
	assert.Equal(t, []string{"deleted_at", "updated_at"}, restored.Columns())
	built, err = restored.SQL(filter.SQLiteDialect{}, patch.WithChangePredicate())
	require.NoError(t, err)
	assert.Contains(t, built.SetClause, `"deleted_at" = NULL`)
	assert.NotEmpty(t, built.ChangePredicate, "the set is compared")
	write, err = restored.Apply(storedRow(map[string]any{"deleted_at": nil}))
	require.NoError(t, err)
	assert.False(t, write.Changed, "a row holding NULL already")
	write, err = restored.Apply(storedRow(map[string]any{"deleted_at": stored}))
	require.NoError(t, err)
	assert.Equal(t, patch.RowWrite{Values: []any{nil, stored}, Changed: true}, write)

	_, err = patch.ComposePatch(none, patch.WithSetNull("updated_at"), patch.WithAutoTimestamp("updated_at"))
	require.ErrorContains(t, err, `patch: server column "updated_at" is named twice`)
}

// Each step takes its own options: composing decides what the update
// writes, rendering how its SQL reads.
func TestComposePatch_TakesTheCompositionOptionsAlone(t *testing.T) {
	parsed := composeParse(t, `[{"op":"replace","path":"/rank","value":2}]`)
	_, err := patch.ComposePatch(parsed, patch.WithStartParam(3))
	require.ErrorContains(t, err, "ComposePatch takes no rendering option")
	_, err = patch.ComposePatch(parsed, patch.WithChangePredicate())
	require.ErrorContains(t, err, "ComposePatch takes no rendering option")

	composed, err := patch.ComposePatch(parsed)
	require.NoError(t, err)
	for _, opt := range []patch.PatchSQLOption{patch.WithIncrement("version"), patch.WithAutoTimestamp("updated_at"), patch.WithTimeFunc(time.Now)} {
		_, err := composed.SQL(filter.SQLiteDialect{}, opt)
		require.ErrorContains(t, err, "ComposedPatch.SQL takes no composition option")
	}
}

// What Apply cannot write as the database does it refuses: a stamp only
// the database evaluates, and a stored value that is not of its column's
// type.
func TestComposedPatch_ApplyRefusesWhatItCannotWrite(t *testing.T) {
	stored := func() map[string]any {
		row := map[string]any{"name": "n", "rank": int64(1), "tags": `["a"]`, "doc": `{"a":1}`, "version": int64(1), "updated_at": nil}
		return row
	}
	stampSQL, err := patch.ComposePatch(composeParse(t, `[{"op":"replace","path":"/name","value":"x"}]`), patch.WithAutoTimestampSQL("updated_at", "NOW()"))
	require.NoError(t, err)
	_, err = stampSQL.Apply(storedRow(stored()))
	require.ErrorContains(t, err, "patch: column updated_at is stamped by the SQL expression NOW(), which only a database evaluates")

	for _, tc := range []struct {
		name, body, column string
		value              any
		want               string
	}{
		{"a column the row lacks", `[{"op":"replace","path":"/name","value":"x"}]`, "", nil, "patch: the row holds no column version"},
		{"a document that is no JSON text", `[{"op":"add","path":"/doc/b","value":2}]`, "doc", int64(1), "patch: column doc: a stored document is JSON text, not int64"},
		{"a document that is no JSON", `[{"op":"add","path":"/doc/b","value":2}]`, "doc", `{"a":`, "patch: column doc: decoding the stored document"},
		{"a document with text after it", `[{"op":"add","path":"/doc/b","value":2}]`, "doc", `{"a":1} {}`, "patch: column doc: decoding the stored document: text follows its value"},
		{"an array to append to that is an object", `[{"op":"array_append","path":"/tags","value":"b"}]`, "tags", `{"a":1}`, "patch: column tags holds an object, not an array, to append to"},
		{"a counter that is no integer", `[{"op":"replace","path":"/name","value":"x"}]`, "version", "1", "patch: counter column version holds string, not an integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			composed, err := patch.ComposePatch(composeParse(t, tc.body), patch.WithIncrement("version"))
			require.NoError(t, err)
			row := stored()
			if tc.column == "" {
				delete(row, "version")
			} else {
				row[tc.column] = tc.value
			}
			_, err = composed.Apply(storedRow(row))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// A NULL counter stays NULL, as SQL's NULL + 1 is NULL, and the stamp is
// its instant's canonical text.
func TestComposedPatch_ApplyCountsAndStamps(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 5, time.FixedZone("", 3600))
	composed, err := patch.ComposePatch(composeParse(t, `[{"op":"replace","path":"/name","value":"x"}]`),
		patch.WithAutoTimestamp("updated_at"), patch.WithTimeFunc(func() time.Time { return at }), patch.WithIncrement("version"), patch.WithIncrement("rank"))
	require.NoError(t, err)
	write, err := composed.Apply(storedRow(map[string]any{"name": "x", "version": nil, "rank": int64(4), "updated_at": nil}))
	require.NoError(t, err)
	want := patch.RowWrite{Values: []any{"x", "2026-11-27T11:00:00.000000005Z", nil, int64(5)}}
	assert.Equal(t, want, write, "the name it holds is unchanged; the stamp and counters move regardless")
}

// Each stamp option adds a column, in the order named: every clocked stamp
// of one update holds the one instant the clock gave, and a fixed one its
// own time. A column stamped twice is refused.
func TestComposedPatch_StampsSeveralColumns(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	reads := 0
	clock := func() time.Time {
		reads++
		later := at.Add(time.Duration(reads-1) * time.Second)
		return later
	}
	parsed := composeParse(t, `[{"op":"replace","path":"/name","value":"x"}]`)
	composed, err := patch.ComposePatch(parsed, patch.WithAutoTimestamp("updated_at"), patch.WithAutoTimestampSQL("seen_at", "NOW()"),
		patch.WithAutoTimestamp("synced_at"), patch.WithTimeFunc(clock))
	require.NoError(t, err)
	assert.Equal(t, []string{"name", "updated_at", "seen_at", "synced_at"}, composed.Columns())
	assert.Equal(t, 1, reads, "the clock is read once for every bound stamp")
	built, err := composed.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.Equal(t, `"name" = ?1, "updated_at" = ?2, "seen_at" = NOW(), "synced_at" = ?3`, built.SetClause)
	assert.Equal(t, []any{"x", "2026-11-27T12:00:00.000000000Z", "2026-11-27T12:00:00.000000000Z"}, built.Args)

	synced := at.Add(-time.Hour)
	fixed, err := patch.ComposePatch(parsed, patch.WithAutoTimestamp("updated_at"), patch.WithAutoTimestampAt("synced_at", synced), patch.WithTimeFunc(func() time.Time { return at }))
	require.NoError(t, err)
	write, err := fixed.Apply(storedRow(map[string]any{"name": "n"}))
	require.NoError(t, err)
	assert.Equal(t, []any{"x", "2026-11-27T12:00:00.000000000Z", "2026-11-27T11:00:00.000000000Z"}, write.Values)

	_, err = patch.ComposePatch(parsed, patch.WithAutoTimestamp("updated_at"), patch.WithAutoTimestampSQL("updated_at", "NOW()"))
	require.ErrorContains(t, err, `patch: server column "updated_at" is named twice`)
}

// A monotonic stamp is the later of its time and a step past the stamp
// the row holds, its time for a NULL one, as the SQL dialects render it;
// a stored stamp that is no timestamp is refused, and so is a step that
// is not a positive whole number of microseconds.
func TestComposedPatch_StampsAfterTheStoredStamp(t *testing.T) {
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	parsed := composeParse(t, `[{"op":"replace","path":"/name","value":"x"}]`)
	composed, err := patch.ComposePatch(parsed, patch.WithMonotonicTimestamp("updated_at", at, time.Millisecond))
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		stored any
		want   string
	}{
		{"a NULL stamp", nil, "2026-11-27T12:00:00.000000000Z"},
		{"a stamp more than a step behind", "2026-11-27T11:59:59.000000000Z", "2026-11-27T12:00:00.000000000Z"},
		{"a stamp less than a step behind", "2026-11-27T11:59:59.999500000Z", "2026-11-27T12:00:00.000500000Z"},
		{"a stamp at the time", "2026-11-27T12:00:00.000000000Z", "2026-11-27T12:00:00.001000000Z"},
		{"a stamp ahead of the time", "2026-11-27T12:00:05.000000000Z", "2026-11-27T12:00:05.001000000Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write, err := composed.Apply(storedRow(map[string]any{"name": "n", "updated_at": tc.stored}))
			require.NoError(t, err)
			assert.Equal(t, []any{"x", tc.want}, write.Values)
		})
	}
	_, err = composed.Apply(storedRow(map[string]any{"name": "n", "updated_at": "yesterday"}))
	require.ErrorContains(t, err, "patch: column updated_at: stored stamp: invalid timestamp")

	sqlite, err := composed.SQL(filter.SQLiteDialect{})
	require.NoError(t, err)
	assert.Equal(t, `"name" = ?1, "updated_at" = quarry_stamp(?2, "updated_at", 1000)`, sqlite.SetClause)
	postgres, err := composed.SQL(filter.PostgresDialect{})
	require.NoError(t, err)
	assert.Equal(t, `"name" = $1, "updated_at" = GREATEST($2, "updated_at" + INTERVAL '1000 microseconds')`, postgres.SetClause)
	assert.Equal(t, []any{"x", "2026-11-27T12:00:00.000000000Z"}, postgres.Args)

	for _, step := range []time.Duration{0, -time.Microsecond, 1500 * time.Nanosecond} {
		_, err := patch.ComposePatch(parsed, patch.WithMonotonicTimestamp("updated_at", at, step))
		require.ErrorContains(t, err, "not a positive whole number of microseconds", step)
	}
}

// Applying an update twice, or to two rows, writes each the same: a member
// write into a value an earlier one set does not write into the composed
// update's own.
func TestComposedPatch_ApplyLeavesTheUpdateAsItWas(t *testing.T) {
	composed, err := patch.ComposePatch(composeParse(t, `[{"op":"add","path":"/doc/x","value":{}},{"op":"add","path":"/doc/x/y","value":1},{"op":"remove","path":"/doc/a"}]`))
	require.NoError(t, err)
	for range 2 {
		write, err := composed.Apply(storedRow(map[string]any{"doc": `{"a":1,"b":2}`}))
		require.NoError(t, err)
		want := patch.RowWrite{Values: []any{`{"b":2,"x":{"y":1}}`}, Changed: true}
		assert.Equal(t, want, write)
	}
}

// A stored row a member operation does not apply to fails with that
// operation's error, the first in patch order, as the SQL update reports
// it; the same write over a row it applies to is written.
func TestComposedPatch_ApplyChecksThePreconditionsInPatchOrder(t *testing.T) {
	composed, err := patch.ComposePatch(composeParse(t, `[{"op":"replace","path":"/name","value":"x"},{"op":"remove","path":"/doc/b"},{"op":"replace","path":"/doc/a/c","value":1}]`))
	require.NoError(t, err)
	pre := composed.Preconditions()
	require.Len(t, pre, 2)
	_, err = composed.Apply(storedRow(map[string]any{"name": "n", "doc": `{"a":1}`}))
	require.EqualError(t, err, pre[0].Err().Error())
	_, err = composed.Apply(storedRow(map[string]any{"name": "n", "doc": `{"a":1,"b":2}`}))
	require.EqualError(t, err, pre[1].Err().Error(), "a member below a scalar")
	_, err = composed.Apply(storedRow(map[string]any{"name": "n", "doc": nil}))
	require.EqualError(t, err, pre[0].Err().Error(), "a NULL document holds no member")
	write, err := composed.Apply(storedRow(map[string]any{"name": "n", "doc": `{"a":{"c":0},"b":2}`}))
	require.NoError(t, err)
	want := patch.RowWrite{Values: []any{"x", `{"a":{"c":1}}`}, Changed: true}
	assert.Equal(t, want, write)
}

type composedAddress struct {
	City string `json:"city"`
	Zip  string `json:"zip"`
}

type composedAddressRow struct {
	Home *composedAddress `json:"home" db:"home" quarry:"patch"`
}

// A merge into a typed document writes the merged object whole where the
// row holds no document, as a write of it whole stores it, and merges into
// a stored one.
func TestComposedPatch_ApplyMergesIntoNullWhole(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[composedAddressRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	merge, err := patch.ParseMergePatch([]byte(`{"home":{"city":"c"}}`), schema, nil)
	require.NoError(t, err)
	composed, err := patch.ComposePatch(merge)
	require.NoError(t, err)
	whole, err := patch.ComposePatch(composeReplace(t, schema, `{"city":"c","zip":""}`))
	require.NoError(t, err)
	written, err := whole.Apply(storedRow(map[string]any{"home": nil}))
	require.NoError(t, err)

	for _, stored := range []any{nil, `null`, `[]`} {
		write, err := composed.Apply(storedRow(map[string]any{"home": stored}))
		require.NoError(t, err)
		assert.Equal(t, written, write, "a row holding %v", stored)
	}
	write, err := composed.Apply(storedRow(map[string]any{"home": `{"city":"s","zip":"z"}`}))
	require.NoError(t, err)
	require.Len(t, write.Values, 1)
	assert.JSONEq(t, `{"city":"c","zip":"z"}`, write.Values[0].(string), "a stored document is merged into")
}

// composeReplace is a JSON Patch replacing home with value, parsed against
// schema.
func composeReplace(t *testing.T, schema *patch.PatchSchema, value string) *patch.ParsedPatch {
	t.Helper()
	parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[{"op":"replace","path":"/home","value":` + value + `}]`))
	require.NoError(t, err)
	return parsed
}
