//go:build unit

package patch_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// catalogSchema has a string column, a document whose members are paths, a
// path without a column, and a relation that also allows test.
func catalogSchema() *patch.PatchSchema {
	s := newSchema("items", 2, map[string]*patch.PathSchema{
		"/name":   {AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpMove, patch.PatchOpTest}, DataType: core.FieldTypeString, GoType: reflect.TypeFor[string](), SQLColumn: "name"},
		"/note":   {AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpRemove, patch.PatchOpMove}, DataType: core.FieldTypeString, SQLColumn: "note"},
		"/doc/**": {AllowedOps: []patch.PatchOp{patch.PatchOpAdd}, DataType: core.FieldTypeAny},
		"/loose":  {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString},
		"/tags": {
			AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpAdd, patch.PatchOpRemove, patch.PatchOpTest},
			DataType:   core.FieldTypeArray, GoType: reflect.TypeFor[[]string](),
			Relation: &core.RelationSchema{JoinTable: "item_tags", SourceColumns: []string{"item_id"}, TargetColumns: []string{"tag_id"}},
		},
	})
	s.MaxRelationValues = 2
	return s
}

// Every code patch defines is one a request or a server's use can provoke,
// and has a case here: a code with none is dead, and this test fails for it.
func TestEveryCodeIsProvoked(t *testing.T) {
	jsonPatch := func(body string, cfg *core.ParserConfig) error {
		_, err := patch.NewParser(catalogSchema(), cfg).Parse([]byte(body))
		return err
	}
	compile := func(body string) error {
		parsed, err := patch.NewParser(catalogSchema(), nil).Parse([]byte(body))
		require.NoError(t, err, body)
		_, err = patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
		return err
	}
	policy := func(body string, opt patch.PolicyOption) error {
		parsed, err := patch.NewParser(catalogSchema(), nil).Parse([]byte(body))
		require.NoError(t, err, body)
		err = patch.ApplyPolicy(parsed, mustPolicy(t, opt))
		return err
	}
	cases := map[core.Code]func() error{
		patch.ECodeOpNotAllowed: func() error {
			err := jsonPatch(`[{"op":"add","path":"/name","value":"x"}]`, nil)
			return err
		},
		patch.ECodePathTooDeep: func() error {
			cfg := core.DefaultConfig()
			cfg.MaxDepth = 2
			err := jsonPatch(`[{"op":"add","path":"/doc/a/b","value":1}]`, cfg)
			return err
		},
		patch.ECodeTooManyOps: func() error {
			err := jsonPatch(`[{"op":"replace","path":"/name","value":"a"},{"op":"replace","path":"/name","value":"b"},{"op":"replace","path":"/name","value":"c"}]`, nil)
			return err
		},
		patch.ECodeInputTooLarge: func() error {
			cfg := core.DefaultConfig()
			cfg.MaxInputSize = 8
			err := jsonPatch(`[{"op":"replace","path":"/name","value":"x"}]`, cfg)
			return err
		},
		patch.ECodeInvalidPatchOp: func() error {
			err := jsonPatch(`[{"op":"upsert","path":"/name","value":"x"}]`, nil)
			return err
		},
		patch.ECodePatchFieldNotFound: func() error {
			err := jsonPatch(`[{"op":"replace","path":"/colour","value":"x"}]`, nil)
			return err
		},
		patch.ECodePatchValueInvalid: func() error {
			err := jsonPatch(`[{"op":"replace","path":"/name","value":5}]`, nil)
			return err
		},
		patch.ECodeInvalidJSON: func() error {
			err := jsonPatch(`not json`, nil)
			return err
		},
		patch.ECodePatchPolicyForbidden: func() error {
			err := policy(`[{"op":"replace","path":"/name","value":"x"}]`, patch.ForbidPaths("/name"))
			return err
		},
		patch.ECodePatchPolicyValue: func() error {
			err := policy(`[{"op":"replace","path":"/name","value":"x"}]`, patch.ConstrainValues("/name", patch.ValueConstraint{AllowedValues: []any{"y"}}))
			return err
		},
		patch.ECodeRelationVerbNotAllowed: func() error {
			err := compile(`[{"op":"test","path":"/tags","value":["a"]}]`)
			return err
		},
		patch.ECodeRelationValueInvalid: func() error {
			err := jsonPatch(`[{"op":"add","path":"/tags","value":[]}]`, nil)
			return err
		},
		patch.ECodeRelationPatchTooLarge: func() error {
			err := jsonPatch(`[{"op":"add","path":"/tags","value":["a","b","c"]}]`, nil)
			return err
		},
		patch.ECodeTestOpSQL: func() error {
			err := compile(`[{"op":"test","path":"/name","value":"x"}]`)
			return err
		},
		patch.ECodeOpNotSQLCompilable: func() error {
			err := compile(`[{"op":"move","from":"/note","path":"/name"}]`)
			return err
		},
	}
	for _, code := range patch.Codes() {
		provoke, ok := cases[code]
		if !assert.True(t, ok, "%s has no case that provokes it", code) {
			continue
		}
		var pe *core.ParseError
		err := provoke()
		codeString := code.String()
		if assert.ErrorAs(t, err, &pe, codeString) {
			assert.Equal(t, code.String(), pe.Code, pe.Message)
		}
	}
	assert.Len(t, cases, len(patch.Codes()), "a case for a code patch does not define")

	// A schema path with no column is the server's schema, not the request.
	err := compile(`[{"op":"replace","path":"/loose","value":"x"}]`)
	assert.ErrorIs(t, err, patch.ErrSQLColumnMissing)
	assert.ErrorContains(t, err, "path /loose")
	_, isParseError := errors.AsType[*core.ParseError](err)
	assert.False(t, isParseError)
}

