//go:build unit

package filter_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// TestJSONDefaultOpsAndNinSymmetry verifies a bare
// quarry:"filter" JSON field is filterable with a portable op set, and every
// type that admits $in also admits $nin.
func TestJSONDefaultOpsAndNinSymmetry(t *testing.T) {
	type Doc struct {
		Meta  map[string]any `json:"meta"  quarry:"filter"`
		Name  string         `json:"name"  quarry:"filter"`
		Count int            `json:"count" quarry:"filter"`
	}
	schema, err := filter.GenerateFilterSchema[Doc](core.NewSchemaGenerator())
	if err != nil {
		t.Fatalf("GenerateFilterSchema: %v", err)
	}

	meta := schema.Fields["meta"]
	if meta == nil {
		t.Fatal("expected meta field in schema")
	}
	// A document field is filterable by default, containment included,
	// which every backend answers alike.
	for _, want := range []filter.FilterOperator{filter.OpEq, filter.OpNe, filter.OpContains, filter.OpExists, filter.OpNull} {
		if !slices.Contains(meta.AllowedOperators, want) {
			t.Errorf("JSON field missing default op %v; got %v", want, meta.AllowedOperators)
		}
	}

	// $in / $nin symmetry.
	for _, name := range []string{"name", "count"} {
		f := schema.Fields[name]
		if f == nil {
			t.Fatalf("expected %s field", name)
		}
		if slices.Contains(f.AllowedOperators, filter.OpIn) && !slices.Contains(f.AllowedOperators, filter.OpNin) {
			t.Errorf("%s allows $in but not $nin: %v", name, f.AllowedOperators)
		}
	}
}

// A programmatic AST bypasses parse-time validation; a box with swapped
// corners is rejected at build rather than reordered — reordering longitudes
// would turn an antimeridian-crossing intent into its complement.
func TestGeo_ProgrammaticInvalidBoxRejected(t *testing.T) {
	schema := &filter.ResourceSchema{
		Name: "sites",
		Fields: map[string]*filter.FieldSchema{
			"location": {
				ExternalName: "location", Table: "sites", Column: "location", DataType: core.FieldTypeGeo,
				AllowedOperators: []filter.FilterOperator{filter.OpWithin},
				GeoConfig: &filter.GeoFieldConfig{
					StorageType: filter.GeoStorageJSONB, SRID: 4326, LatKey: "lat", LonKey: "lon",
				},
			},
		},
	}
	inverted := &filter.FilterAST{Root: &filter.FilterNode{
		Field: schema.Fields["location"], Op: filter.OpWithin,
		Value: &filter.GeoBoundingBox{
			TopLeft:     filter.GeoPoint{Lat: 40.7, Lon: -73.9},
			BottomRight: filter.GeoPoint{Lat: 40.8, Lon: -74.1},
		},
	}}
	for _, d := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
		_, err := filter.NewSQLBuilder(schema, d).Build(inverted)
		var pe *core.ParseError
		unexpected := !errors.As(err, &pe) || pe.Code != filter.ECodeInvalidGeoCoords.String()
		if unexpected {
			t.Errorf("%s: err = %v, want %s", d.Name(), err, filter.ECodeInvalidGeoCoords.String())
		}
	}
}

// TestDeterministicSQLText: map iteration in parseNode /
// parseOperatorObject produced unstable SQL text across runs
// (pg_stat_statements bloat, flaky snapshots). 50 parses of the same filter
// must build byte-identical SQL.
func TestDeterministicSQLText(t *testing.T) {
	schema := testSchema()
	input := `{"status": "active", "name": {"$like": "%x%"}, "count": {"$gte": 1, "$lte": 10}}`

	cfg := core.DefaultConfig()
	cfg.MaxCost = 1000

	var first string
	for i := range 50 {
		p := filter.NewFilterParser(schema, cfg)
		ast, err := p.Parse(input)
		if err != nil {
			t.Fatal(err)
		}
		res, err := filter.NewSQLBuilder(schema, filter.PostgresDialect{}).Build(ast)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = res.Where
			continue
		}
		if res.Where != first {
			t.Fatalf("iteration %d: SQL text diverged:\n  %s\nvs\n  %s", i, res.Where, first)
		}
	}
}

