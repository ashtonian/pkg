//go:build unit

package filter_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// --- Test Helpers ---

// queryParams is NewQueryParamParser over schema with options it accepts.
func queryParams(t testing.TB, schema *filter.ResourceSchema, opts ...filter.QueryParamOption) *filter.QueryParamParser {
	t.Helper()
	qp, err := filter.NewQueryParamParser(schema, opts...)
	require.NoError(t, err)
	return qp
}

func testSchema() *filter.ResourceSchema {
	schema := &filter.ResourceSchema{
		Name:       "items",
		PrimaryKey: []string{"id"},
		Fields: map[string]*filter.FieldSchema{
			"status": {
				ExternalName: "status", Table: "items", Column: "status", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpNe, filter.OpIn},
				EnumValues:       []string{"active", "inactive", "suspended"},
			},
			"name": {
				ExternalName: "name", Table: "items", Column: "name", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpLike, filter.OpILike},
			},
			"count": {
				ExternalName: "count", Table: "items", Column: "count", DataType: core.FieldTypeInt,
				AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpGt, filter.OpLt, filter.OpGte, filter.OpLte},
			},
			"created_at": {
				ExternalName: "created_at", Table: "items", Column: "created_at", DataType: core.FieldTypeTimestamp,
				AllowedOperators: []filter.FilterOperator{filter.OpGt, filter.OpLt, filter.OpGte, filter.OpLte},
				Indexed:          true,
			},
		},
		SystemFields: map[string]*filter.FieldSchema{
			"id": {ExternalName: "id", Table: "items", Column: "id", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpIn}},
			"tenant_id": {
				ExternalName: "tenant_id", Table: "items", Column: "tenant_id", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq},
			},
		},
	}
	return schema
}

func testSortSchema() *filter.SortSchema {
	sortSchema := &filter.SortSchema{
		Fields: map[string]*filter.SortFieldSchema{
			"name":       {Table: "items", Column: "name"},
			"created_at": {Table: "items", Column: "created_at", Indexed: true},
		},
		DefaultField: "created_at",
		DefaultDir:   filter.SortDesc,
		MaxFields:    3,
	}
	return sortSchema
}

// --- FilterParser Tests ---

func TestFilterParser_SimpleEq(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":"active"}`)
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if result.Where != `"items"."status" = $1` {
		t.Errorf(`expected "items"."status" = $1, got %q`, result.Where)
	}
	if len(result.Args) != 1 || result.Args[0] != "active" {
		t.Errorf("expected [active], got %v", result.Args)
	}
}

func TestFilterParser_MultiCondition(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":"active","count":{"$gt":10}}`)
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Args) != 2 {
		t.Errorf("expected 2 args, got %d", len(result.Args))
	}
	if !strings.Contains(result.Where, "AND") {
		t.Errorf("expected AND in WHERE, got %q", result.Where)
	}
}

func TestFilterParser_InOperator(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":{"$in":["active","inactive"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, `"items"."status" = ANY($1)`, result.Where)
	assert.Equal(t, []any{`{active,inactive}`}, result.Args, "the set binds as one parameter")
}

func TestFilterParser_UnknownField(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	_, err := fp.Parse(`{"unknown":"x"}`)
	if err == nil {
		t.Fatal("expected error for unknown field")
	}
}

func TestFilterParser_InvalidEnum(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	_, err := fp.Parse(`{"status":"invalid_value"}`)
	if err == nil {
		t.Fatal("expected error for invalid enum")
	}
}

func TestFilterParser_EmptyInput(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if ast.Root != nil {
		t.Error("expected nil root for empty input")
	}
}

