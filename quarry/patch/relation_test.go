//go:build unit

package patch_test

import (
	"database/sql"
	"maps"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Smoke test: a struct carrying both `quarry:"patch"` and `relation:"…"`
// is recognized by the schema generator and the path comes back with a
// non-nil Relation, restricted to the relation-verb subset.
type widgetPatch struct {
	ID   string   `db:"id" json:"id" quarry:"patch"`
	Tags []string `db:"-" json:"-" quarry:"patch" relation:"widget_tags,widget_id,tag_id"`
}

func TestGeneratePatchSchema_RelationField(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[widgetPatch](g)
	if err != nil {
		t.Fatalf("generate patch schema: %v", err)
	}
	tagsPath, ok := schema.Path("/tags")
	if !ok {
		t.Fatalf("expected /tags path in schema, got %v", keys(maps.Collect(schema.Paths())))
	}
	if tagsPath.Relation == nil {
		t.Fatalf("expected /tags Relation to be set")
	}
	if tagsPath.Relation.JoinTable != "widget_tags" {
		t.Fatalf("junction = %q, want widget_tags", tagsPath.Relation.JoinTable)
	}
	if tagsPath.SQLColumn != "" {
		t.Fatalf("relation paths should have no SQLColumn, got %q", tagsPath.SQLColumn)
	}
	wantOps := map[patch.PatchOp]bool{patch.PatchOpReplace: true, patch.PatchOpAdd: true, patch.PatchOpRemove: true}
	if len(tagsPath.AllowedOps) != len(wantOps) {
		t.Fatalf("relation allowed ops = %v, want %v", tagsPath.AllowedOps, wantOps)
	}
	for _, op := range tagsPath.AllowedOps {
		if !wantOps[op] {
			t.Errorf("unexpected op %q on relation path", op)
		}
	}
}

func TestBuildPatchSQL_SplitsRelationsFromSetClause(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[widgetPatch](g)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	parser := patch.NewParser(schema, nil)
	parsed, err := parser.ParseOps([]patch.RawPatchOp{
		{Op: "replace", Path: "/id", Value: "w1"},
		{Op: "replace", Path: "/tags", Value: []any{"t1", "t2"}},
		{Op: "add", Path: "/tags", Value: []any{"t3"}},
	})
	if err != nil {
		t.Fatalf("parse ops: %v", err)
	}
	result, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	if err != nil {
		t.Fatalf("build sql: %v", err)
	}
	if !strings.Contains(result.SetClause, `"id" =`) {
		t.Errorf("expected scalar set clause to include id, got %q", result.SetClause)
	}
	if strings.Contains(result.SetClause, "tags") {
		t.Errorf("set clause should not reference relation field, got %q", result.SetClause)
	}
	if len(result.RelationOps) != 2 {
		t.Fatalf("expected 2 relation ops, got %d", len(result.RelationOps))
	}
	if result.RelationOps[0].Verb != patch.RelationVerbReplace {
		t.Errorf("op[0].Verb = %q, want replace", result.RelationOps[0].Verb)
	}
	if result.RelationOps[1].Verb != patch.RelationVerbAdd {
		t.Errorf("op[1].Verb = %q, want add", result.RelationOps[1].Verb)
	}
}

func TestBuildPatchSQL_RelationOnly_EmptySetClause(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[widgetPatch](g)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	parser := patch.NewParser(schema, nil)
	parsed, err := parser.ParseOps([]patch.RawPatchOp{
		{Op: "remove", Path: "/tags", Value: []any{"t1"}},
	})
	if err != nil {
		t.Fatalf("parse ops: %v", err)
	}
	result, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	if err != nil {
		t.Fatalf("build sql: %v", err)
	}
	if result.SetClause != "" {
		t.Errorf("expected empty set clause for relation-only patch, got %q", result.SetClause)
	}
	if result.Empty {
		t.Errorf("Empty should be false when RelationOps has entries")
	}
	if len(result.RelationOps) != 1 || result.RelationOps[0].Verb != patch.RelationVerbRemove {
		t.Errorf("expected single remove op, got %+v", result.RelationOps)
	}
}

func TestBuildPatchSQL_Relation_RejectsMoveCopyTest(t *testing.T) {
	g := core.NewSchemaGenerator()
	schema, err := patch.GeneratePatchSchema[widgetPatch](g)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	parser := patch.NewParser(schema, nil)
	for _, badOp := range []string{"move", "copy", "test"} {
		_, err := parser.ParseOps([]patch.RawPatchOp{
			{Op: badOp, Path: "/tags", Value: []any{"t1"}, From: "/id"},
		})
		if err == nil {
			t.Errorf("op %q on relation should be rejected at parse time", badOp)
		}
	}
}

// A relation operation is decided when it parses: its value is a list of
// keys, none null; null replaces with the empty set, as [] does; an add or
// remove names at least one key. Whatever the parser accepts compiles and
// renders.
func TestRelationValuesAreDecidedAtParse(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[widgetPatch](core.NewSchemaGenerator())
	if err != nil {
		t.Fatal(err)
	}
	parser := patch.NewParser(schema, nil)
	parse := func(body string) (*patch.ParsedPatch, error) {
		if body[0] == '{' {
			mergePatch, parseMergePatchErr := patch.ParseMergePatch([]byte(body), schema, nil)
			return mergePatch, parseMergePatchErr
		}
		parsedPatch, parseErr := parser.Parse([]byte(body))
		return parsedPatch, parseErr
	}
	for _, tc := range []struct {
		body string
		code string // "" when accepted
		verb patch.RelationVerb
		keys []any
	}{
		{`{"tags":["a","b"]}`, "", patch.RelationVerbReplace, []any{"a", "b"}},
		{`{"tags":[]}`, "", patch.RelationVerbReplace, []any{}},
		{`{"tags":null}`, "", patch.RelationVerbReplace, []any{}},
		{`[{"op":"replace","path":"/tags","value":null}]`, "", patch.RelationVerbReplace, []any{}},
		{`[{"op":"add","path":"/tags","value":["a"]}]`, "", patch.RelationVerbAdd, []any{"a"}},
		{`[{"op":"remove","path":"/tags","value":["a"]}]`, "", patch.RelationVerbRemove, []any{"a"}},
		{`{"tags":["a",null]}`, "E2118", "", nil},
		{`[{"op":"add","path":"/tags","value":["a",null]}]`, "E2118", "", nil},
		{`[{"op":"remove","path":"/tags"}]`, "E2118", "", nil},
		{`[{"op":"remove","path":"/tags","value":[]}]`, "E2118", "", nil},
		{`[{"op":"add","path":"/tags","value":[]}]`, "E2118", "", nil},
		{`[{"op":"add","path":"/tags","value":null}]`, "E2118", "", nil},
		{`{"tags":"t1"}`, "E2077", "", nil},
		{`{"tags":[1]}`, "E2077", "", nil},
	} {
		parsed, err := parse(tc.body)
		if tc.code != "" {
			requireCode(t, err, tc.code)
			continue
		}
		if !assert.NoError(t, err, tc.body) {
			continue
		}
		sql, err := patch.BuildPatchSQL(parsed, filter.SQLiteDialect{})
		if !assert.NoError(t, err, tc.body) || !assert.Len(t, sql.RelationOps, 1, tc.body) {
			continue
		}
		op := sql.RelationOps[0]
		assert.Equal(t, tc.verb, op.Verb, tc.body)
		assert.Equal(t, tc.keys, op.Values, tc.body)
		_, err = patch.RenderRelationOp(op, filter.SQLiteDialect{}, []core.Key{{"w1"}}, patch.RenderRelationOpOptions{})
		assert.NoError(t, err, tc.body)
	}
	tags, _ := schema.Path("/tags")
	assert.True(t, tags.Nullable(), "the schema document's nullable: null parses, as the clear")
}

// A relation's keys are never null, so a membership of a nullable type is
// refused when its path is built.
func TestRelationRefusesNullableKeys(t *testing.T) {
	type nullableKeys struct {
		ID    string    `db:"id" json:"id"`
		PTags []*string `db:"-" json:"ptags" quarry:"patch" relation:"widget_ptags,widget_id,tag_id"`
	}
	_, err := patch.GeneratePatchSchema[nullableKeys](core.NewSchemaGenerator())
	require.ErrorContains(t, err, "never null")
	_, err = patch.RelationPath(&core.RelationSchema{JoinTable: "j", SourceColumns: []string{"s"}, TargetColumns: []string{"t"}}, patch.RelationKey{Type: reflect.TypeFor[*string]()})
	require.ErrorContains(t, err, "never null")
	_, err = patch.RelationPath(&core.RelationSchema{JoinTable: "j", SourceColumns: []string{"s"}, TargetColumns: []string{"t"}}, patch.RelationKey{Type: reflect.TypeFor[sql.NullString]()})
	require.ErrorContains(t, err, "never null", "an sql.Null key holds NULL as a pointer does")
	path, err := patch.RelationPath(&core.RelationSchema{JoinTable: "j", SourceColumns: []string{"s"}, TargetColumns: []string{"t"}}, patch.RelationKey{Type: reflect.TypeFor[string]()})
	require.NoError(t, err)
	assert.NotNil(t, path)
}

func TestRenderRelationOp_Replace_Clear(t *testing.T) {
	rel := &core.RelationSchema{
		JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}},
	}
	op := patch.RelationPatchOp{
		Field: "tags", Schema: rel, Verb: patch.RelationVerbReplace, Values: nil,
	}
	stmts, err := patch.RenderRelationOp(op, filter.PostgresDialect{}, []core.Key{{"w1"}}, patch.RenderRelationOpOptions{})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("clear should emit one DELETE, got %d stmts", len(stmts))
	}
	if !strings.HasPrefix(stmts[0].SQL, `DELETE FROM "widget_tags"`) {
		t.Errorf("expected DELETE prefix, got %q", stmts[0].SQL)
	}
	if strings.Contains(stmts[0].SQL, "tag_id") {
		t.Errorf("clear-DELETE should not filter by tag_id, got %q", stmts[0].SQL)
	}
}

