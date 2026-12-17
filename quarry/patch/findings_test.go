//go:build unit

package patch_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// judgedRow has a column per kind of declared constraint, and columns that
// hold no null.
type judgedRow struct {
	ID    int      `json:"id"    db:"id"`
	Mode  string   `json:"mode"  db:"mode"  quarry:"patch" enum:"on,off"`
	Title string   `json:"title" db:"title" quarry:"patch" maxlen:"3"`
	Count int      `json:"count" db:"count" quarry:"patch" min:"5"`
	Tags  []string `json:"tags"  db:"tags"  quarry:"patch" enum:"a,b" minitems:"1" maxitems:"2"`
	Note  *string  `json:"note"  db:"note"  quarry:"patch" maxlen:"4"`
}

// patchFormat parses one change, given as a merge patch and as the JSON
// Patch making it, with the options.
type patchFormat func(schema *patch.PatchSchema, merge, operations string, opts ...patch.ParseOption) (*patch.ParsedPatch, error)

func patchFormats() map[string]patchFormat {
	formats := map[string]patchFormat{
		"merge patch": func(schema *patch.PatchSchema, merge, _ string, opts ...patch.ParseOption) (*patch.ParsedPatch, error) {
			parsed, err := patch.ParseMergePatch([]byte(merge), schema, nil, opts...)
			return parsed, err
		},
		"json patch": func(schema *patch.PatchSchema, _, operations string, opts ...patch.ParseOption) (*patch.ParsedPatch, error) {
			parsed, err := patch.NewParser(schema, nil, opts...).Parse([]byte(operations))
			return parsed, err
		},
	}
	return formats
}

func judgedSchema(t *testing.T) *patch.PatchSchema {
	t.Helper()
	schema, err := patch.GeneratePatchSchema[judgedRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	return schema
}

// Under WithFindings a parse keeps every constraint a body breaks as a
// finding: each names its operation, its path, the constraint and limit, or
// the null a column cannot hold, and the error a default parse refuses the
// body with. The operations keep the values the client sent.
func TestWithFindings_KeepsEveryBrokenConstraint(t *testing.T) {
	schema := judgedSchema(t)
	const (
		merge      = `{"count":null,"mode":"bad","note":"fine","tags":["x","a","y"],"title":"long"}`
		operations = `[{"op":"replace","path":"/count","value":null},{"op":"replace","path":"/mode","value":"bad"},
			{"op":"replace","path":"/note","value":"fine"},{"op":"replace","path":"/tags","value":["x","a","y"]},
			{"op":"replace","path":"/title","value":"long"}]`
	)
	type finding struct {
		operation         int
		path              string
		constraint, limit string
		null              bool
	}
	want := []finding{
		{0, "/count", "", "", true},
		{1, "/mode", core.ConstraintEnum, "on,off", false},
		{3, "/tags", core.ConstraintEnum, "a,b", false},
		{3, "/tags", core.ConstraintEnum, "a,b", false},
		{3, "/tags", core.ConstraintMaxItems, "2", false},
		{4, "/title", core.ConstraintMaxLen, "3", false},
	}
	for format, parse := range patchFormats() {
		t.Run(format, func(t *testing.T) {
			_, refused := parse(schema, merge, operations)
			require.Error(t, refused)
			parsed, err := parse(schema, merge, operations, patch.WithFindings())
			require.NoError(t, err)

			var got []finding
			var errs []error
			for _, f := range parsed.Findings() {
				got = append(got, finding{f.Operation, f.Path, f.Constraint, f.Limit, f.Null})
				errs = append(errs, f.Err)
			}
			assert.Equal(t, want, got)
			require.EqualError(t, errors.Join(errs...), refused.Error())

			require.Len(t, parsed.Operations, 5)
			assert.Equal(t, []string{"/count", "/mode", "/note", "/tags", "/title"}, parsed.AffectedPaths)
			assert.Nil(t, parsed.Operations[0].Value)
			assert.Equal(t, "bad", parsed.Operations[1].Value)
			assert.Equal(t, "long", parsed.Operations[4].Value)
		})
	}
}

// A null that clears an array which must hold an element breaks minitems:
// the column stores the empty array, so the null is no null of its own.
func TestWithFindings_ANullArrayBreaksItsElementCount(t *testing.T) {
	schema := judgedSchema(t)
	for format, parse := range patchFormats() {
		t.Run(format, func(t *testing.T) {
			parsed, err := parse(schema, `{"tags":null}`, `[{"op":"replace","path":"/tags","value":null}]`, patch.WithFindings())
			require.NoError(t, err)
			findings := parsed.Findings()
			require.Len(t, findings, 1)
			assert.Equal(t, core.ConstraintMinItems, findings[0].Constraint)
			assert.Equal(t, "1", findings[0].Limit)
			assert.False(t, findings[0].Null)
		})
	}
}

// What is not a declared constraint is refused under WithFindings as
// without it, and the error is the default parse's: it names the body's
// broken constraints too.
func TestWithFindings_RefusesTheRest(t *testing.T) {
	schema := judgedSchema(t)
	notYours := errors.New("not yours")
	owned := func(any) error { return notYours }
	require.NoError(t, schema.AddPath("/owner", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "owner", Validators: []patch.Validator{owned}}))
	require.NoError(t, schema.AddPath("/frozen", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpTest}, DataType: core.FieldTypeString, SQLColumn: "frozen"}))
	require.NoError(t, schema.UpdatePath("/mode", func(ps *patch.PathSchema) { ps.AllowedOps = append(ps.AllowedOps, patch.PatchOpTest) }))
	tests := []struct {
		name, merge, operations string
		code                    core.Code
	}{
		{"an unknown member", `{"mode":"bad","nope":1}`, `[{"op":"replace","path":"/mode","value":"bad"},{"op":"replace","path":"/nope","value":1}]`, patch.ECodePatchFieldNotFound},
		{"a value of another type", `{"count":"many","mode":"bad"}`, `[{"op":"replace","path":"/count","value":"many"},{"op":"replace","path":"/mode","value":"bad"}]`, patch.ECodePatchValueInvalid},
		{"an operation the path does not allow", `{"frozen":"x","mode":"bad"}`, `[{"op":"replace","path":"/frozen","value":"x"},{"op":"replace","path":"/mode","value":"bad"}]`, patch.ECodeOpNotAllowed},
		{"a validator of the application's", `{"mode":"bad","owner":"b"}`, `[{"op":"replace","path":"/mode","value":"bad"},{"op":"replace","path":"/owner","value":"b"}]`, patch.ECodePatchValueInvalid},
	}
	for _, tt := range tests {
		for format, parse := range patchFormats() {
			t.Run(tt.name+"/"+format, func(t *testing.T) {
				_, refused := parse(schema, tt.merge, tt.operations)
				require.Error(t, refused)
				parsed, err := parse(schema, tt.merge, tt.operations, patch.WithFindings())
				assert.Nil(t, parsed)
				require.EqualError(t, err, refused.Error())
				codes := map[string]bool{}
				for _, failure := range constraintCodedErrors(err) {
					codes[failure.Code] = true
				}
				assert.True(t, codes[tt.code.String()], "%v names no %s", err, tt.code)
			})
		}
	}

	// A test writes nothing, so its value breaks no constraint of a write.
	_, err := patch.NewParser(schema, nil, patch.WithFindings()).Parse([]byte(`[{"op":"test","path":"/mode","value":"bad"}]`))
	require.ErrorContains(t, err, "is not one of")
}