// TestRepeatedQueryParamsBecomeIn: ?tag=a&tag=b silently dropped b.
func TestRepeatedQueryParamsBecomeIn(t *testing.T) {
	p := queryParams(t, testSchema())
	ast, err := p.Parse(url.Values{"status": {"active", "inactive"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{}).Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Args, []any{`{active,inactive}`}) {
		t.Fatalf("args = %#v; want both values bound as one set", res.Args)
	}
	if res.Where != `"items"."status" = ANY($1)` {
		t.Errorf("WHERE %q; want = ANY over the set", res.Where)
	}
}

// TestFieldNamedLikeSuffixNotSplit: the suffix grammar collided with
// real fields named *_like / *_gt etc.
func TestFieldNamedLikeSuffixNotSplit(t *testing.T) {
	schema := &filter.ResourceSchema{
		Name: "items",
		Fields: map[string]*filter.FieldSchema{
			"email_like": {
				ExternalName: "email_like", Table: "items", Column: "email_like", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq},
			},
		},
	}
	p := queryParams(t, schema)
	ast, err := p.Parse(url.Values{"email_like": {"x@y.z"}})
	if err != nil {
		t.Fatalf("exact field name split as suffix: %v", err)
	}
	if ast.Root == nil {
		t.Fatal("no condition produced")
	}
	if ast.Root.Op != filter.OpEq {
		t.Errorf("op = %s; want eq (exact field match takes precedence over _like suffix)", ast.Root.Op)
	}
}

// An empty WHERE fragment is no condition: the search stands alone and its
// placeholders follow the arguments before it.
func TestAndSearch_AnEmptyFragmentIsNoCondition(t *testing.T) {
	schema := &filter.SearchSchema{Fields: []filter.SearchField{{Name: "name", Table: "items", Column: "name"}}}
	for _, where := range []string{"", "  "} {
		got, args, err := filter.AndSearch(schema, filter.SQLiteDialect{}, where, nil, 2, "x")
		require.NoError(t, err)
		assert.NotContains(t, got, "()", "fragment %q", where)
		assert.Contains(t, got, "?3", "the search's placeholder follows the offset")
		assert.Len(t, args, 1)
	}
	got, _, err := filter.AndSearch(schema, filter.SQLiteDialect{}, "a = 1 OR b = 2", nil, 0, "x")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(got, "((a = 1 OR b = 2) AND "), got)
}

// Substring search compiles per dialect: SQLite finds the query, folded in
// Go, in each field folded by quarry_fold, whose instr has no
// metacharacters; PostgreSQL and CockroachDB ILIKE the query escaped, so
// "50%_x" matches its own text and never a wildcard.
func TestSubstringSearch_CompilesPerDialect(t *testing.T) {
	schema := &filter.SearchSchema{
		Fields: []filter.SearchField{{Name: "name", Table: "items", Column: "name"}, {Name: "sku", Table: "items", Column: "sku"}},
	}
	tests := []struct {
		name    string
		dialect filter.Dialect
		where   string
		arg     string
	}{
		{
			name: "SQLite", dialect: filter.SQLiteDialect{},
			where: `((TRUE) AND (instr(quarry_fold("items"."name"), ?1) > 0 OR instr(quarry_fold("items"."sku"), ?2) > 0))`,
			arg:   "50%_x é",
		},
		{
			name: "PostgreSQL", dialect: filter.PostgresDialect{},
			where: `((TRUE) AND ("items"."name" ILIKE $1 ESCAPE '\' OR "items"."sku" ILIKE $2 ESCAPE '\'))`,
			arg:   `%50\%\_X É%`,
		},
		{
			name: "CockroachDB", dialect: filter.CockroachDialect{},
			where: `((TRUE) AND (lower(("items"."name")::STRING) LIKE $1 ESCAPE '\' OR lower(("items"."sku")::STRING) LIKE $2 ESCAPE '\'))`,
			arg:   `%50\%\_x é%`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			where, args, err := filter.AndSearch(schema, tt.dialect, "TRUE", nil, 0, "50%_X É")
			require.NoError(t, err)
			assert.Equal(t, tt.where, where)
			assert.Equal(t, []any{tt.arg, tt.arg}, args)
		})
	}
}