func TestFilterParser_OrOperator(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"$or":[{"status":"active"},{"status":"inactive"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, "OR") {
		t.Errorf("expected OR, got %q", result.Where)
	}
}

// --- SQL Dialect Tests ---

// --- Sort Tests ---

func TestParseSort_Default(t *testing.T) {
	sr, err := filter.ParseSort(testSortSchema(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(sr.Fields) != 1 || sr.Fields[0].Name != "created_at" {
		t.Errorf("expected default sort created_at, got %v", sr.Fields)
	}
	if sr.Fields[0].Direction != filter.SortDesc {
		t.Errorf("expected desc, got %s", sr.Fields[0].Direction)
	}
}

func TestParseSort_Explicit(t *testing.T) {
	sr, err := filter.ParseSort(testSortSchema(), "name,-created_at")
	if err != nil {
		t.Fatal(err)
	}
	if len(sr.Fields) != 2 {
		t.Fatalf("expected 2 fields, got %d", len(sr.Fields))
	}
	if sr.Fields[0].Direction != filter.SortAsc {
		t.Errorf("expected asc for name")
	}
	if sr.Fields[1].Direction != filter.SortDesc {
		t.Errorf("expected desc for created_at")
	}
	sql := sr.ToSQL(filter.PostgresDialect{})
	if sql != `ORDER BY "items"."name" ASC, "items"."created_at" DESC` {
		t.Errorf("unexpected SQL: %q", sql)
	}
}

func TestParseSort_InvalidField(t *testing.T) {
	_, err := filter.ParseSort(testSortSchema(), "nonexistent")
	if err == nil {
		t.Fatal("expected error for unknown sort field")
	}
}

// --- QueryParamParser Tests ---

func TestQueryParamParser_SimpleEq(t *testing.T) {
	qp := queryParams(t, testSchema())
	ast, err := qp.Parse(url.Values{"status": {"active"}})
	if err != nil {
		t.Fatal(err)
	}
	if ast.Root == nil {
		t.Fatal("expected non-nil root")
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, `"items"."status" = $1`) {
		t.Errorf("expected eq condition, got %q", result.Where)
	}
}

func TestQueryParamParser_Suffixes(t *testing.T) {
	qp := queryParams(t, testSchema())
	ast, err := qp.Parse(url.Values{"count_gt": {"10"}, "count_lte": {"100"}})
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Args) != 2 {
		t.Errorf("expected 2 args, got %d", len(result.Args))
	}
}

func TestQueryParamParser_InSuffix(t *testing.T) {
	qp := queryParams(t, testSchema())
	ast, err := qp.Parse(url.Values{"status_in": {"active,inactive"}})
	if err != nil {
		t.Fatal(err)
	}
	builder := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := builder.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, `"items"."status" = ANY($1)`, result.Where)
}

// FlatParamFields names every field a flat parameter may filter, so a name
// that is in none of them reaches no field.
func TestFlatParamFields(t *testing.T) {
	tests := []struct {
		key  string
		want []string
	}{
		{"status", []string{"status"}},
		{"count_gte", []string{"count_gte", "count"}},
		{"a_not_null", []string{"a_not_null", "a", "a_not"}},
		{"_gt", []string{"_gt"}},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			assert.ElementsMatch(t, tt.want, filter.FlatParamFields(tt.key))
		})
	}
}

// OperatorKeys are exactly the keys ParseOperator reads: each names its
// operator, and a key no operator has is not among them.
func TestOperatorKeys_AreTheKeysParseOperatorReads(t *testing.T) {
	keys := filter.OperatorKeys()
	require.NotEmpty(t, keys)
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		assert.False(t, seen[key], "%s is listed once", key)
		seen[key] = true
		op, ok := filter.ParseOperator(key)
		require.True(t, ok, key)
		assert.Equal(t, "$"+string(op), key)
	}
	for _, key := range []string{"$eq", "$and", "$or", "$not", "$some", "$every", "$is_not", "$near"} {
		assert.True(t, seen[key], "%s is an operator key", key)
	}
	for _, key := range []string{"$bogus", "eq", "$", ""} {
		_, ok := filter.ParseOperator(key)
		assert.False(t, ok, key)
		assert.False(t, seen[key], key)
	}
}