// A document's operations are refused by index, as a client counts them;
// a replace body's members, which it does not count, by path alone.
// MaxOperations bounds the operations a patch counts, never the members of
// a document written whole: a create or a replace body names each member
// of its schema once, however many there are.
func TestMaxOperations_BoundsPatchesAlone(t *testing.T) {
	schema := catalogSchema()
	require.Equal(t, 2, schema.MaxOperations)
	members := map[string]any{"name": "a", "note": "n", "loose": "l"}
	var ops []patch.RawPatchOp
	for _, name := range []string{"loose", "name", "note"} {
		ops = append(ops, patch.RawPatchOp{Op: "replace", Path: "/" + name, Value: members[name], HasValue: true})
	}
	parser := patch.NewParser(schema, nil)

	_, err := parser.ParseOps(ops)
	requireCode(t, err, patch.ECodeTooManyOps.String())
	_, err = patch.ParseMergePatchMap(members, schema, nil)
	requireCode(t, err, patch.ECodeTooManyOps.String())

	replaced, err := parser.ParseMembers(ops)
	require.NoError(t, err)
	assert.Len(t, replaced.Operations, 3)
	created, err := patch.ParseMergeMembers(members, schema, nil)
	require.NoError(t, err)
	assert.Len(t, created.Operations, 3)
}

func TestParseMembers_RefusesAMemberByItsPath(t *testing.T) {
	parser := patch.NewParser(catalogSchema(), nil)
	ops := []patch.RawPatchOp{
		{Op: "replace", Path: "/colour", Value: "red", HasValue: true},
		{Op: "replace", Path: "/name", Value: 7, HasValue: true},
	}
	for _, tt := range []struct {
		name  string
		parse func([]patch.RawPatchOp) (*patch.ParsedPatch, error)
		index []int
	}{
		{"a document's operations", parser.ParseOps, []int{0, 1}},
		{"a replace body's members", parser.ParseMembers, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.parse(ops)
			require.Error(t, err)
			joined, ok := err.(interface{ Unwrap() []error })
			require.True(t, ok, "every refusal is reported: %v", err)
			refusals := joined.Unwrap()
			require.Len(t, refusals, 2)
			var paths []string
			var indexes []int
			for _, refusal := range refusals {
				pe, isParseError := errors.AsType[*core.ParseError](refusal)
				require.True(t, isParseError, "%v", refusal)
				paths = append(paths, pe.Path)
				if pe.Index != nil {
					indexes = append(indexes, *pe.Index)
				}
				if tt.index == nil {
					assert.NotContains(t, pe.Message, "index", "a member's refusal names no operation")
				}
			}
			assert.Equal(t, []string{"/colour", "/name"}, paths)
			assert.Equal(t, tt.index, indexes)
		})
	}
}