// SQLite has no stemmed full-text search: a schema with a Language is
// refused rather than searched by substring.
func TestLanguageSearch_SQLiteRefusesIt(t *testing.T) {
	schema := &filter.SearchSchema{
		Fields:   []filter.SearchField{{Name: "name", Table: "items", Column: "name"}},
		Language: "english",
	}
	_, _, err := filter.AndSearch(schema, filter.SQLiteDialect{}, "TRUE", nil, 0, "drills")
	require.ErrorIs(t, err, filter.ErrUnsupportedDialect)
	assert.False(t, filter.SearchesLanguage(filter.SQLiteDialect{}))
	assert.True(t, filter.SearchesLanguage(filter.PostgresDialect{}))
	assert.True(t, filter.SearchesLanguage(filter.CockroachDialect{}))
}

// TestSearchSchemaPtrTimeDetection: the search generator didn't
// pointer-strip for time detection (the filter generator does) — a
// *time.Time search field reached the ColumnMapper with kind "ptr" instead
// of FieldTypeTimestamp.
func TestSearchSchemaPtrTimeDetection(t *testing.T) {
	type withTime struct {
		SeenAt time.Time `json:"seen_at" quarry:"search"`
	}
	type withPtrTime struct {
		SeenAt *time.Time `json:"seen_at" quarry:"search"`
	}
	rec := &recordingMapper{}
	gen := core.NewSchemaGenerator(core.WithColumnMapper(rec))
	_, err := filter.GenerateSearchSchema[withTime](gen)
	if err != nil {
		t.Fatal(err)
	}
	_, err = filter.GenerateSearchSchema[withPtrTime](gen)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.types) != 2 {
		t.Fatalf("mapper called %d times; want 2", len(rec.types))
	}
	if rec.types[0] != rec.types[1] {
		t.Errorf("field type diverges: time.Time=%q *time.Time=%q (ptr not stripped)", rec.types[0], rec.types[1])
	}
	if rec.types[0] != core.FieldTypeTimestamp {
		t.Errorf("time.Time mapped as %q; want %q", rec.types[0], core.FieldTypeTimestamp)
	}
}

type recordingMapper struct{ types []core.FieldType }

func (r *recordingMapper) MapColumn(table, field string, ft core.FieldType) string {
	r.types = append(r.types, ft)
	mapColumn := table + "." + field
	return mapColumn
}

// TestEnumTagValuesTrimmed: enum:"a, b" admitted " b" and rejected "b".
func TestEnumTagValuesTrimmed(t *testing.T) {
	type withEnum struct {
		Status string `json:"status" quarry:"filter" filter_ops:"eq" enum:"active, inactive"`
	}
	gen := core.NewSchemaGenerator()
	schema, err := filter.GenerateFilterSchema[withEnum](gen)
	if err != nil {
		t.Fatal(err)
	}
	p := filter.NewFilterParser(schema, nil)
	_, err = p.Parse(`{"status": "inactive"}`)
	if err != nil {
		t.Errorf("trimmed enum value rejected: %v", err)
	}
	_, err = p.Parse(`{"status": " inactive"}`)
	if err == nil {
		t.Error("space-prefixed value accepted; want rejection")
	}
}

// TestErrorIndexZeroSurvivesWire: op index 0 vanished from wire errors
// via omitempty.
func TestErrorIndexZeroSurvivesWire(t *testing.T) {
	pe := core.NewError(core.CodePatchValueInvalid, "x", core.WithIndex(0))
	b, err := json.Marshal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"index":0`) {
		t.Errorf("wire %s; want index:0 present", b)
	}

	noIdx := core.NewError(core.CodeInvalidJSON, "y")
	b2, _ := json.Marshal(noIdx)
	if strings.Contains(string(b2), `"index"`) {
		t.Errorf("wire %s; want index absent when unset", b2)
	}
}

// The search language is interpolated into to_tsvector('…'); only a text
// search configuration name is accepted.
func TestSearchLanguageMustBeIdentifier(t *testing.T) {
	schema := &filter.SearchSchema{
		Fields:   []filter.SearchField{{Name: "name", Table: "items", Column: "name"}},
		Language: "english'); DROP TABLE items; --",
	}
	_, _, err := filter.AndSearch(schema, filter.PostgresDialect{}, "TRUE", nil, 0, "q")
	if err == nil {
		t.Fatal("expected an error for a non-identifier language")
	}
	schema.Language = "pg_catalog.english"
	_, _, err = filter.AndSearch(schema, filter.PostgresDialect{}, "TRUE", nil, 0, "q")
	if err != nil {
		t.Fatalf("qualified configuration name rejected: %v", err)
	}
}