// RenderRelationOp refuses what it cannot render rather than trusting the
// operation: a tenant-scoped pair table without a tenant fails closed.
func TestRenderRelationOp_RefusesWhatItCannotRender(t *testing.T) {
	rel := &core.RelationSchema{JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"}, SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}}}
	scoped := &core.RelationSchema{JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"}, TenantColumn: "tenant_id", SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}}}
	for name, op := range map[string]patch.RelationPatchOp{
		"remove with no values":      {Field: "tags", Schema: rel, Verb: patch.RelationVerbRemove},
		"add with no values":         {Field: "tags", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{}},
		"a null value":               {Field: "tags", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{"t1", nil}},
		"values of two types":        {Field: "tags", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{"t1", 2}},
		"an unknown verb":            {Field: "tags", Schema: rel, Verb: "merge", Values: []any{"t1"}},
		"a tenant-scoped pair table": {Field: "tags", Schema: scoped, Verb: patch.RelationVerbAdd, Values: []any{"t1"}},
		"a value that is not a key":  {Field: "tags", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{map[string]any{}}},
	} {
		for _, d := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
			_, err := patch.RenderRelationOp(op, d, []core.Key{{"w1"}}, patch.RenderRelationOpOptions{})
			assert.Error(t, err, "%s on %s", name, d.Name())
		}
	}
}

// A pair table that names its tenant column in the owner's key is written
// only when that is known to be the owner's tenant column.
func TestRenderRelationOp_RefusesAPairColumnOfTwoValues(t *testing.T) {
	text := core.TypeInfo{Type: core.FieldTypeString}
	rel := &core.RelationSchema{JoinTable: "site_labels", SourceColumns: []string{"tenant_id", "site_id"}, OwnerKey: []string{"tenant_id", "id"}, TargetColumns: []string{"label"},
		TenantColumn: "tenant_id", SourceTypes: []core.TypeInfo{text, text}, TargetTypes: []core.TypeInfo{text}}
	op := patch.RelationPatchOp{Field: "labels", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{"new"}}
	owners := []core.Key{{"t1", "s"}}
	_, err := patch.RenderRelationOp(op, filter.SQLiteDialect{}, owners, patch.RenderRelationOpOptions{TenantValue: "t1", Owner: patch.RelationOwner{Tenant: "tenant_id"}})
	require.NoError(t, err)
	_, err = patch.RenderRelationOp(op, filter.SQLiteDialect{}, owners, patch.RenderRelationOpOptions{TenantValue: "t1"})
	require.EqualError(t, err, "relation labels: pair table site_labels holds both its tenant and the owner's tenant_id in tenant_id, which may differ: give each a column")
}

// Values that name a target within the tenant are completed with it, and
// refused without one, whatever else the options leave unscoped.
func TestRenderRelationOp_CompletesKeysWithinTheTenant(t *testing.T) {
	text := core.TypeInfo{Type: core.FieldTypeString}
	rel := &core.RelationSchema{JoinTable: "site_tags", SourceColumns: []string{"site_id"}, TargetColumns: []string{"tag_tenant", "tag_id"},
		TargetTable: "tags", TargetKeys: []string{"tenant_id", "id"}, TargetTenant: "tenant_id", TargetKeyTenant: "tag_tenant",
		SourceTypes: []core.TypeInfo{text}, TargetTypes: []core.TypeInfo{text, text}}
	opts := patch.RenderRelationOpOptions{Owner: patch.RelationOwner{Table: "sites", Key: []string{"id"}},
		TargetVisible: func(string, func(any) string) (string, error) { return "", nil }}
	op := patch.RelationPatchOp{Field: "tags", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{"red"}}
	for _, unscoped := range []bool{false, true} {
		refused := opts
		refused.Unscoped = unscoped
		_, err := patch.RenderRelationOp(op, filter.SQLiteDialect{}, []core.Key{{"s"}}, refused)
		require.EqualError(t, err, "relation tags: its keys name a row within the tenant site_tags.tag_tenant holds: set TenantValue")
	}
	opts.TenantValue = "t1"
	stmts, err := patch.RenderRelationOp(op, filter.SQLiteDialect{}, []core.Key{{"s"}}, opts)
	require.NoError(t, err)
	require.Len(t, stmts, 1)
	assert.Contains(t, stmts[0].Args, any(`[["t1","red"]]`))
	op.Values = []any{core.Key{"t1", "red"}}
	_, err = patch.RenderRelationOp(op, filter.SQLiteDialect{}, []core.Key{{"s"}}, opts)
	require.Error(t, err, "a whole key")
}

// A target key above int64's range is one no store holds: the renderer
// refuses it whatever the verb, and in the pairs a create writes, before
// any dialect binds it.
func TestRenderRelationOp_RefusesKeysBeyondStorage(t *testing.T) {
	rel := &core.RelationSchema{JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{core.TypeOf(reflect.TypeFor[uint64]())}}
	beyond := uint64(math.MaxInt64) + 1
	dialects := []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}}
	for _, verb := range []patch.RelationVerb{patch.RelationVerbReplace, patch.RelationVerbAdd, patch.RelationVerbRemove} {
		op := patch.RelationPatchOp{Field: "tags", Schema: rel, Verb: verb, Values: []any{uint64(2), beyond}}
		for _, d := range dialects {
			t.Run(string(verb)+" on "+d.Name(), func(t *testing.T) {
				_, err := patch.RenderRelationOp(op, d, []core.Key{{"w1"}}, patch.RenderRelationOpOptions{})
				require.ErrorIs(t, err, core.ErrIntegerBeyondStorage)
			})
		}
	}
	pairs := patch.RelationPairs{Field: "tags", Schema: rel, Owners: []core.Key{{"w1"}}, Targets: [][]any{{beyond}}}
	for _, d := range dialects {
		t.Run("a create's pairs on "+d.Name(), func(t *testing.T) {
			_, err := patch.RenderRelationPairs(pairs, d, patch.RenderRelationOpOptions{})
			require.ErrorIs(t, err, core.ErrIntegerBeyondStorage)
		})
	}
}

