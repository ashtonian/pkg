//go:build unit

package patch_test

import (
	"encoding/json"
	"testing"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/stretchr/testify/require"
)

func TestHiddenRelationDeclaredPatchName(t *testing.T) {
	type row struct {
		ID     string   `json:"-" db:"id"`
		TagIDs []string `json:"-" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_tags,row_id,tag_id"`
	}
	g := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[row](g)
	require.NoError(t, err)
	require.NotNil(t, pathOf(schema, "/tag_ids"))
	require.Nil(t, pathOf(schema, "/tag_i_ds"))
	require.NotNil(t, pathOf(schema, "/tag_ids").Relation)
	parser := patch.NewParser(schema, nil)
	parsed, err := parser.Parse([]byte(`[{"op":"replace","path":"/tag_ids","value":["a"]}]`))
	require.NoError(t, err)
	sql, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	require.NoError(t, err)
	require.Empty(t, sql.SetClause)
	require.Len(t, sql.RelationOps, 1)
	require.Equal(t, "tag_ids", sql.RelationOps[0].Field)
	_, err = parser.Parse([]byte(`[{"op":"replace","path":"/tag_i_ds","value":["a"]}]`))
	require.Error(t, err)
	encoded, err := json.Marshal(row{TagIDs: []string{"a"}})
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(encoded))
	server, err := patch.GenerateServerPatchSchema[row](g)
	require.NoError(t, err)
	require.NotNil(t, pathOf(server, "/tag_ids"))
}

func TestRelationPatchNameUsesVisibleTagFirst(t *testing.T) {
	type row struct {
		ID     string   `json:"-" db:"id"`
		TagIDs []string `json:"visible_tags" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_tags,row_id,tag_id"`
		Name   string   `json:"name" quarry:"patch" relation_name:"ignored"`
	}
	schema, err := patch.GeneratePatchSchema[row](core.NewSchemaGenerator())
	require.NoError(t, err)
	require.NotNil(t, pathOf(schema, "/visible_tags"))
	require.NotNil(t, pathOf(schema, "/name"))
	require.Nil(t, pathOf(schema, "/tag_ids"))
	require.Nil(t, pathOf(schema, "/ignored"))
}

func TestDuplicatePatchNamesFailConstruction(t *testing.T) {
	g := core.NewSchemaGenerator()
	type relationFirst struct {
		ID     string   `json:"-" db:"id"`
		TagIDs []string `json:"-" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_tags,row_id,tag_id"`
		Scalar string   `json:"tag_ids" quarry:"patch"`
	}
	type scalarFirst struct {
		ID     string   `json:"-" db:"id"`
		Scalar string   `json:"tag_ids" quarry:"patch"`
		TagIDs []string `json:"-" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_tags,row_id,tag_id"`
	}
	type relations struct {
		ID       string   `json:"-" db:"id"`
		TagIDs   []string `json:"-" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_tags,row_id,tag_id"`
		OtherIDs []string `json:"-" db:"-" quarry:"patch" relation_name:"tag_ids" relation:"row_others,row_id,other_id"`
	}
	type scalars struct {
		First  string `api:"name" quarry:"patch"`
		Second string `api:"name" quarry:"patch"`
	}
	for name, generate := range map[string]func() (*patch.PatchSchema, error){
		"relation_first": func() (*patch.PatchSchema, error) {
			patchSchema, err := patch.GeneratePatchSchema[relationFirst](g)
			return patchSchema, err
		},
		"scalar_first": func() (*patch.PatchSchema, error) {
			patchSchema, err := patch.GeneratePatchSchema[scalarFirst](g)
			return patchSchema, err
		},
		"relations": func() (*patch.PatchSchema, error) {
			patchSchema, err := patch.GeneratePatchSchema[relations](g)
			return patchSchema, err
		},
		"scalars": func() (*patch.PatchSchema, error) {
			patchSchema, err := patch.GeneratePatchSchema[scalars](core.NewSchemaGenerator(core.WithFieldNameTag("api")))
			return patchSchema, err
		},
	} {
		want := "duplicate patch path"
		if name == "scalars" {
			want = `both named "name"` // two fields with one name fail the field walk
		}
		t.Run(name, func(t *testing.T) { _, err := generate(); require.ErrorContains(t, err, want) })
	}
	type serverCollision struct {
		Scalar string `json:"name" quarry:"patch"`
		Secret string `json:"-" db:"name" quarry:"server"`
	}
	_, err := patch.GenerateServerPatchSchema[serverCollision](g)
	require.ErrorContains(t, err, "duplicate patch path")
}
