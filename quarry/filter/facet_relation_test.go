//go:build unit

package filter_test

import (
	"strings"
	"testing"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// textKey types a relation column holding a string key.
func textKey() []core.TypeInfo {
	types := []core.TypeInfo{{Type: core.FieldTypeString}}
	return types
}

// facetSchemaWithRelation extends facetSchema with a M2M relation field.
// The relation is tenant-scoped so we can verify the predicate emission.
func facetSchemaWithRelation() *filter.ResourceSchema {
	rs := quarrytest.FacetSchema()
	rs.Fields["tags"] = &filter.FieldSchema{
		ExternalName:     "tags",
		DataType:         core.FieldTypeString,
		AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpIn},
		Facetable:        true,
		FacetSchema:      &filter.FacetSchema{Type: filter.FacetTerms, Limit: 5},
		Relation: &core.RelationSchema{
			JoinTable:     "item_tags",
			SourceColumns: []string{"item_id"},
			TargetColumns: []string{"tag_id"},
			OwnerKey:      []string{"id"},
			TenantColumn:  "tenant_id",
			SourceTypes:   textKey(),
			TargetTypes:   textKey(),
		},
	}
	return rs
}

func TestBuildFacetQuery_RelationFacet_PostgresJoin(t *testing.T) {
	q, err := filter.BuildFacetQuery(
		facetSchemaWithRelation(),
		filter.PostgresDialect{},
		`"items"."tenant_id" = $1`,
		[]any{"t1"},
		[]filter.FacetRequest{
			{Field: "tags"},
		},
		filter.WithFacetRelationScope(filter.RelationScope{Tenant: "t1"}),
	)
	if err != nil {
		t.Fatalf("BuildFacetQuery: %v", err)
	}
	wants := []string{
		"WITH quarry__base AS",
		`"items"."id" AS __owner_pk`,
		`INNER JOIN "item_tags" j ON "j"."item_id" = quarry__base.__owner_pk`,
		`AND "j"."tenant_id" = `,
		`GROUP BY ("j"."tag_id"::text COLLATE pg_c_utf8)`,
		`ORDER BY c DESC, ("j"."tag_id"::text COLLATE pg_c_utf8)::text COLLATE pg_c_utf8 LIMIT 5`,
	}
	for _, sub := range wants {
		if !strings.Contains(q.SQL, sub) {
			t.Errorf("missing %q\nSQL:\n%s", sub, q.SQL)
		}
	}
	// 1 outer-filter arg + 1 tenant arg = 2 args.
	if len(q.Args) != 2 {
		t.Errorf("want 2 args, got %d: %v", len(q.Args), q.Args)
	}
}

// A tenant-scoped relation facet with no tenant bound fails closed; the
// predicate is omitted only on explicit opt-out.
func TestBuildFacetQuery_RelationFacet_NoTenantBound_FailsClosed(t *testing.T) {
	build := func(opts ...filter.BuildFacetQueryOption) (filter.FacetQuery, error) {
		facetQuery, err := filter.BuildFacetQuery(
			facetSchemaWithRelation(),
			filter.PostgresDialect{},
			"items.tenant_id = $1",
			[]any{"t1"},
			[]filter.FacetRequest{{Field: "tags"}},
			opts...,
		)
		return facetQuery, err
	}
	_, err := build()
	unexpected := err == nil || !strings.Contains(err.Error(), "tenant-scoped")
	if unexpected {
		t.Fatalf("err = %v, want tenant-scoped error", err)
	}
	q, err := build(filter.WithFacetRelationScope(filter.RelationScope{Unscoped: true}))
	if err != nil {
		t.Fatalf("unscoped: %v", err)
	}
	if strings.Contains(q.SQL, "j.tenant_id") {
		t.Errorf("unscoped facet carried a tenant predicate: %s", q.SQL)
	}
}

func TestBuildFacetQuery_RelationFacet_MixedWithScalar(t *testing.T) {
	q, err := filter.BuildFacetQuery(
		facetSchemaWithRelation(),
		filter.PostgresDialect{},
		"1=1",
		nil,
		[]filter.FacetRequest{
			{Field: "status"},
			{Field: "tags"},
		},
		filter.WithFacetRelationScope(filter.RelationScope{Tenant: "tenant-A"}),
	)
	if err != nil {
		t.Fatalf("BuildFacetQuery: %v", err)
	}
	// Base CTE projects both the scalar facet column AND the owner PK.
	if !strings.Contains(q.SQL, `"items"."status" AS facet__0`) {
		t.Errorf("scalar projection missing: %s", q.SQL)
	}
	if !strings.Contains(q.SQL, `"items"."id" AS __owner_pk`) {
		t.Errorf("owner PK projection missing: %s", q.SQL)
	}
	// Each facet has its own UNION ALL leg.
	if !strings.Contains(q.SQL, "SELECT 'status' AS facet_field") {
		t.Errorf("status leg missing: %s", q.SQL)
	}
	if !strings.Contains(q.SQL, "SELECT 'tags' AS facet_field") {
		t.Errorf("tags leg missing: %s", q.SQL)
	}
}

func TestBuildFacetQuery_RelationFacet_RejectsRange(t *testing.T) {
	rs := facetSchemaWithRelation()
	rs.Fields["tags"].FacetSchema = &filter.FacetSchema{Type: filter.FacetTypeRange}
	_, err := filter.BuildFacetQuery(
		rs,
		filter.PostgresDialect{},
		"1=1", nil,
		[]filter.FacetRequest{{Field: "tags"}},
	)
	if err == nil {
		t.Fatal("expected error rejecting range facet on relation field")
	}
	msg := err.Error()
	if !strings.Contains(msg, "relation") {
		t.Errorf("error should mention relation, got: %v", err)
	}
}

func TestBuildFacetQuery_RelationFacet_SQLite(t *testing.T) {
	q, err := filter.BuildFacetQuery(
		facetSchemaWithRelation(),
		filter.SQLiteDialect{},
		"1=1", nil,
		[]filter.FacetRequest{{Field: "tags"}},
		filter.WithFacetRelationScope(filter.RelationScope{Tenant: "tenant-A"}),
	)
	if err != nil {
		t.Fatalf("BuildFacetQuery: %v", err)
	}
	// SQLite uses CAST for type coercion rather than ::text.
	if !strings.Contains(q.SQL, `CAST((CAST("j"."tag_id" AS TEXT) COLLATE BINARY) AS TEXT)`) {
		t.Errorf("expected CAST(...AS TEXT) on SQLite, got: %s", q.SQL)
	}
}

// TestCountStarWithoutJoin confirms the common no-relation case keeps the
// cheaper COUNT(*) — the distinct path is scoped to actual row multiplication.
func TestCountStarWithoutJoin(t *testing.T) {
	lq := mustListQuery(t, facetSchemaWithRelation(), nil, filter.PostgresDialect{})
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListWithTotal(filter.TotalExact),
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if !strings.Contains(result.CountSQL, "SELECT COUNT(*)") {
		t.Errorf("expected plain COUNT(*) for a non-relation filter, got %q", result.CountSQL)
	}
}