// FlatParam names the parameter QueryParamParser reads as the operator on
// the field, and none for an operator no flat parameter applies.
func TestFlatParam_IsTheParameterTheParserReads(t *testing.T) {
	schema := testSchema()
	for _, tt := range []struct {
		field string
		op    filter.FilterOperator
		want  string
	}{
		{"status", filter.OpEq, "status"},
		{"status", filter.OpNe, "status_ne"},
		{"status", filter.OpIn, "status_in"},
		{"status", filter.OpNotNull, "status_not_null"},
		{"status", filter.OpHasKey, ""},
		{"status", filter.OpSome, ""},
	} {
		t.Run(string(tt.op), func(t *testing.T) {
			param, ok := filter.FlatParam(tt.field, tt.op)
			assert.Equal(t, tt.want, param)
			assert.Equal(t, tt.want != "", ok)
			if !ok {
				return
			}
			field, op, read := schema.FlatParamField(param)
			assert.True(t, read)
			assert.Equal(t, tt.field, field)
			assert.Equal(t, tt.op, op)
		})
	}
}

func TestQueryParamParser_IgnoresReserved(t *testing.T) {
	qp := queryParams(t, testSchema())
	ast, err := qp.Parse(url.Values{"sort": {"-name"}, "page_size": {"10"}, "cursor": {"abc"}, "include_total": {"exact"}, "filter": {"{}"}})
	if err != nil {
		t.Fatal(err)
	}
	if ast.Root != nil {
		t.Error("expected nil root when only reserved params")
	}
}

// --- ListQuery Tests ---

func TestListQuery_Basic(t *testing.T) {
	lq := mustListQuery(t, testSchema(), testSortSchema(), filter.PostgresDialect{})
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListSort("-created_at"),
		filter.ListLimit(25),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, `"items"."status" = $1`) {
		t.Errorf("expected filter, got %q", result.Where)
	}
	if !strings.Contains(result.OrderBy, "DESC") {
		t.Errorf("expected DESC sort, got %q", result.OrderBy)
	}
	if result.Limit != 25 {
		t.Errorf("expected limit 25, got %d", result.Limit)
	}
	if result.FetchLimit != 26 {
		t.Errorf("expected fetch limit 26, got %d", result.FetchLimit)
	}
}

func TestListQuery_WithCount(t *testing.T) {
	lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{})
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListWithTotal(filter.TotalExact),
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.CountSQL == "" {
		t.Error("expected CountSQL")
	}
	if !strings.Contains(result.CountSQL, "SELECT COUNT(*)") {
		t.Errorf("expected SELECT COUNT(*), got %q", result.CountSQL)
	}
	if len(result.CountArgs) != 1 {
		t.Errorf("expected 1 count arg, got %d", len(result.CountArgs))
	}
}

// An estimated total plans the rows behind the count, with the count's
// arguments, on the dialect that estimates; every dialect builds the count
// it falls back to, and an exact total builds no estimate.
func TestListQuery_WithTotal(t *testing.T) {
	for _, tt := range []struct {
		name     string
		dialect  filter.Dialect
		total    filter.Total
		estimate string
	}{
		{name: "postgres estimated", dialect: filter.PostgresDialect{}, total: filter.TotalEstimated, estimate: `EXPLAIN (FORMAT JSON) SELECT 1 FROM "items" WHERE `},
		{name: "postgres exact", dialect: filter.PostgresDialect{}, total: filter.TotalExact},
		{name: "cockroach estimated", dialect: filter.CockroachDialect{}, total: filter.TotalEstimated},
		{name: "sqlite estimated", dialect: filter.SQLiteDialect{}, total: filter.TotalEstimated},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lq := mustListQuery(t, testSchema(), nil, tt.dialect)
			result, err := lq.Build(filter.ListFilter(`{"status":"active"}`), filter.ListWithTotal(tt.total))
			require.NoError(t, err)
			assert.Contains(t, result.CountSQL, "SELECT COUNT(*)")
			require.Len(t, result.CountArgs, 1)
			if tt.estimate == "" {
				assert.Empty(t, result.EstimateSQL)
				assert.Empty(t, result.EstimateArgs)
				return
			}
			countWhere := strings.TrimPrefix(result.CountSQL, `SELECT COUNT(*) FROM "items" WHERE `)
			assert.Equal(t, tt.estimate+countWhere, result.EstimateSQL)
			assert.Equal(t, result.CountArgs, result.EstimateArgs)
		})
	}
}

