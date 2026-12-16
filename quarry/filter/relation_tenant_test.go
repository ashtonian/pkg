//go:build unit

package filter_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// widgetWithRelation is a struct fixture for tenant-scoped junction tests.
// Tags is the canonical "virtual filter field" shape: db:"-" excludes the
// field from SELECT/INSERT, json:"-" hides from response bodies, and the
// 5-arg relation tag opts the junction into tenant scoping.
type widgetWithRelation struct {
	ID   string   `db:"id" json:"id" quarry:"filter,sort" sort_default:"asc"`
	Tags []string `db:"-" json:"-" quarry:"filter" filter_ops:"eq,in,nin" relation:"widget_tags,widget_id,tag_id,id,tenant_id"`
}

func TestParseRelationTag_TenantSlot(t *testing.T) {
	cases := []struct {
		name       string
		tag        string
		wantTenant string
		wantErr    bool
	}{
		{"3-arg", "widget_tags,widget_id,tag_id", "", false},
		{"4-arg", "widget_tags,widget_id,tag_id,id", "", false},
		{"5-arg tenant", "widget_tags,widget_id,tag_id,id,tenant_id", "tenant_id", false},
		{"5-arg opt-out", "widget_tags,widget_id,tag_id,id,-", "", false},
		{"6-arg rejected", "widget_tags,widget_id,tag_id,id,subquery,tenant_id", "", true},
		{"identifier injection", "widget_tags; DROP TABLE x,widget_id,tag_id", "", true},
		{"bad tenant identifier", "widget_tags,widget_id,tag_id,id,tenant id", "", true},
		{"empty parts", ",,", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel, err := core.ParseRelationTag(tc.tag)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error parsing %q", tc.tag)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rel.TenantColumn != tc.wantTenant {
				t.Errorf("TenantColumn = %q, want %q", rel.TenantColumn, tc.wantTenant)
			}
		})
	}
}

func TestSubqueryRelation_AppendsTenantPredicate(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := filter.GenerateFilterSchema[widgetWithRelation](g)
	if err != nil {
		t.Fatalf("generate filter schema: %v", err)
	}
	tagsField, ok := schema.Fields["tags"]
	if !ok {
		t.Fatalf("expected tags field; got %v", keys(schema.Fields))
	}
	if tagsField.Relation == nil {
		t.Fatalf("Relation expected, got nil")
	}
	if tagsField.Relation.TenantColumn != "tenant_id" {
		t.Errorf("TenantColumn = %q, want tenant_id", tagsField.Relation.TenantColumn)
	}

	ast := &filter.FilterAST{Root: &filter.FilterNode{
		Field: tagsField,
		Op:    filter.OpIn,
		Value: []any{"t1", "t2"},
	}}

	builder := filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(filter.RelationScope{Tenant: "tenant-A"}))
	res, err := builder.Build(ast)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.Contains(res.Where, `"widget_tags"."tenant_id" =`) {
		t.Errorf("expected tenant predicate inside subquery, got: %q", res.Where)
	}
	hasTenantArg := false
	for _, a := range res.Args {
		s, aOK := a.(string)
		if aOK && s == "tenant-A" {
			hasTenantArg = true
		}
	}
	if !hasTenantArg {
		t.Errorf("tenant value not bound, args=%v", res.Args)
	}
}

// A tenant-scoped junction with no tenant bound fails closed: matching an
// owner through another tenant's junction rows is exactly the leak
//
//	closes. Omitting the predicate takes an explicit opt-out.
func TestRelation_NoTenantBound_FailsClosed(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := filter.GenerateFilterSchema[widgetWithRelation](g)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	ast := &filter.FilterAST{Root: &filter.FilterNode{Field: schema.Fields["tags"], Op: filter.OpIn, Value: []any{"t1"}}}

	_, buildErr := filter.NewSQLBuilder(schema, filter.PostgresDialect{}).Build(ast)
	unexpected := buildErr == nil || !strings.Contains(buildErr.Error(), "tenant-scoped")
	if unexpected {
		t.Fatalf("build without a tenant: buildErr = %v, want tenant-scoped error", buildErr)
	}
	res, err := filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(filter.RelationScope{Unscoped: true})).Build(ast)
	if err != nil {
		t.Fatalf("unscoped build: %v", err)
	}
	if strings.Contains(res.Where, "tenant_id") {
		t.Errorf("unscoped build carried a tenant predicate: %q", res.Where)
	}
}

type widgetGlobalRel struct {
	ID   string   `db:"id" json:"id" quarry:"filter"`
	Tags []string `db:"-" json:"-" quarry:"filter" filter_ops:"eq,in" relation:"system_tags,id,tag_id,id,-"`
}

