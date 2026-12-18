//go:build unit

package patch_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// depthSchema has a document field whose members a JSON Patch writes, a
// native array field whose elements it appends, and a string field.
func depthSchema(t *testing.T) *patch.PatchSchema {
	t.Helper()
	ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove, patch.PatchOpTest}
	schema, err := patch.NewPatchSchema("docs", map[string]*patch.PathSchema{
		"/doc":    {AllowedOps: ops, DataType: core.FieldTypeJSON, SQLColumn: "doc"},
		"/doc/**": {AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "doc"},
		"/list":   {AllowedOps: append(ops, patch.PatchOpArrayAppend), DataType: core.FieldTypeArray, SQLColumn: "list"},
		"/list/-": {AllowedOps: ops, DataType: core.FieldTypeAny},
		"/name":   {AllowedOps: ops, DataType: core.FieldTypeString, SQLColumn: "name"},
	})
	require.NoError(t, err)
	return schema
}

// nested is JSON text nesting depth arrays and objects, alternating, around
// a scalar: nested(0) is 1, nested(2) is [{"k":1}].
func nested(depth int) string {
	var open, closing strings.Builder
	for i := range depth {
		if i%2 == 0 {
			open.WriteString(`[`)
			continue
		}
		open.WriteString(`{"k":`)
	}
	for i := depth - 1; i >= 0; i-- {
		if i%2 == 0 {
			closing.WriteString(`]`)
			continue
		}
		closing.WriteString(`}`)
	}
	text := open.String() + "1" + closing.String()
	return text
}

// decoded is text decoded as a request body's value is.
func decoded(t *testing.T, text string) any {
	t.Helper()
	var v any
	require.NoError(t, core.StdlibJSON{}.Decode([]byte(text), &v))
	return v
}

// depthParse parses a value nesting depth levels into a request's
// operation against schema.
type depthParse func(t *testing.T, schema *patch.PatchSchema, depth int) error

// jsonPatchOf parses a JSON Patch of one op at path, its value depth deep.
func jsonPatchOf(op, path string) depthParse {
	parse := func(t *testing.T, schema *patch.PatchSchema, depth int) error {
		body := `[{"op":"` + op + `","path":"` + path + `","value":` + nested(depth) + `}]`
		_, err := patch.NewParser(schema, nil).Parse([]byte(body))
		return err
	}
	return parse
}

