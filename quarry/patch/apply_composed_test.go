//go:build unit

package patch_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/patchtest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// composedOn is the parse of body against ApplyRow composed under opts, and
// the applier of its rows.
func composedOn(t *testing.T, body string, opts ...patch.PatchSQLOption) (*patch.ComposedPatch, *patch.Applier[patchtest.ApplyRow]) {
	t.Helper()
	gen := core.NewSchemaGenerator()
	schema := patchtest.MemberPatchSchema(t, gen)
	applier, err := patch.NewApplier[patchtest.ApplyRow](gen, nil)
	require.NoError(t, err)
	var parsed *patch.ParsedPatch
	if body[0] == '[' {
		parsed, err = patch.NewParser(schema, nil).Parse([]byte(body))
	} else {
		parsed, err = patch.ParseMergePatch([]byte(body), schema, nil)
	}
	require.NoError(t, err, body)
	update, err := patch.ComposePatch(parsed, opts...)
	require.NoError(t, err, body)
	return update, applier
}

// applyComposed is the row update leaves of row.
func applyComposed[T any](applier *patch.Applier[T], update *patch.ComposedPatch, row T, reads patch.RowReads) (T, error) {
	var none T
	patched, err := applier.Rows().Apply(update, reflect.ValueOf(row), reads)
	if err != nil {
		return none, err
	}
	after := patched.Interface().(T)
	return after, nil
}

// A composed patch applied to a row folds each column as its SQL does, and
// leaves the row it was given, and everything that row points to, alone.
func TestRowApplier_FoldsEachColumn(t *testing.T) {
	stored := func() patchtest.ApplyRow {
		row := patchtest.ApplyRow{
			ID: 1, Name: "old", Note: new("note"), Rank: 3, Tags: []string{"a"},
			Meta:   map[string]any{"k": "v", "nested": map[string]any{"x": "1", "y": "2"}},
			Dims:   patchtest.ApplyDims{W: 2, H: 7},
			Labels: map[string]string{"old": "v"},
		}
		return row
	}
	tests := []struct {
		name, body string
		want       func(row *patchtest.ApplyRow)
	}{
		{"a scalar", `[{"op":"replace","path":"/name","value":"new"}]`, func(row *patchtest.ApplyRow) { row.Name = "new" }},
		{"a null", `{"note":null}`, func(row *patchtest.ApplyRow) { row.Note = nil }},
		{"an array whole", `{"tags":["b"]}`, func(row *patchtest.ApplyRow) { row.Tags = []string{"b"} }},
		{"an append", `[{"op":"add","path":"/tags/-","value":"b"},{"op":"array_append","path":"/tags","value":"c"}]`,
			func(row *patchtest.ApplyRow) { row.Tags = []string{"a", "b", "c"} }},
		{"a merge", `{"meta":{"k":null,"nested":{"x":"3"}}}`,
			func(row *patchtest.ApplyRow) { row.Meta = map[string]any{"nested": map[string]any{"x": "3", "y": "2"}} }},
		{"members", `[{"op":"add","path":"/meta/nested/z","value":"4"},{"op":"remove","path":"/meta/k"},{"op":"replace","path":"/labels/old","value":"w"}]`,
			func(row *patchtest.ApplyRow) {
				row.Meta = map[string]any{"nested": map[string]any{"x": "1", "y": "2", "z": "4"}}
				row.Labels = map[string]string{"old": "w"}
			}},
		{"a struct's member", `[{"op":"replace","path":"/dims/w","value":9}]`, func(row *patchtest.ApplyRow) { row.Dims.W = 9 }},
		{"nothing", `{}`, func(*patchtest.ApplyRow) {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			update, applier := composedOn(t, tt.body)
			row := stored()
			got, err := applyComposed(applier, update, row, patch.RowReads{})
			require.NoError(t, err)
			want := stored()
			tt.want(&want)
			assert.Equal(t, want, got)
			assert.Equal(t, stored(), row, "the stored row")
		})
	}
}

// A member operation the row does not hold what it needs for is refused
// with the error the store fails the update with. A struct omits an empty
// member its document may hold, so the row does not show that it fails.
func TestRowApplier_HoldsMemberOperationsToTheRow(t *testing.T) {
	row := patchtest.ApplyRow{ID: 1, Meta: map[string]any{"text": "t"}, Dims: patchtest.ApplyDims{W: 2, H: 7}}
	for _, body := range []string{
		`[{"op":"remove","path":"/meta/absent"}]`,
		`[{"op":"replace","path":"/meta/absent","value":1}]`,
		`[{"op":"add","path":"/meta/absent/child","value":1}]`,
		`[{"op":"add","path":"/meta/text/child","value":1}]`,
	} {
		update, applier := composedOn(t, body)
		_, err := applyComposed(applier, update, row, patch.RowReads{})
		unmet := update.Preconditions()[0].Err()
		require.Equal(t, error(unmet), err, body)
	}

	update, applier := composedOn(t, `[{"op":"remove","path":"/dims/note"}]`)
	got, err := applyComposed(applier, update, row, patch.RowReads{})
	require.NoError(t, err)
	assert.Equal(t, row, got)
}