func TestRenderRelationOp_NoOwners(t *testing.T) {
	rel := &core.RelationSchema{
		JoinTable: "widget_tags", SourceColumns: []string{"widget_id"}, TargetColumns: []string{"tag_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}},
	}
	op := patch.RelationPatchOp{
		Field: "tags", Schema: rel, Verb: patch.RelationVerbReplace, Values: []any{"t1"},
	}
	stmts, err := patch.RenderRelationOp(op, filter.PostgresDialect{}, nil, patch.RenderRelationOpOptions{})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(stmts) != 0 {
		t.Errorf("zero owner PKs should produce zero stmts, got %d", len(stmts))
	}
}

func TestRenderRelationOp_TenantOptOut(t *testing.T) {
	// Schema has TenantColumn empty; opts pass a tenant value but it must be ignored.
	rel := &core.RelationSchema{
		JoinTable: "system_tags", SourceColumns: []string{"tag_id"}, TargetColumns: []string{"alias_id"},
		SourceTypes: []core.TypeInfo{{Type: core.FieldTypeString}}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}},
	}
	op := patch.RelationPatchOp{
		Field: "aliases", Schema: rel, Verb: patch.RelationVerbAdd, Values: []any{"a1"},
	}
	stmts, err := patch.RenderRelationOp(op, filter.PostgresDialect{}, []core.Key{{"t1"}}, patch.RenderRelationOpOptions{TenantValue: "ignored"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, a := range stmts[0].Args {
		s, ok := a.(string)
		if ok && s == "ignored" {
			t.Errorf("tenant value bound despite empty TenantColumn: %q", stmts[0].SQL)
		}
	}
	if strings.Contains(stmts[0].SQL, "tenant") {
		t.Errorf("global junction SQL should not mention tenant: %q", stmts[0].SQL)
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A relation operation names at most MaxRelationValues keys, repeats counted
// once: one more is E2119 (422) from either parser, with the count and the
// limit in Details, before any SQL exists.
func TestRelationValueLimit(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[widgetPatch](core.NewSchemaGenerator())
	if err != nil {
		t.Fatal(err)
	}
	schema.MaxRelationValues = 3
	keys := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `"t` + string(rune('a'+i)) + `"`
		}
		s := "[" + strings.Join(parts, ",") + "]"
		return s
	}
	for _, body := range []string{`{"tags":` + keys(4) + `}`, `[{"op":"add","path":"/tags","value":` + keys(4) + `}]`} {
		var err error
		if body[0] == '{' {
			_, err = patch.ParseMergePatch([]byte(body), schema, nil)
		} else {
			_, err = patch.NewParser(schema, nil).Parse([]byte(body))
		}
		var pe *core.Error
		if assert.ErrorAs(t, err, &pe, body) {
			assert.Equal(t, patch.ECodeRelationPatchTooLarge.String(), pe.Code)
			assert.Equal(t, map[string]any{core.DetailField: "tags", patch.DetailValueCount: 4, patch.DetailValueLimit: 3}, pe.Details)
		}
	}

	parsed, err := patch.ParseMergePatch([]byte(`{"tags":["ta","tb","ta","tc","tb"]}`), schema, nil)
	if err != nil {
		t.Fatalf("repeated keys within the limit: %v", err)
	}
	assert.Equal(t, []any{"ta", "tb", "tc"}, parsed.Operations[0].Value, "each key once, in the order first named")
	sqlPatch, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	if err != nil {
		t.Fatal(err)
	}
	stmts, err := patch.RenderRelationOp(sqlPatch.RelationOps[0], filter.PostgresDialect{}, []core.Key{{"w1"}}, patch.RenderRelationOpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, `{ta,tb,tc}`, stmts[0].Args[1], "the replace's keys bind once")
}
