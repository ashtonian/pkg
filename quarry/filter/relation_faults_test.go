//go:build unit

package filter_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

type faultWidget struct {
	ID   string   `db:"id" json:"id" quarry:"filter"`
	Tags []string `db:"-" json:"-" quarry:"filter,include" filter_ops:"eq,in,nin" relation:"widget_tags,widget_id,tag_id,id,tenant_id" indexed:"true"`
}

// What the server declares or wires so that a relation cannot be evaluated
// — a relation given to Evaluate, which only SQL evaluates, a relation
// without its target, a tenant-scoped relation table read without a tenant
// — is the server's fault: an error matching its sentinel, never a
// *core.Error a client would be answered with. The request is valid in
// every case.
func TestRelation_ServerFaultsAreSentinels(t *testing.T) {
	schema, err := filter.GenerateFilterSchema[faultWidget](core.NewSchemaGenerator())
	require.NoError(t, err)
	// The owner's key, which a resource supplies (quarry.New).
	owner := []*filter.FieldSchema{{ExternalName: "id", Table: "fault_widgets", Column: "id", DataType: core.FieldTypeString}}
	schema.Fields["tags"].RelatedBy = owner
	parse := func(t *testing.T, s *filter.ResourceSchema, f string) *filter.FilterAST {
		t.Helper()
		ast, err := filter.NewFilterParser(s, nil).Parse(f)
		require.NoError(t, err, "the request is valid")
		return ast
	}
	untargeted := schema.Clone()
	untargeted.Fields["tags"].AllowedOperators = append(untargeted.Fields["tags"].AllowedOperators, filter.OpSome)

	for _, tc := range []struct {
		name     string
		err      func(t *testing.T) error
		sentinel error
	}{
		{"a relation given to Evaluate", func(t *testing.T) error {
			_, err := filter.Evaluate(parse(t, schema, `{"tags":"red"}`).Root, filter.ColumnRow(func(filter.ColumnRef) (any, bool) { return nil, true }))
			return err
		}, filter.ErrRelationUnresolvable},
		{"a relation without a target resource", func(t *testing.T) error {
			_, err := filter.NewFilterParser(untargeted, nil).Parse(`{"tags":{"$some":{}}}`)
			return err
		}, filter.ErrRelationUnresolvable},
		{"a tenant-scoped relation table built without a tenant", func(t *testing.T) error {
			_, err := filter.NewSQLBuilder(schema, filter.PostgresDialect{}).Build(parse(t, schema, `{"tags":"red"}`))
			return err
		}, filter.ErrRelationTenantRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err(t)
			require.ErrorIs(t, err, tc.sentinel)
			_, isCodedError := errors.AsType[*core.Error](err)
			assert.False(t, isCodedError, "%v", err)
		})
	}
}