// A total that is none of the three is refused, not read as none.
func TestListQuery_RefusesAnUnknownTotal(t *testing.T) {
	lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{})
	_, err := lq.Build(filter.ListWithTotal("true"))
	assert.ErrorContains(t, err, `total "true" is none of "exact" and "estimated"`)
}

// A count bounded at n reads at most n rows of the population, under the
// count's WHERE and arguments. An exact total estimates nothing; an
// estimated one plans the whole population beside the bounded count. The
// bound needs a total and is at least 1.
func TestListQuery_CountUpTo(t *testing.T) {
	lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{})
	result, err := lq.Build(filter.ListFilter(`{"status":"active"}`), filter.ListWithTotal(filter.TotalExact), filter.ListCountUpTo(5))
	require.NoError(t, err)
	assert.Equal(t, `SELECT COUNT(*) FROM (SELECT 1 FROM "items" WHERE "items"."status" = $1 LIMIT 5) AS bounded`, result.CountSQL)
	assert.Equal(t, []any{"active"}, result.CountArgs)
	assert.Empty(t, result.EstimateSQL)

	estimated, err := lq.Build(filter.ListFilter(`{"status":"active"}`), filter.ListWithTotal(filter.TotalEstimated), filter.ListCountUpTo(5))
	require.NoError(t, err)
	assert.Equal(t, result.CountSQL, estimated.CountSQL, "the count an estimate stands beside is bounded alike")
	assert.Equal(t, `EXPLAIN (FORMAT JSON) SELECT 1 FROM "items" WHERE "items"."status" = $1`, estimated.EstimateSQL, "the estimate plans the whole population")
	assert.Equal(t, []any{"active"}, estimated.EstimateArgs)

	for _, tt := range []struct {
		name  string
		total filter.Total
		upTo  int64
	}{
		{"no total", filter.TotalNone, 5},
		{"a bound of 0 is none", filter.TotalExact, 0},
		{"a negative bound", filter.TotalExact, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := lq.Build(filter.ListWithTotal(tt.total), filter.ListCountUpTo(tt.upTo))
			if tt.upTo == 0 {
				require.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, "a count up to")
		})
	}
}

func testSearchSchema() *filter.SearchSchema {
	searchSchema := &filter.SearchSchema{
		Fields: []filter.SearchField{
			{Name: "name", Table: "items", Column: "name"},
		},
	}
	return searchSchema
}

// WHERE ANDs the search onto the filter, its argument bound last, and the
// count reads the same population, in either search mode.
func TestListQuery_WithSearch(t *testing.T) {
	for _, tt := range []struct {
		name, language, predicate string
		arg                       any
	}{
		{name: "substring", predicate: `"items"."name" ILIKE $2 ESCAPE '\'`, arg: "%thermostat%"},
		{name: "language", language: "english", predicate: `to_tsvector('english', coalesce("items"."name", '')) @@ plainto_tsquery('english', $2)`, arg: "thermostat"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			search := testSearchSchema()
			search.Language = tt.language
			lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{}).WithSearchSchema(search)
			result, err := lq.Build(
				filter.ListFilter(`{"status":"active"}`),
				filter.ListSearch("thermostat"),
				filter.ListWithTotal(filter.TotalExact),
			)
			require.NoError(t, err)
			assert.Contains(t, result.Where, tt.predicate)
			require.Len(t, result.Args, 2)
			assert.Equal(t, tt.arg, result.Args[1])
			assert.Contains(t, result.CountSQL, tt.predicate)
			assert.Len(t, result.CountArgs, 2)
		})
	}
}