func TestSubqueryRelation_TenantOptOut(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := filter.GenerateFilterSchema[widgetGlobalRel](g)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	tagsField := schema.Fields["tags"]
	if tagsField.Relation == nil {
		t.Fatalf("relation nil")
	}
	if tagsField.Relation.TenantColumn != "" {
		t.Errorf("opt-out should leave TenantColumn empty, got %q", tagsField.Relation.TenantColumn)
	}

	ast := &filter.FilterAST{Root: &filter.FilterNode{Field: tagsField, Op: filter.OpIn, Value: []any{"a"}}}
	builder := filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(filter.RelationScope{Tenant: "ignored"}))
	res, err := builder.Build(ast)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if strings.Contains(res.Where, "tenant_id") {
		t.Errorf("opt-out junction should never include tenant_id, got: %q", res.Where)
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// tenantKey is a named string type an application keys tenants by.
type tenantKey string

// An empty tenant names none, as BuildBaseConstraints reads it: a missing
// header or claim reads as "", and binding it would match the junction
// rows stored under the empty tenant where every other path fails closed.
// Each statement reading a tenant-scoped relation table, its filter's SQL
// and its includes, refuses it; a tenant is bound.
func TestRelationScope_KeyText(t *testing.T) {
	text := core.TypeInfo{Type: core.FieldTypeString}
	number := core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}
	within := &core.RelationSchema{Kind: core.HasMany, JoinTable: "sites", SourceColumns: []string{"owner_id"}, SourceTypes: []core.TypeInfo{text},
		TargetColumns: []string{"tenant_id", "id"}, TargetTypes: []core.TypeInfo{text, number}, TenantColumn: "tenant_id", TargetKeyTenant: "tenant_id"}
	whole := within.Clone()
	whole.TargetKeyTenant = ""
	for _, tt := range []struct {
		name  string
		rel   *core.RelationSchema
		scope filter.RelationScope
		want  string
	}{
		{"one tenant", within, filter.RelationScope{Tenant: "t1"}, "7"},
		{"each row's tenant", within, filter.RelationScope{RowTenant: "tenant_id"}, `["t1","7"]`},
		{"every tenant", within, filter.RelationScope{Unscoped: true}, `["t1","7"]`},
		{"every tenant, one named", within, filter.RelationScope{Tenant: "t1", Unscoped: true}, `["t1","7"]`},
		{"a relation named whole", whole, filter.RelationScope{Tenant: "t1"}, `["t1","7"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.scope.KeyText(tt.rel, core.Key{"t1", int64(7)})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
	_, err := filter.RelationScope{Tenant: "t1"}.KeyText(within, core.Key{int64(7)})
	require.EqualError(t, err, "filter: relation sites: key of 1 values for 2 target columns")
}

func TestRelationScope_EmptyTenantNamesNone(t *testing.T) {
	schema, err := filter.GenerateFilterSchema[widgetWithRelation](core.NewSchemaGenerator())
	require.NoError(t, err)
	schema.Fields["tags"].RelatedBy = []*filter.FieldSchema{{ExternalName: "id", Table: "widget_with_relations", Column: "id", DataType: core.FieldTypeString}}
	ast := &filter.FilterAST{Root: &filter.FilterNode{Field: schema.Fields["tags"], Op: filter.OpIn, Value: []any{"red"}}}

	for _, tenant := range []any{"", tenantKey("")} {
		t.Run(fmt.Sprintf("%T", tenant), func(t *testing.T) {
			scope := filter.RelationScope{Tenant: tenant}
			_, err := filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(scope)).Build(ast)
			require.ErrorIs(t, err, filter.ErrRelationTenantRequired, "the filter's SQL")
			_, err = filter.BuildIncludeQuery(schema.Fields["tags"], filter.PostgresDialect{}, []core.Key{{"w1"}}, filter.WithIncludeRelationScope(scope))
			require.ErrorIs(t, err, filter.ErrRelationTenantRequired, "an include")
			_, err = filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(filter.RelationScope{Tenant: tenant, RowTenant: "tenant_id"})).Build(ast)
			require.NoError(t, err, "an empty tenant beside a row tenant sets one hold")

			base := filter.BuildBaseConstraints("tenant_id", tenant, "", false)
			assert.Equal(t, []*filter.PolicyConstraint{filter.UnknownConstraint()}, base.Constraints)
		})
	}

	res, err := filter.NewSQLBuilder(schema, filter.PostgresDialect{}, filter.WithRelationScope(filter.RelationScope{Tenant: "A"})).Build(ast)
	require.NoError(t, err)
	assert.Contains(t, res.Where, `"widget_tags"."tenant_id" =`)
	assert.Contains(t, res.Args, "A")
}