// An operation keeps its first findings and how many there were, as a
// refusal does, and a failure that is no finding past them still refuses.
func TestWithFindings_BoundsAnOperationsFindings(t *testing.T) {
	value := `["` + strings.Repeat(`x","`, 99) + `x"]`
	parsed, err := patch.ParseMergePatch([]byte(`{"tags":`+value+`}`), judgedSchema(t), nil, patch.WithFindings())
	require.NoError(t, err)
	findings := parsed.Findings()
	require.Len(t, findings, 10)
	assert.Equal(t, 101, findings[0].Err.Details[patch.DetailFailureCount])

	schema := judgedSchema(t)
	notYours := errors.New("not yours")
	require.NoError(t, schema.UpdatePath("/tags", func(ps *patch.PathSchema) {
		ps.Validators = append(ps.Validators, func(any) error { return notYours })
	}))
	_, err = patch.ParseMergePatch([]byte(`{"tags":`+value+`}`), schema, nil, patch.WithFindings())
	require.Error(t, err)
}

// A patch that holds findings is written by nothing that does not say it
// judged them: it does not compose, compile or apply.
func TestFindings_AreRefusedUnjudged(t *testing.T) {
	gen := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[judgedRow](gen)
	require.NoError(t, err)
	parsed, err := patch.ParseMergePatch([]byte(`{"mode":"bad","title":"long"}`), schema, nil, patch.WithFindings())
	require.NoError(t, err)
	applier, err := patch.NewApplier[judgedRow](gen, nil)
	require.NoError(t, err)

	writes := map[string]func() error{
		"ComposePatch":  func() error { _, err := patch.ComposePatch(parsed); return err },
		"BuildPatchSQL": func() error { _, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{}); return err },
		"Apply":         func() error { _, err := applier.Apply(parsed, judgedRow{}); return err },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			err := write()
			require.ErrorIs(t, err, patch.ErrUnjudged)
			require.ErrorContains(t, err, "/mode, /title")
			_, coded := errors.AsType[*core.Error](err)
			assert.False(t, coded, "the mistake is the server's, not the request's")
		})
	}

	sql, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{}, patch.WithFindingsJudged())
	require.NoError(t, err)
	assert.Equal(t, []any{"bad", "long"}, sql.Args)

	// The findings are the patch's own: changing what Findings returned, or
	// dropping it, leaves them.
	findings := parsed.Findings()
	clear(findings)
	_, err = patch.ComposePatch(parsed)
	require.ErrorIs(t, err, patch.ErrUnjudged)

	clean, err := patch.ParseMergePatch([]byte(`{"mode":"on"}`), schema, nil, patch.WithFindings())
	require.NoError(t, err)
	assert.Empty(t, clean.Findings())
	_, err = patch.ComposePatch(clean)
	require.NoError(t, err)
}
