//go:build unit

package patch_test

import (
	"encoding/json"
	"errors"
	"fmt"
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

// documentRow holds typed documents: a struct whose members are written
// always or left out when empty, a pointer to one, and a map of them.
type documentRow struct {
	ID      string                     `json:"id"      db:"id"`
	Mode    string                     `json:"mode"    db:"mode"    quarry:"patch" enum:"on,off"`
	Profile documentProfile            `json:"profile" db:"profile" quarry:"patch"`
	Home    *documentAddress           `json:"home"    db:"home"    quarry:"patch"`
	Sites   map[string]documentAddress `json:"sites"   db:"sites"   quarry:"patch"`
}

type documentProfile struct {
	Name    string                  `json:"name"`
	Email   string                  `json:"email"`
	Limit   int                     `json:"limit,omitempty"`
	Quota   int                     `json:"quota,omitempty,string"`
	Labels  map[string]string       `json:"labels,omitempty"`
	Address *documentAddress        `json:"address,omitempty"`
	Seats   map[int]documentAddress `json:"seats,omitempty"`
	Own     documentOwn             `json:"own"`
}

type documentAddress struct {
	City string `json:"city"`
	Zip  string `json:"zip"`
}

// documentOwn writes its own JSON.
type documentOwn struct{ Text string }

func (o documentOwn) MarshalJSON() ([]byte, error) {
	text := []byte(`{"text":"` + o.Text + `"}`)
	return text, nil
}

func documentSchema(t *testing.T, opts ...core.GeneratorOption) *patch.PatchSchema {
	t.Helper()
	schema, err := patch.GeneratePatchSchema[documentRow](core.NewSchemaGenerator(opts...))
	require.NoError(t, err)
	ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove}
	require.NoError(t, schema.AddPath("/profile/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "profile"}))
	return schema
}

// Under WithFindings a merge that could leave a typed document as its type
// never writes it keeps each member at fault as a finding, at the member's
// own path and in a fixed order, and the object as the client sent it. The
// first one's error is the only one a default parse reports.
func TestWithFindings_KeepsTheMembersADocumentIsLeftWithout(t *testing.T) {
	tests := []struct {
		name, merge string
		members     []string
		value       map[string]any
	}{
		{"members the type always writes, removed", `{"profile":{"name":null,"email":null}}`, []string{"/profile/email", "/profile/name"}, map[string]any{"name": nil, "email": nil}},
		{"a member that writes its own JSON, removed", `{"profile":{"own":null}}`, []string{"/profile/own"}, map[string]any{"own": nil}},
		{"part of an object that may be absent", `{"profile":{"address":{"city":"Oslo"}}}`, []string{"/profile/address/zip"}, map[string]any{"address": map[string]any{"city": "Oslo"}}},
		{"a removal in an object that may be absent", `{"profile":{"address":{"zip":null}}}`, []string{"/profile/address/zip", "/profile/address/city"}, map[string]any{"address": map[string]any{"zip": nil}}},
		{"part of a nullable field's object", `{"home":{}}`, []string{"/home/city", "/home/zip"}, map[string]any{}},
		{"parts of a map's entries", `{"sites":{"b/c":{"city":"Oslo"},"a":{"zip":"1"},"d":null}}`, []string{"/sites/a/city", "/sites/b~1c/zip"},
			map[string]any{"a": map[string]any{"zip": "1"}, "b/c": map[string]any{"city": "Oslo"}, "d": nil}},
		{"an entry under the key the document holds", `{"profile":{"seats":{"01":{"city":"Oslo"}}}}`, []string{"/profile/seats/1/zip"},
			map[string]any{"seats": map[string]any{"1": map[string]any{"city": "Oslo"}}}},
		{"empty members the type leaves out", `{"profile":{"limit":0,"quota":"0","labels":{}}}`, []string{"/profile/labels", "/profile/limit", "/profile/quota"},
			map[string]any{"limit": json.Number("0"), "quota": "0", "labels": map[string]any{}}},
		{"a map the merge may empty", `{"profile":{"labels":{"a":null}}}`, []string{"/profile/labels"}, map[string]any{"labels": map[string]any{"a": nil}}},
	}
	declared := core.WithColumnTypes(map[string]core.SQLType{"profile": core.SQLJSONB, "home": core.SQLJSONB, "sites": core.SQLJSONB})
	for column, schema := range map[string]*patch.PatchSchema{"of its Go type": documentSchema(t), "declared jsonb": documentSchema(t, declared)} {
		for _, tt := range tests {
			t.Run(tt.name+", a column "+column, func(t *testing.T) {
				_, refused := patch.ParseMergePatch([]byte(tt.merge), schema, nil)
				require.Error(t, refused)
				parsed, err := patch.ParseMergePatch([]byte(tt.merge), schema, nil, patch.WithFindings())
				require.NoError(t, err)
				require.Len(t, parsed.Operations, 1)
				op := parsed.Operations[0]
				assert.Equal(t, tt.value, op.Value)

				var members []string
				for _, f := range parsed.Findings() {
					members = append(members, f.Member)
					assert.Equal(t, patch.Finding{Path: op.Path, Member: f.Member, Err: f.Err}, f)
					assert.Equal(t, patch.ECodePatchValueInvalid.String(), f.Err.Code)
				}
				assert.Equal(t, tt.members, members)
				require.EqualError(t, refused, parsed.Findings()[0].Err.Error())
			})
		}
	}
}

// Removing the member with JSON Patch is the same finding, its own path the
// operation's.
func TestWithFindings_KeepsARemovedMember(t *testing.T) {
	schema := documentSchema(t)
	const body = `[{"op":"remove","path":"/profile/name"},{"op":"replace","path":"/mode","value":"bad"},{"op":"remove","path":"/profile/address/zip"},{"op":"remove","path":"/profile/limit"}]`
	_, refused := patch.NewParser(schema, nil).Parse([]byte(body))
	require.Error(t, refused)
	parsed, err := patch.NewParser(schema, nil, patch.WithFindings()).Parse([]byte(body))
	require.NoError(t, err)
	require.Len(t, parsed.Operations, 4)
	var found []string
	var errs []error
	for _, f := range parsed.Findings() {
		found = append(found, fmt.Sprintf("%d %s %s%s", f.Operation, f.Path, f.Constraint, f.Member))
		errs = append(errs, f.Err)
	}
	assert.Equal(t, []string{"0 /profile/name /profile/name", "1 /mode " + core.ConstraintEnum, "2 /profile/address/zip /profile/address/zip"}, found)
	require.EqualError(t, errors.Join(errs...), refused.Error())
}

// A merge a document's type cannot take is refused under WithFindings as
// without it, beside a member that would be a finding too.
func TestWithFindings_RefusesWhatADocumentCannotHold(t *testing.T) {
	schema := documentSchema(t)
	tests := []struct{ name, merge, operations string }{
		{"an unknown member", `{"mode":"bad","profile":{"name":null,"nope":1}}`, `[{"op":"remove","path":"/profile/name"},{"op":"remove","path":"/profile/nope"}]`},
		{"a member in another case", `{"profile":{"email":null,"Name":"x"}}`, `[{"op":"remove","path":"/profile/Name"}]`},
		{"a value of another type", `{"profile":{"name":null,"limit":"x"}}`, `[{"op":"remove","path":"/profile/name"},{"op":"replace","path":"/profile/limit","value":"x"}]`},
		{"a key of another type", `{"profile":{"name":null,"seats":{"x":null}}}`, `[{"op":"remove","path":"/profile/seats/x"}]`},
		{"an object of a type with its own JSON", `{"profile":{"own":{"Text":"x"}}}`, ""},
		{"an object of a type with its own JSON, beside a removed member", `{"profile":{"email":null,"own":{"Text":"x"}}}`, ""},
		{"text no database stores", `{"profile":{"name":null,"email":"a\u0000b"}}`, `[{"op":"remove","path":"/profile/name"},{"op":"replace","path":"/profile/email","value":"a\u0000b"}]`},
		{"another operation", `{"nope":1,"profile":{"name":null,"email":null}}`, `[{"op":"remove","path":"/profile/name"},{"op":"remove","path":"/nope"}]`},
	}
	for _, tt := range tests {
		for format, parse := range patchFormats() {
			if format == "json patch" && tt.operations == "" {
				continue
			}
			t.Run(tt.name+"/"+format, func(t *testing.T) {
				_, refused := parse(schema, tt.merge, tt.operations)
				require.Error(t, refused)
				parsed, err := parse(schema, tt.merge, tt.operations, patch.WithFindings())
				assert.Nil(t, parsed)
				require.EqualError(t, err, refused.Error())
			})
		}
	}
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

	var entries []string
	for i := range 12 {
		entries = append(entries, fmt.Sprintf(`"s%02d":{"city":"Oslo"}`, i))
	}
	parsed, err = patch.ParseMergePatch([]byte(`{"sites":{`+strings.Join(entries, ",")+`}}`), documentSchema(t), nil, patch.WithFindings())
	require.NoError(t, err)
	findings = parsed.Findings()
	require.Len(t, findings, 10)
	assert.Equal(t, "/sites/s09/zip", findings[9].Member)
	assert.Equal(t, 12, findings[0].Err.Details[patch.DetailFailureCount])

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
