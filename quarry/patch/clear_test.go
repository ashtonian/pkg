//go:build unit

package patch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// clearRow has a nullable field a patch may set but never clear (Memo), a
// nullable field it may clear (Note), and a document (Attrs).
type clearRow struct {
	Memo  *string        `json:"memo"  db:"memo"  quarry:"patch" patch_ops:"replace,add"`
	Note  *string        `json:"note"  db:"note"  quarry:"patch"`
	Attrs map[string]any `json:"attrs" db:"attrs" quarry:"patch" patch_ops:"replace,add"`
}

// Clearing a field's stored value takes remove by every spelling: a
// remove, a merge patch's null, and a JSON Patch replace or add of null at
// the field. A document member's null is a JSON value within the
// document, and a create body's null clears nothing stored.
func TestParse_ClearingTakesRemove(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[clearRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	memo, ok := schema.Path("/memo")
	require.True(t, ok)
	require.Equal(t, []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpAdd}, memo.AllowedOps)
	// Attrs' members, JSON values within it, take no remove either.
	require.NoError(t, schema.AddPath("/attrs/**", &patch.PathSchema{
		AllowedOps: []patch.PatchOp{patch.PatchOpReplace, patch.PatchOpAdd},
		DataType:   core.FieldTypeAny, SQLColumn: "attrs",
	}))

	parsers := map[string]func(body string) error{
		"JSON Patch": func(body string) error {
			_, err := patch.NewParser(schema, nil).Parse([]byte(body))
			return err
		},
		"merge patch": func(body string) error {
			_, err := patch.ParseMergePatch([]byte(body), schema, nil)
			return err
		},
		"replace members": func(member string) error {
			ops := []patch.RawPatchOp{{Op: string(patch.PatchOpReplace), Path: "/" + member, HasValue: true}}
			_, err := patch.NewParser(schema, nil).ParseMembers(ops)
			return err
		},
		"create members": func(body string) error {
			raw := map[string]any{}
			require.NoError(t, core.DefaultConfig().GetCodec().Decode([]byte(body), &raw))
			_, err := patch.ParseMergeMembers(raw, schema, nil)
			return err
		},
	}
	for _, tt := range []struct {
		name, parser, body string
		refused            bool
	}{
		{"a replace of null", "JSON Patch", `[{"op":"replace","path":"/memo","value":null}]`, true},
		{"an add of null", "JSON Patch", `[{"op":"add","path":"/memo","value":null}]`, true},
		{"a merge null", "merge patch", `{"memo":null}`, true},
		{"a replace body's null", "replace members", "memo", true},
		{"a value", "JSON Patch", `[{"op":"replace","path":"/memo","value":"m"}]`, false},
		{"a null where remove is allowed", "JSON Patch", `[{"op":"replace","path":"/note","value":null}]`, false},
		{"a document member's null", "JSON Patch", `[{"op":"replace","path":"/attrs/a","value":null}]`, false},
		{"a create body's null", "create members", `{"memo":null}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := parsers[tt.parser](tt.body)
			if !tt.refused {
				require.NoError(t, err)
				return
			}
			requireCode(t, err, patch.ECodeOpNotAllowed.String())
			assert.Contains(t, err.Error(), "remove", "the refusal says why")
		})
	}
}

// RefusesClear is the judgment a body written whole over a stored row
// holds a member's null to: a null, a typed nil pointer included, of a
// field whose operations allow no remove.
func TestPathSchema_RefusesClear(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[clearRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	memo, ok := schema.Path("/memo")
	require.True(t, ok)
	note, ok := schema.Path("/note")
	require.True(t, ok)
	var typedNil *string
	assert.True(t, memo.RefusesClear(nil))
	assert.True(t, memo.RefusesClear(typedNil))
	assert.False(t, memo.RefusesClear("m"))
	assert.False(t, note.RefusesClear(nil))
}