func TestListQuery_SearchEmptyNoOp(t *testing.T) {
	lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{}).
		WithSearchSchema(testSearchSchema())
	result, err := lq.Build(filter.ListSearch(""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(result.Where, "ILIKE") {
		t.Errorf("empty search must not add a predicate, got %q", result.Where)
	}
}

func TestListQuery_WithCursor(t *testing.T) {
	cursor, err := filter.EncodeCursor(&filter.PageToken{
		Fields: []filter.CursorField{
			{Name: "created_at", Value: "2026-01-15T10:30:00Z", Direction: filter.SortDesc},
			{Name: "id", Value: "i7", Direction: filter.SortDesc},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lq := mustListQuery(t, testSchema(), testSortSchema(), filter.PostgresDialect{})
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListCursor(cursor),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, `("items"."created_at", "items"."id" COLLATE pg_c_utf8) < ($2, $3)`) {
		t.Errorf("expected cursor condition, got %q", result.Where)
	}
}

func TestListQuery_PolicyConstraints(t *testing.T) {
	lq := mustListQuery(t, testSchema(), nil, filter.PostgresDialect{})
	pc := &filter.PolicyConstraints{
		Constraints: []*filter.PolicyConstraint{
			{Field: "tenant_id", Operator: filter.OpEq, Value: "t1"},
		},
	}
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListPolicy(pc),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, `"items"."tenant_id" = $2`) {
		t.Errorf("expected policy constraint, got %q", result.Where)
	}
}

func TestListQuery_Facets(t *testing.T) {
	schema := &filter.ResourceSchema{
		Name:       "products",
		PrimaryKey: []string{"id"},
		Fields: map[string]*filter.FieldSchema{
			"category": {
				ExternalName: "category", Table: "products", Column: "category",
				DataType:         core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq},
				Facetable:        true,
			},
		},
		SystemFields: map[string]*filter.FieldSchema{
			"id": {ExternalName: "id", Table: "products", Column: "id", DataType: core.FieldTypeString},
		},
	}
	lq := mustListQuery(t, schema, nil, filter.PostgresDialect{})
	result, err := lq.Build(filter.ListFacets("category"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Facets == nil {
		t.Fatal("expected a facet query")
	}
	if !strings.Contains(result.Facets.SQL, "GROUP BY") {
		t.Errorf("expected GROUP BY in facet SQL, got %q", result.Facets.SQL)
	}
}

// --- Cursor Tests ---

func TestCursorRoundTrip(t *testing.T) {
	token := &filter.PageToken{Fields: []filter.CursorField{
		{Name: "created_at", Value: "2026-01-01", Direction: filter.SortDesc},
		{Name: "id", Value: "01HF3K", Direction: filter.SortDesc},
	}}
	encoded, err := filter.EncodeCursor(token)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := filter.DecodeCursor(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Fields) != 2 || decoded.Fields[0].Name != "created_at" {
		t.Errorf("expected 2 fields led by created_at, got %+v", decoded.Fields)
	}
	if decoded.Fields[0].Direction != filter.SortDesc {
		t.Errorf("expected desc, got %s", decoded.Fields[0].Direction)
	}
}

func TestNewPage_HasMore(t *testing.T) {
	items := []string{"a", "b", "c"} // 3 items, limit=2 → has more
	plan := filter.CursorPlan{Keys: []filter.CursorKey{{Name: "id", Column: "id", Direction: filter.SortAsc}}}
	page, err := filter.NewPage(items, 2, plan, func(s string, _ string) (any, error) { return s, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Errorf("expected 2 items, got %d", len(page.Items))
	}
	if !page.PageInfo.HasNextPage {
		t.Error("expected HasNextPage=true")
	}
	if page.PageInfo.EndCursor.IsZero() {
		t.Error("expected non-empty EndCursor")
	}
}

// --- Schema Generation Tests ---

func TestGenerateFilterSchema(t *testing.T) {
	type Device struct {
		ID     string `json:"id"     quarry:"filter" filter_ops:"eq,in" indexed:"true"`
		Name   string `json:"name"   quarry:"filter" filter_ops:"eq,like" label:"Device Name"`
		Status string `json:"status" quarry:"filter,facet" filter_ops:"eq" facet:"terms" enum:"active,offline"`
	}
	gen := core.NewSchemaGenerator()
	schema, err := filter.GenerateFilterSchema[Device](gen)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Name != "devices" {
		t.Errorf("expected devices, got %s", schema.Name)
	}
	_, ok := schema.Fields["id"]
	if !ok {
		t.Error("missing id field")
	}
	nameField := schema.Fields["name"]
	if nameField.Label != "Device Name" {
		t.Errorf("expected label 'Device Name', got %q", nameField.Label)
	}
	statusField := schema.Fields["status"]
	if !statusField.Facetable {
		t.Error("expected status to be facetable")
	}
	if len(statusField.EnumValues) != 2 {
		t.Errorf("expected 2 enums, got %d", len(statusField.EnumValues))
	}
}

func TestGenerateSortSchema(t *testing.T) {
	type Device struct {
		Name      string `json:"name" quarry:"filter,sort" filter_ops:"eq"`
		CreatedAt string `json:"created_at" quarry:"filter,sort" filter_ops:"gt" sort_default:"desc"`
	}
	gen := core.NewSchemaGenerator()
	ss, err := filter.GenerateSortSchema[Device](gen)
	if err != nil {
		t.Fatal(err)
	}
	if ss.DefaultField != "created_at" {
		t.Errorf("expected default field created_at, got %q", ss.DefaultField)
	}
	if ss.DefaultDir != filter.SortDesc {
		t.Errorf("expected desc, got %s", ss.DefaultDir)
	}
}

func TestGenerateSearchSchema(t *testing.T) {
	type Device struct {
		Name        string `json:"name" quarry:"filter,search"`
		Description string `json:"description" quarry:"search"`
	}
	gen := core.NewSchemaGenerator()
	ss, err := filter.GenerateSearchSchema[Device](gen)
	if err != nil {
		t.Fatal(err)
	}
	if ss == nil {
		t.Fatal("expected non-nil SearchSchema")
	}
	if len(ss.Fields) != 2 {
		t.Errorf("expected 2 search fields, got %d", len(ss.Fields))
	}
}

// A generated schema searches by substring; a Language, which stemmed
// search writes into SQL, is held to a (schema-qualified) identifier.
func TestGenerateSearchSchema_SearchesBySubstring(t *testing.T) {
	type Device struct {
		Name string `json:"name" quarry:"search"`
	}
	ss, err := filter.GenerateSearchSchema[Device](core.NewSchemaGenerator())
	require.NoError(t, err)
	assert.Empty(t, ss.Language)
	assert.Equal(t, filter.SearchModeSubstring, ss.Mode())
	ss.Language = "english"
	assert.Equal(t, filter.SearchModeLanguage, ss.Mode())
}

func TestCheckSearchLanguage(t *testing.T) {
	tests := []struct {
		lang string
		ok   bool
	}{
		{lang: "english", ok: true},
		{lang: "pg_catalog.simple", ok: true},
		{lang: "english') OR (1=1", ok: false},
		{lang: "a.b.c", ok: false},
		{lang: "", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.lang, func(t *testing.T) {
			err := filter.CheckSearchLanguage(tt.lang)
			if tt.ok {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, "is not a text search configuration name")
		})
	}
}

// Only text is searchable: a JSON document tagged search would compile to
// to_tsvector over jsonb, which PostgreSQL refuses at query time.
func TestGenerateSearchSchema_RefusesNonText(t *testing.T) {
	type Device struct {
		Attrs map[string]any `json:"attrs" quarry:"search"`
	}
	_, err := filter.GenerateSearchSchema[Device](core.NewSchemaGenerator())
	unexpected := err == nil || !strings.Contains(err.Error(), "only string fields are searchable")
	if unexpected {
		t.Fatalf("expected a schema error, got %v", err)
	}
}

// --- WithStartParam Tests ---

func TestSQLBuilder_WithStartParam(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":"active","count":{"$gt":10}}`)
	if err != nil {
		t.Fatal(err)
	}

	// Without offset: params start at $1.
	b0 := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	r0, err := b0.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r0.Where, "$1") {
		t.Errorf("expected $1 without offset, got %q", r0.Where)
	}
	if r0.ParamCount != 2 {
		t.Errorf("expected ParamCount=2, got %d", r0.ParamCount)
	}

	// With offset=5: params start at $6.
	b5 := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{}, filter.WithStartParam(5))
	r5, err := b5.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r5.Where, "$1") || strings.Contains(r5.Where, "$5") {
		t.Errorf("should not contain $1-$5 with offset=5, got %q", r5.Where)
	}
	if !strings.Contains(r5.Where, "$6") {
		t.Errorf("expected $6 with offset=5, got %q", r5.Where)
	}
	if r5.ParamCount != 2 {
		t.Errorf("expected ParamCount=2 with offset, got %d", r5.ParamCount)
	}
	if len(r5.Args) != 2 {
		t.Errorf("args should still be 2, got %d", len(r5.Args))
	}
}

func TestSQLBuilder_WithStartParam_SQLite(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":"active"}`)
	if err != nil {
		t.Fatal(err)
	}
	b := filter.NewSQLBuilder(testSchema(), filter.SQLiteDialect{}, filter.WithStartParam(3))
	result, err := b.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, "?4") {
		t.Errorf("expected ?4 with offset=3, got %q", result.Where)
	}
}

