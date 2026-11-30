//go:build unit

package patch_test

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/patchtest"
	"github.com/ashtonian/pkg/quarry/patch"
)

func TestBuildPatchSQL_RefusesServerColumns(t *testing.T) {
	parsed, err := patch.NewParser(patchtest.FoldSchema(), nil).Parse([]byte(`[{"op":"replace","path":"/name","value":"n"}]`))
	require.NoError(t, err)
	for name, opts := range map[string][]patch.PatchSQLOption{
		"a counter that is not an identifier": {patch.WithIncrement("version; DROP TABLE items")},
		"a counter named twice":               {patch.WithIncrement("version"), patch.WithIncrement("version")},
		"a counter that is the timestamp":     {patch.WithAutoTimestamp("updated_at"), patch.WithIncrement("updated_at")},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{}, opts...)
			require.Error(t, err)
			assert.Nil(t, res)
		})
	}
}

func TestBuildPatchSQL_RejectsUncompilableOps(t *testing.T) {
	parser := patch.NewParser(patchtest.FoldSchema(), nil)
	cases := map[string]struct {
		ops  string
		code string
	}{
		"move":                                  {ops: `[{"op":"move","from":"/name","path":"/name"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"copy":                                  {ops: `[{"op":"copy","from":"/name","path":"/name"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"nested append":                         {ops: `[{"op":"array_append","path":"/meta/color","value":"red"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"a member that reads as an array index": {ops: `[{"op":"replace","path":"/meta/0","value":"red"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"the end of an array":                   {ops: `[{"op":"add","path":"/meta/-","value":"red"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"test":                                  {ops: `[{"op":"test","path":"/name","value":"orig"}]`, code: patch.ECodeTestOpSQL.String()},
		// A native array's element is written only by an add at its end.
		"an element inserted at the start":    {ops: `[{"op":"add","path":"/tags/0","value":"x"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"an element inserted past the end":    {ops: `[{"op":"add","path":"/tags/3","value":"x"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"an element replaced":                 {ops: `[{"op":"replace","path":"/tags/0","value":"x"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"an element removed":                  {ops: `[{"op":"remove","path":"/tags/0"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"the end of an array replaced":        {ops: `[{"op":"replace","path":"/tags/-","value":"x"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
		"an element inserted after an append": {ops: `[{"op":"add","path":"/tags/-","value":"x"},{"op":"add","path":"/tags/0","value":"y"}]`, code: patch.ECodeOpNotSQLCompilable.String()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := parser.Parse([]byte(tc.ops))
			require.NoError(t, err)
			res, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
			require.Error(t, err)
			assert.Nil(t, res, "a rejected op must not yield a result a caller could treat as an empty patch")
			var pe *core.ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.code, pe.Code)
		})
	}
}

// endSchema is FoldSchema's tags beside native arrays of timestamps,
// unsigned integers and enum values, each with its elements named.
func endSchema(t *testing.T) *patch.PatchSchema {
	t.Helper()
	whole := []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpAdd, patch.PatchOpRemove, patch.PatchOpArrayAppend}
	element := &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}, DataType: core.FieldTypeAny}
	array := func(goType reflect.Type, column string, validators ...patch.Validator) *patch.PathSchema {
		ps := &patch.PathSchema{AllowedOps: whole, DataType: core.FieldTypeArray, GoType: goType, SQLColumn: column, Validators: validators}
		return ps
	}
	s := patchtest.FoldSchema()
	for path, ps := range map[string]*patch.PathSchema{
		"/stamps": array(reflect.TypeFor[[]time.Time](), "stamps"), "/stamps/*": element,
		"/counts": array(reflect.TypeFor[[]uint64](), "counts"), "/counts/*": element,
		"/moods": array(reflect.TypeFor[[]string](), "moods", enumValidator("sad", "ok")), "/moods/*": element,
	} {
		require.NoError(t, s.AddPath(path, ps))
	}
	return s
}

// An add at the end of a native array ("/tags/-") is the array_append of
// its element: the same statement on each dialect, and the same write over
// a stored row, alone, folded onto a whole-array write, and beside appends.
func TestBuildPatchSQL_AnAddAtAnArraysEndAppends(t *testing.T) {
	parser := patch.NewParser(endSchema(t), nil)
	stored := map[string]any{"tags": `["zero"]`, "stamps": `["2026-01-01T00:00:00Z"]`, "counts": nil, "name": "orig"}
	row := func(column string) (any, bool) {
		v, ok := stored[column]
		return v, ok
	}
	for _, tc := range []struct {
		name, end, appended string
	}{
		{"alone", `[{"op":"add","path":"/tags/-","value":"x"}]`, `[{"op":"array_append","path":"/tags","value":"x"}]`},
		{"after a replace", `[{"op":"replace","path":"/tags","value":["a"]},{"op":"add","path":"/tags/-","value":"b"}]`,
			`[{"op":"replace","path":"/tags","value":["a"]},{"op":"array_append","path":"/tags","value":"b"}]`},
		{"after a remove", `[{"op":"remove","path":"/tags"},{"op":"add","path":"/tags/-","value":"b"}]`,
			`[{"op":"remove","path":"/tags"},{"op":"array_append","path":"/tags","value":"b"}]`},
		{"beside appends", `[{"op":"add","path":"/tags/-","value":"a"},{"op":"array_append","path":"/tags","value":"b"},{"op":"add","path":"/tags/-","value":"c"}]`,
			`[{"op":"array_append","path":"/tags","value":"a"},{"op":"array_append","path":"/tags","value":"b"},{"op":"array_append","path":"/tags","value":"c"}]`},
		{"replaced after", `[{"op":"add","path":"/tags/-","value":"x"},{"op":"replace","path":"/tags","value":["a"]}]`,
			`[{"op":"array_append","path":"/tags","value":"x"},{"op":"replace","path":"/tags","value":["a"]}]`},
		{"a timestamp in another offset", `[{"op":"add","path":"/stamps/-","value":"2026-10-01T02:00:00+02:00"}]`,
			`[{"op":"array_append","path":"/stamps","value":"2026-10-01T02:00:00+02:00"}]`},
		{"an integer past a float's precision, to a NULL array", `[{"op":"add","path":"/counts/-","value":9007199254740993}]`,
			`[{"op":"array_append","path":"/counts","value":9007199254740993}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end, err := parser.Parse([]byte(tc.end))
			require.NoError(t, err)
			appended, err := parser.Parse([]byte(tc.appended))
			require.NoError(t, err)
			for _, d := range []patch.SQLDialect{filter.SQLiteDialect{}, filter.PostgresDialect{}} {
				want, err := patch.BuildPatchSQL(appended, d)
				require.NoError(t, err)
				got, err := patch.BuildPatchSQL(end, d)
				require.NoError(t, err)
				assert.Equal(t, want, got, "%T", d)
			}
			wantUpdate, err := patch.ComposePatch(appended)
			require.NoError(t, err)
			gotUpdate, err := patch.ComposePatch(end)
			require.NoError(t, err)
			want, err := wantUpdate.Apply(row)
			require.NoError(t, err)
			got, err := gotUpdate.Apply(row)
			require.NoError(t, err)
			assert.Equal(t, want, got, "Apply")
		})
	}
}

// An add at the end of a native array is refused what its array_append is:
// an element the field's validators refuse, or one its element type does
// not hold, when it parses; an element no store holds, naming the add, in
// SQL and in Apply alike.
func TestParse_AnAddAtAnArraysEndIsHeldToTheArraysElement(t *testing.T) {
	parser := patch.NewParser(endSchema(t), nil)
	for _, tc := range []struct {
		name, end, appended string
	}{
		{"a value the field's validator refuses", `[{"op":"add","path":"/moods/-","value":"happy"}]`, `[{"op":"array_append","path":"/moods","value":"happy"}]`},
		{"a value that is no element", `[{"op":"add","path":"/stamps/-","value":"noon"}]`, `[{"op":"array_append","path":"/stamps","value":"noon"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, want := parser.Parse([]byte(tc.appended))
			require.Error(t, want)
			_, got := parser.Parse([]byte(tc.end))
			require.Error(t, got)
			wantErr, gotErr := requireParseError(t, want), requireParseError(t, got)
			assert.Equal(t, wantErr.Code, gotErr.Code, "%v", got)
		})
	}
	t.Run("an integer no store holds", func(t *testing.T) {
		for _, body := range []string{
			`[{"op":"add","path":"/counts/-","value":9223372036854775808}]`,
			`[{"op":"replace","path":"/counts","value":[1]},{"op":"add","path":"/counts/-","value":9223372036854775808}]`,
		} {
			parsed, err := parser.Parse([]byte(body))
			require.NoError(t, err, "a uint64 holds the value")
			refusals := map[string]error{}
			for _, d := range []patch.SQLDialect{filter.SQLiteDialect{}, filter.PostgresDialect{}} {
				_, refusals[fmt.Sprintf("%T", d)] = patch.BuildPatchSQL(parsed, d)
			}
			update, err := patch.ComposePatch(parsed)
			if err == nil {
				_, err = update.Apply(func(string) (any, bool) { return `[1]`, true })
			}
			refusals["Apply"] = err
			for name, err := range refusals {
				pe := requireParseError(t, err)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), pe.Code, "%s: %s", name, body)
				assert.Equal(t, "/counts/-", pe.Path, "%s: %s", name, body)
			}
		}
	})
}

func requireParseError(t *testing.T, err error) *core.ParseError {
	t.Helper()
	var pe *core.ParseError
	require.ErrorAs(t, err, &pe)
	return pe
}