// Every value a request writes is held to MaxDocumentDepth, arrays and
// objects alike, counted from its field: a member nested below a path,
// or an element appended below an array, starts that many levels down.
func TestMaxDocumentDepth_BoundsEveryWrittenValue(t *testing.T) {
	limit := core.DefaultConfig().MaxDocumentDepth
	require.Equal(t, 64, limit)
	for _, tt := range []struct {
		name string
		path string
		// below is how many levels below its field the value starts.
		below int
		parse depthParse
	}{
		{name: "a merge patch member", path: "/doc", parse: func(t *testing.T, schema *patch.PatchSchema, depth int) error {
			_, err := patch.ParseMergePatch([]byte(`{"doc":`+nested(depth)+`}`), schema, nil)
			return err
		}},
		{name: "an array inside a merging object", path: "/doc", parse: func(t *testing.T, schema *patch.PatchSchema, depth int) error {
			_, err := patch.ParseMergePatch([]byte(`{"doc":{"x":`+nested(depth-1)+`}}`), schema, nil)
			return err
		}},
		{name: "a JSON Patch add", path: "/doc", parse: jsonPatchOf("add", "/doc")},
		{name: "a JSON Patch replace", path: "/doc", parse: jsonPatchOf("replace", "/doc")},
		{name: "a JSON Patch test", path: "/doc", parse: jsonPatchOf("test", "/doc")},
		{name: "a member two levels down", path: "/doc/a/b", below: 2, parse: jsonPatchOf("add", "/doc/a/b")},
		{name: "an array_append element", path: "/list", below: 1, parse: jsonPatchOf("array_append", "/list")},
		{name: "an add at an array's end", path: "/list/-", below: 1, parse: jsonPatchOf("add", "/list/-")},
		{name: "a replace body's member", path: "/doc", parse: func(t *testing.T, schema *patch.PatchSchema, depth int) error {
			ops := []patch.RawPatchOp{{Op: "replace", Path: "/doc", Value: decoded(t, nested(depth)), HasValue: true}}
			_, err := patch.NewParser(schema, nil).ParseMembers(ops)
			return err
		}},
		{name: "a create body's member", path: "/doc", parse: func(t *testing.T, schema *patch.PatchSchema, depth int) error {
			_, err := patch.ParseCreateMembers(map[string]any{"doc": decoded(t, nested(depth))}, schema, nil)
			return err
		}},
		{name: "a server's Go value", path: "/doc", parse: func(t *testing.T, schema *patch.PatchSchema, depth int) error {
			ops := []patch.RawPatchOp{{Op: "replace", Path: "/doc", Value: json.RawMessage(nested(depth))}}
			_, err := patch.NewParser(schema, nil).ParseOps(ops)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			schema := depthSchema(t)
			deepest := limit - tt.below
			err := tt.parse(t, schema, deepest)
			require.NoError(t, err, "a value nesting the field's document %d levels deep", limit)

			err = tt.parse(t, schema, deepest+1)
			pe, isCodedError := errors.AsType[*core.Error](err)
			require.True(t, isCodedError, "%v", err)
			assert.Equal(t, patch.ECodePathTooDeep.String(), pe.Code, pe.Message)
			assert.Equal(t, tt.path, pe.Path)
			assert.Contains(t, pe.Message, "64")
		})
	}
}

// A configured bound applies as the default does, and a scalar field's
// value, which cannot nest, is never measured.
func TestMaxDocumentDepth_Configured(t *testing.T) {
	schema := depthSchema(t)
	cfg := &core.ParserConfig{MaxDocumentDepth: 3}
	_, err := patch.ParseMergePatch([]byte(`{"doc":`+nested(3)+`}`), schema, cfg)
	require.NoError(t, err)
	_, err = patch.ParseMergePatch([]byte(`{"doc":`+nested(4)+`}`), schema, cfg)
	requireCode(t, err, patch.ECodePathTooDeep.String())

	_, err = patch.NewParser(schema, cfg).Parse([]byte(`[{"op":"replace","path":"/doc/a/b/c/d","value":1}]`))
	requireCode(t, err, patch.ECodePathTooDeep.String())
	_, err = patch.NewParser(schema, cfg).Parse([]byte(`[{"op":"replace","path":"/doc/a/b/c","value":1}]`))
	require.NoError(t, err)

	_, err = patch.ParseMergePatch([]byte(`{"name":"x"}`), schema, &core.ParserConfig{MaxDocumentDepth: 1})
	require.NoError(t, err)
}

// A parser built directly may be configured past what SQLite reads, which
// quarry.New refuses (core.ParserConfig.Validate); the SQL a SQLite update
// binds is held to SQLite's depth then, refused before any statement runs.
func TestBuildPatchSQL_SQLiteRefusesADocumentItCannotRead(t *testing.T) {
	cfg := &core.ParserConfig{MaxDocumentDepth: 2000}
	parsed, err := patch.NewParser(depthSchema(t), cfg).Parse([]byte(`[{"op":"replace","path":"/doc","value":` + nested(1001) + `}]`))
	require.NoError(t, err)

	_, err = patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
	pe, isCodedError := errors.AsType[*core.Error](err)
	require.True(t, isCodedError, "%v", err)
	assert.Equal(t, patch.ECodePathTooDeep.String(), pe.Code, pe.Message)
	assert.Equal(t, "/doc", pe.Path)
	require.ErrorIs(t, err, core.ErrDocumentBeyondStorage)

	_, err = patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	require.NoError(t, err, "PostgreSQL's jsonb reads it")
}