// The columns the store computes keep the value the row has, one the patch
// also writes included, and the columns the update itself sets take theirs.
func TestRowApplier_LeavesTheServersColumns(t *testing.T) {
	update, applier := composedOn(t, `{"name":"new","rank":9}`, patch.WithIncrement("rank"), patch.WithSetNull("note"))
	row := patchtest.ApplyRow{ID: 1, Name: "old", Note: new("note"), Rank: 3}
	got, err := applyComposed(applier, update, row, patch.RowReads{})
	require.NoError(t, err)
	assert.Equal(t, patchtest.ApplyRow{ID: 1, Name: "new", Rank: 3}, got)
}

// A column the store does not read stays as the row has it, and a member
// operation on it is the store's to decide: the row shows nothing of it.
func TestRowApplier_LeavesAColumnTheStoreDoesNotRead(t *testing.T) {
	update, applier := composedOn(t, `[{"op":"replace","path":"/name","value":"new"},{"op":"remove","path":"/meta/k"},{"op":"add","path":"/tags/-","value":"b"}]`)
	reads := patch.RowReads{Column: func(column string) bool {
		read := column == "name"
		return read
	}}
	got, err := applyComposed(applier, update, patchtest.ApplyRow{ID: 1, Name: "old"}, reads)
	require.NoError(t, err)
	assert.Equal(t, patchtest.ApplyRow{ID: 1, Name: "new"}, got)
}

// A timestamp the patch writes is the one the store holds, wherever the
// column's Go type keeps it; a document keeps the text it was sent as.
func TestRowApplier_SettlesTimestamps(t *testing.T) {
	type row struct {
		ID    int64          `json:"id" db:"id"`
		At    time.Time      `json:"at" db:"at" quarry:"patch"`
		Until *time.Time     `json:"until" db:"until" quarry:"patch"`
		Times []time.Time    `json:"times" db:"times" quarry:"patch"`
		Meta  map[string]any `json:"meta" db:"meta" quarry:"patch"`
	}
	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[row](gen)
	require.NoError(t, err)
	applier, err := patch.NewApplier[row](gen, nil)
	require.NoError(t, err)
	const sent = "2026-11-27T12:00:00.1234567Z"
	body, err := json.Marshal(map[string]any{"at": sent, "until": sent, "times": []string{sent}, "meta": map[string]any{"at": sent}})
	require.NoError(t, err)
	parsed, err := patch.ParseMergePatch(body, schema, nil)
	require.NoError(t, err)
	update, err := patch.ComposePatch(parsed)
	require.NoError(t, err)
	holds := func(_ string, at time.Time) (time.Time, error) {
		second := at.Truncate(time.Second)
		return second, nil
	}
	got, err := applyComposed(applier, update, row{ID: 1}, patch.RowReads{Time: holds})
	require.NoError(t, err)
	held := time.Date(2026, time.November, 27, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, row{ID: 1, At: held, Until: &held, Times: []time.Time{held}, Meta: map[string]any{"at": sent}}, got)
}

// A document the store reads back as its text (RowReads.Text) is merged and
// held to its members as the document it spells, and written back as text.
func TestRowApplier_WritesATextColumnsDocument(t *testing.T) {
	type row struct {
		ID   int64 `json:"id" db:"id"`
		Body any   `json:"body" db:"body" quarry:"patch" patch_ops:"replace,add,remove"`
	}
	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[row](gen)
	require.NoError(t, err)
	member, ok := schema.Path("/body")
	require.True(t, ok)
	err = schema.AddPath("/body/*", member)
	require.NoError(t, err)
	applier, err := patch.NewApplier[row](gen, nil)
	require.NoError(t, err)
	reads := patch.RowReads{Text: func(column string) bool {
		text := column == "body"
		return text
	}}
	for _, tt := range []struct {
		name, body string
		stored     any
		want       string
	}{
		{"a document", `[{"op":"replace","path":"/body","value":{"a":"1"}}]`, nil, `{"a":"1"}`},
		{"a member", `[{"op":"replace","path":"/body/a","value":"2"}]`, `{"a":"1","b":"x"}`, `{"a":"2","b":"x"}`},
		{"a member removed", `[{"op":"remove","path":"/body/a"}]`, `{"a":"1","b":"x"}`, `{"b":"x"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := patch.NewParser(schema, nil).Parse([]byte(tt.body))
			require.NoError(t, err)
			update, err := patch.ComposePatch(parsed)
			require.NoError(t, err)
			got, err := applyComposed(applier, update, row{ID: 1, Body: tt.stored}, reads)
			require.NoError(t, err)
			text, isText := got.Body.(string)
			require.True(t, isText, "%T", got.Body)
			assert.JSONEq(t, tt.want, text)
		})
	}
}
