//go:build unit

package patch_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// signedDocument is required on patch and defaulted on every operation.
type signedDocument struct {
	Title string `json:"title" required:"patch"`
	Mode  string `json:"mode" default:"auto"`
}

type signedRow struct {
	Doc *signedDocument `json:"doc" db:"doc" quarry:"patch"`
}

// A merge into a typed document writes its object whole where the row
// holds no document, with the patch's defaults, and refuses where that
// whole write leaves out a member the patch requires, as the SQL update
// does: a row that holds no document fails it with the refusal.
func TestComposedPatch_ApplyHoldsAMergeIntoNullToThePatchsRules(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[signedRow](core.NewSchemaGenerator())
	require.NoError(t, err)

	filled, err := patch.ParseMergePatch([]byte(`{"doc":{"title":"t"}}`), schema, nil)
	require.NoError(t, err)
	composed, err := patch.ComposePatch(filled)
	require.NoError(t, err)
	assert.Empty(t, composed.Preconditions())
	write, err := composed.Apply(storedRow(map[string]any{"doc": nil}))
	require.NoError(t, err)
	require.Len(t, write.Values, 1)
	assert.JSONEq(t, `{"title":"t","mode":"auto"}`, write.Values[0].(string))

	partial, err := patch.ParseMergePatch([]byte(`{"doc":{"mode":"m"}}`), schema, nil)
	require.NoError(t, err)
	composed, err = patch.ComposePatch(partial)
	require.NoError(t, err)
	require.Len(t, composed.Preconditions(), 1)
	_, err = composed.Apply(storedRow(map[string]any{"doc": nil}))
	refusal, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, patch.ECodePatchValueInvalid.String(), refusal.Code)
	assert.Equal(t, "/doc", refusal.Path)
	assert.Contains(t, refusal.Message, `the field holds no document, so the merge writes its object whole: member "title" is required on patch`)

	write, err = composed.Apply(storedRow(map[string]any{"doc": `{"title":"s","mode":"x"}`}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"title":"s","mode":"m"}`, write.Values[0].(string), "a stored document is merged into")
}

type titledDocument struct {
	Title string `json:"title,omitempty" required:"patch"`
	Note  string `json:"note,omitempty"`
}

type titledRow struct {
	Doc titledDocument `json:"doc" db:"doc" quarry:"patch"`
}

// A move removes its source, which a member a patch requires refuses.
func TestParse_RefusesAMoveFromAMemberAPatchRequires(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[titledRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	ops := []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove, patch.PatchOpMove}
	require.NoError(t, schema.AddPath("/doc/**", &patch.PathSchema{AllowedOps: ops, DataType: core.FieldTypeAny, SQLColumn: "doc"}))
	parser := patch.NewParser(schema, nil)

	_, err = parser.Parse([]byte(`[{"op":"move","from":"/doc/title","path":"/doc/note"}]`))
	require.ErrorContains(t, err, `the move to '/doc/note' removes it: member "title" is required on patch, so it cannot be removed`)
	_, err = parser.Parse([]byte(`[{"op":"move","from":"/doc/note","path":"/doc/title"}]`))
	require.NoError(t, err)
}