func TestSQLBuilder_WithStartParam_Zero(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"status":"active"}`)
	if err != nil {
		t.Fatal(err)
	}
	// Explicit zero should behave same as default.
	b := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{}, filter.WithStartParam(0))
	result, err := b.Build(ast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Where, "$1") {
		t.Errorf("expected $1 with zero offset, got %q", result.Where)
	}
}

// A negative offset is the caller's mistake, not the request's: Build
// refuses it with a plain error, an empty filter included, where the
// dialect would panic on placeholder 0.
func TestSQLBuilder_NegativeStartParam(t *testing.T) {
	ast, err := filter.NewFilterParser(testSchema(), nil).Parse(`{"status":"active"}`)
	require.NoError(t, err)
	for name, d := range map[string]filter.Dialect{"postgres": filter.PostgresDialect{}, "sqlite": filter.SQLiteDialect{}} {
		t.Run(name, func(t *testing.T) {
			for _, a := range []*filter.FilterAST{ast, nil} {
				_, err := filter.NewSQLBuilder(testSchema(), d, filter.WithStartParam(-1)).Build(a)
				require.ErrorContains(t, err, "start parameter -1 is negative")
				_, isCodedError := errors.AsType[*core.Error](err)
				assert.False(t, isCodedError)
			}

			lq, err := filter.NewListQuery(testSchema(), nil, d)
			require.NoError(t, err)
			_, err = lq.Build(filter.ListFilterAST(ast), filter.ListStartParam(-1))
			require.ErrorContains(t, err, "start parameter -1 is negative")
			_, isCodedError := errors.AsType[*core.Error](err)
			assert.False(t, isCodedError)
		})
	}
}

func TestSQLBuilder_ParamCount_Empty(t *testing.T) {
	b := filter.NewSQLBuilder(testSchema(), filter.PostgresDialect{})
	result, err := b.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.ParamCount != 0 {
		t.Errorf("expected ParamCount=0 for nil AST, got %d", result.ParamCount)
	}
}

// --- ListStartParam Tests ---

func TestListQuery_WithStartParam(t *testing.T) {
	lq := mustListQuery(t, testSchema(), testSortSchema(), filter.PostgresDialect{})
	result, err := lq.Build(
		filter.ListFilter(`{"status":"active"}`),
		filter.ListStartParam(3),
		filter.ListLimit(10),
	)
	if err != nil {
		t.Fatal(err)
	}
	// Filter param should start at $4 (offset 3 + 1).
	if !strings.Contains(result.Where, "$4") {
		t.Errorf("expected $4 with startParam=3, got %q", result.Where)
	}
	if strings.Contains(result.Where, "$1") {
		t.Errorf("should not contain $1 with startParam=3, got %q", result.Where)
	}
}

// --- QueryParamParser strictness ---

// A parameter naming no field is E2071 unless it is a list parameter or one
// the caller accepts; QueryParamLenient ignores it instead.
func TestQueryParamParser_RefusesUnknownParameters(t *testing.T) {
	accept := []filter.QueryParamOption{filter.QueryParamAccept("debug")}
	for _, tc := range []struct {
		name    string
		opts    []filter.QueryParamOption
		params  url.Values
		code    string // empty: the parameters parse
		filters bool
	}{
		{"a typo", nil, url.Values{"nam": {"x"}}, "E2071", false},
		{"a typo with an operator suffix", nil, url.Values{"cont_gt": {"1"}}, "E2071", false},
		{"a field", nil, url.Values{"status": {"active"}}, "", true},
		{"list parameters", nil, url.Values{"sort": {"-name"}, "page_size": {"10"}, "search": {"x"}, "fields": {"id"}}, "", false},
		{"an accepted name", accept, url.Values{"debug": {"1"}, "status": {"active"}}, "", true},
		{"a typo beside an accepted name", accept, url.Values{"debug": {"1"}, "nam": {"x"}}, "E2071", false},
		{"lenient", []filter.QueryParamOption{filter.QueryParamLenient()}, url.Values{"nam": {"x"}, "status": {"active"}}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ast, err := queryParams(t, testSchema(), tc.opts...).Parse(tc.params)
			if tc.code != "" {
				var pe *core.Error
				require.ErrorAs(t, err, &pe)
				assert.Equal(t, tc.code, pe.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.filters, ast.Root != nil)
		})
	}
}

// An accepted name the parser would read itself is refused when the parser
// is built: skipped, a flat filter would narrow nothing and a list
// parameter would be read twice.
func TestNewQueryParamParser_RefusesAnAcceptedNameItReads(t *testing.T) {
	for _, tc := range []struct {
		name, param, want string
	}{
		{"a list parameter", "sort", `filter: QueryParamAccept: "sort" is a list parameter`},
		{"a field", "status", `filter: QueryParamAccept: "status" is a flat filter on field "status"`},
		{"a field's operator", "count_gte", `filter: QueryParamAccept: "count_gte" is a flat filter on field "count"`},
		{"the key", "id", `filter: QueryParamAccept: "id" is a flat filter on field "id"`},
		{"the key's operator", "id_in", `filter: QueryParamAccept: "id_in" is a flat filter on field "id"`},
		// The parser reads it as name's $like, which the field refuses
		// (E2072); skipped, it would never be refused.
		{"an operator the field does not take", "status_like", `filter: QueryParamAccept: "status_like" is a flat filter on field "status"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			qp, err := filter.NewQueryParamParser(testSchema(), filter.QueryParamAccept("debug", tc.param))
			assert.Nil(t, qp)
			require.EqualError(t, err, tc.want)
		})
	}
	_, err := filter.NewQueryParamParser(testSchema(), filter.QueryParamAccept("debug", "statuses", "count_"))
	require.NoError(t, err, "names no field reading")
	_, err = filter.NewQueryParamParser(nil)
	require.EqualError(t, err, "filter: NewQueryParamParser: nil schema")
}

// A nil schema is refused for every name, a list parameter or not, as
// NewQueryParamParser refuses it.
func TestCheckAcceptedParam_RefusesANilSchema(t *testing.T) {
	for _, param := range []string{"debug", "sort"} {
		assert.EqualError(t, filter.CheckAcceptedParam(nil, param), "filter: CheckAcceptedParam: nil schema", param)
	}
}

// --- Integer Validation Tests ---

func TestFilterParser_IntRejectsFloat(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	_, err := fp.Parse(`{"count":{"$gt":1.5}}`)
	if err == nil {
		t.Fatal("expected error for non-integer float value on int field")
	}
	msg := err.Error()
	if !strings.Contains(msg, "integer") {
		t.Errorf("error should mention integer, got: %s", err.Error())
	}
}

func TestFilterParser_IntAcceptsWholeFloat(t *testing.T) {
	fp := filter.NewFilterParser(testSchema(), nil)
	ast, err := fp.Parse(`{"count":{"$gt":10}}`)
	if err != nil {
		t.Fatalf("whole number should be accepted for int field: %v", err)
	}
	if ast.Root == nil {
		t.Fatal("expected non-nil root")
	}
}
