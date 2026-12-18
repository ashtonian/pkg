//go:build unit

package quarryopenapi_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/quarryopenapi"
)

// docOwner is the target of docItem's owner relation.
type docOwner struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,sort"`
}

// docItem declares a member of each shape the document describes: quoted
// numbers and bools, a document, an array, a nullable member, a relation,
// and the lifecycle columns a tagger and soft deletes read.
type docItem struct {
	ID        string         `json:"id"         db:"id"         quarry:"filter,sort"`
	Name      string         `json:"name"       db:"name"       quarry:"filter,sort,patch,facet,search" required:"create,replace" facet:"terms:5"`
	Serial    int64          `json:"serial,string" db:"serial"  quarry:"filter,patch"`
	Live      bool           `json:"live,string" db:"live"      quarry:"filter,patch"`
	Labels    map[string]any `json:"labels"     db:"labels"     quarry:"filter,patch"`
	Tags      []string       `json:"tags"       db:"tags"       quarry:"filter,patch"`
	Note      *string        `json:"note"       db:"note"       quarry:"patch"`
	OwnerID   string         `json:"owner_id"   db:"owner_id"   quarry:"filter,create"`
	OwnerName string         `json:"owner_name" db:"owner_name" quarry:"filter,create"`
	Version   int64          `json:"version"    db:"version"`
	DeletedAt *time.Time     `json:"-"          db:"deleted_at"`
}

// docAPI is a resource serving every operation, keyed by one column so
// its batch routes are served, its rows tagged by version and its writes
// requiring If-Match; a resource keyed by two columns; and the schema
// routes.
type docAPI struct {
	reg          *quarry.SchemaRegistry
	items        *quarry.Resource[docItem]
	owners       *quarry.Resource[docOwner]
	itemRoutes   []exchange.Route
	ownerRoutes  []exchange.Route
	schemaRoutes []exchange.Route
}

func newDocAPI(t *testing.T) docAPI {
	t.Helper()
	p := providertest.Compile(filter.SQLiteDialect{})
	ownersDef := quarry.MustDefine[docOwner]("doc_owners", quarry.PrimaryKey("id", "name"))
	itemsDef := quarry.MustDefine[docItem]("doc_items", quarry.VersionColumn("version"), quarry.DeletedColumn("deleted_at"),
		quarry.Unique("doc_items_name", "name"), quarry.WriteLimits(quarry.Limits{MaxRows: 10}))
	model := quarry.MustModel(quarry.Related(itemsDef, "owner", quarry.BelongsTo(ownersDef, []string{"owner_id", "owner_name"})))
	bound, err := model.Bind(p)
	require.NoError(t, err)
	items := quarry.Of(bound, itemsDef)
	owners := quarry.Of(bound, ownersDef)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, items))
	require.NoError(t, quarry.RegisterResource(reg, owners))
	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
		return quarry.Scope{}, nil
	}
	tagger, err := rowtag.Version(items)
	require.NoError(t, err)
	itemRoutes, err := exchange.Routes(items, scopeOf, exchange.WithTagger[docItem](tagger), exchange.RequirePreconditions())
	require.NoError(t, err)
	ownerRoutes, err := exchange.Routes(owners, scopeOf)
	require.NoError(t, err)
	schemaRoutes, err := exchange.SchemaRoutes(reg)
	require.NoError(t, err)
	api := docAPI{reg: reg, items: items, owners: owners, itemRoutes: itemRoutes, ownerRoutes: ownerRoutes, schemaRoutes: schemaRoutes}
	return api
}

func (api docAPI) build(t *testing.T, extra ...quarryopenapi.Part) *quarryopenapi.Document {
	t.Helper()
	parts := []quarryopenapi.Part{
		quarryopenapi.Resource("/api/items", api.items, api.itemRoutes),
		quarryopenapi.Resource("/api/owners", api.owners, api.ownerRoutes),
		quarryopenapi.Schemas("/api", api.schemaRoutes),
	}
	parts = append(parts, extra...)
	doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "items", Version: "1"}, api.reg, parts...)
	require.NoError(t, err)
	return doc
}

// operation is the operation of method on path, nil when doc has none.
func operation(doc *quarryopenapi.Document, method, path string) *quarryopenapi.Operation {
	item := doc.Paths[path]
	if item == nil {
		return nil
	}
	ops := map[string]*quarryopenapi.Operation{"QUERY": item.AdditionalOperations["QUERY"], "GET": item.Get, "PUT": item.Put, "POST": item.Post, "DELETE": item.Delete, "PATCH": item.Patch}
	op := ops[method]
	return op
}

// header is the parameter of op in the header named name, nil when none.
func header(op *quarryopenapi.Operation, name string) *quarryopenapi.Parameter {
	at := slices.IndexFunc(op.Parameters, func(p *quarryopenapi.Parameter) bool {
		named := p.In == "header" && p.Name == name
		return named
	})
	if at < 0 {
		return nil
	}
	param := op.Parameters[at]
	return param
}

// The document is valid OpenAPI 3.1, and describes every route exchange
// builds at the path it is mounted at, with the preconditions it reads
// and the statuses it answers.
func TestBuild_DescribesEveryRoute(t *testing.T) {
	api := newDocAPI(t)
	doc := api.build(t)
	requireValidOpenAPI(t, doc)
	assert.Equal(t, quarryopenapi.Version, doc.OpenAPI)

	mounts := []struct {
		prefix string
		routes []exchange.Route
	}{{"/api/items", api.itemRoutes}, {"/api/owners", api.ownerRoutes}, {"/api", api.schemaRoutes}}
	var described int
	for _, m := range mounts {
		for _, route := range m.routes {
			path := m.prefix + "/" + route.Path
			if route.Path == "" {
				path = m.prefix
			}
			op := operation(doc, route.Method, path)
			require.NotNil(t, op, "%s %s", route.Method, path)
			described++
			assert.NotEmpty(t, op.OperationID)
			for _, param := range route.Params {
				assert.Contains(t, path, "{"+param+"}")
			}
			ifMatch := header(op, "If-Match")
			_, precondition := op.Responses["428"]
			assert.Equal(t, route.RequiresPrecondition, precondition, "%s %s answers 428 exactly when it requires If-Match", route.Method, path)
			if route.RequiresPrecondition {
				require.NotNil(t, ifMatch)
				assert.True(t, ifMatch.Required)
			}
		}
	}
	assert.Equal(t, 11+8+2, described, "items serve every route; owners every route but the batch routes, keyed by two columns, and the restore of rows they do not delete softly; and the two schema routes")

	get := operation(doc, "GET", "/api/items/{id}")
	assert.Contains(t, get.Responses["200"].Headers, "ETag", "a tagged route's one-row answer names its state")
	ownerGet := operation(doc, "GET", "/api/owners/{id}/{name}")
	assert.NotContains(t, ownerGet.Responses["200"].Headers, "ETag", "an untagged route's does not")
	assert.Nil(t, operation(doc, "PATCH", "/api/owners"), "a resource keyed by two columns serves no batch")
	assert.Nil(t, operation(doc, "POST", "/api/owners/{id}/{name}/restore"), "nor a restore without soft deletes")

	ids := map[string]bool{}
	for _, item := range doc.Paths {
		for _, op := range []*quarryopenapi.Operation{item.Get, item.Put, item.Post, item.Delete, item.Patch, item.AdditionalOperations["QUERY"]} {
			if op == nil {
				continue
			}
			assert.False(t, ids[op.OperationID], "operation ID %s is unique", op.OperationID)
			ids[op.OperationID] = true
		}
	}
}

func TestBuild_QueryOperationIDs(t *testing.T) {
	api := newDocAPI(t)
	doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "products", Version: "1"}, api.reg,
		quarryopenapi.Resource("/products", api.items, api.itemRoutes, quarryopenapi.Named("Product")),
		quarryopenapi.Resource("/others", api.owners, api.ownerRoutes, quarryopenapi.Named("ByQueryProduct")),
		quarryopenapi.Schemas("/api", api.schemaRoutes))
	require.NoError(t, err)
	products := doc.Paths["/products"]
	listID := doc.Paths["/others"].Get.OperationID
	assert.NotEqual(t, listID, products.AdditionalOperations["QUERY"].OperationID)
	doc.UseOpenAPI32()
	assert.NotEqual(t, listID, products.Query.OperationID)
}

func TestBuild_QueryExtension(t *testing.T) {
	doc := newDocAPI(t).build(t)
	path := "/api/items"
	item := doc.Paths[path]
	query := item.AdditionalOperations["QUERY"]
	require.NotNil(t, query)
	post := operation(doc, "POST", path+"/query")
	assert.Equal(t, post.RequestBody, query.RequestBody)
	assert.Equal(t, item.Get.Responses["200"].Content, query.Responses["200"].Content)
	for _, status := range []string{"200", "304"} {
		assert.Contains(t, query.Responses[status].Headers, "ETag")
		assert.Contains(t, query.Responses[status].Headers, "Accept-Query")
	}
	assert.Contains(t, query.Responses, "406")
	assert.NotNil(t, header(query, "If-None-Match"))
	assert.NotNil(t, header(query, "If-Match"))
	wire, err := json.Marshal(item)
	require.NoError(t, err)
	assert.Contains(t, string(wire), `"x-oai-additionalOperations":{"QUERY":`)
	doc.UseOpenAPI32()
	assert.Equal(t, "3.2.0", doc.OpenAPI)
	wire, err = json.Marshal(item)
	require.NoError(t, err)
	assert.NotContains(t, string(wire), "x-oai-additionalOperations")
	assert.Contains(t, string(wire), `"query":{`)
	assert.Same(t, query, item.Query)
	h, err := quarryopenapi.Handler(doc)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/openapi.json", nil))
	assert.Equal(t, "application/vnd.oai.openapi+json;version=3.2", rec.Header().Get("Content-Type"))
	assert.Same(t, post, operation(doc, "POST", path+"/query"))
}

// facetedRow has a facetable field.
type facetedRow struct {
	ID       string `json:"id"       db:"id"       quarry:"filter,sort"`
	Category string `json:"category" db:"category" quarry:"filter,facet" facet:"terms"`
}

// The document offers a resource's facets, in the list's facets parameter
// and its x-quarry facetable list, exactly where the native document lists
// facetable fields: where the resource serves facets.
func TestBuild_OffersFacetsOnlyWhereTheResourceServesThem(t *testing.T) {
	cases := []struct {
		name   string
		opts   []quarry.ResourceOption
		facets bool
	}{
		{"every operation", nil, true},
		{"operations without facets", []quarry.ResourceOption{quarry.Operations(quarry.OperationList, quarry.OperationGet)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := quarry.MustDefine[facetedRow]("faceted_rows", tc.opts...)
			res, err := def.Bind(providertest.Compile(filter.SQLiteDialect{}))
			require.NoError(t, err)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(reg, res))
			routes, err := exchange.Routes(res, func(context.Context, exchange.Request) (quarry.Scope, error) {
				return quarry.Scope{}, nil
			})
			require.NoError(t, err)
			doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "rows", Version: "1"}, reg, quarryopenapi.Resource("/rows", res, routes))
			require.NoError(t, err)
			requireValidOpenAPI(t, doc)

			native := reg.SchemaFor("faceted_rows")
			require.NotNil(t, native)
			assert.Equal(t, tc.facets, native.Filter.Fields["category"].Facetable)
			list := operation(doc, "GET", "/rows")
			require.NotNil(t, list)
			hasFacets := slices.ContainsFunc(list.Parameters, func(p *quarryopenapi.Parameter) bool {
				named := p.In == "query" && p.Name == filter.ParamFacets
				return named
			})
			assert.Equal(t, tc.facets, hasFacets, "the list's facets parameter")
			encoded, err := json.Marshal(doc.Components.Schemas)
			require.NoError(t, err)
			var schemas map[string]struct {
				Quarry *struct {
					Resource  string   `json:"resource"`
					Facetable []string `json:"facetable"`
				} `json:"x-quarry"`
			}
			require.NoError(t, json.Unmarshal(encoded, &schemas))
			var facetable []string
			var found bool
			for _, schema := range schemas {
				if schema.Quarry != nil && schema.Quarry.Resource == "faceted_rows" {
					facetable, found = schema.Quarry.Facetable, true
				}
			}
			require.True(t, found, "the row component carries x-quarry")
			assert.Equal(t, tc.facets, slices.Contains(facetable, "category"), "x-quarry's facetable list")
		})
	}
}

// archivedRow is a row a resource may keep soft-deleted.
type archivedRow struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

// The document offers include_deleted, as a list parameter and a member of
// the list body, exactly where the native document's list.deleted_rows is
// true: a resource whose document says it keeps no deleted rows takes none.
func TestBuild_OffersIncludeDeletedWhereTheDocumentKeepsDeletedRows(t *testing.T) {
	cases := []struct {
		name    string
		opts    []quarry.ResourceOption
		deleted bool
	}{
		{"a deleted column", []quarry.ResourceOption{quarry.DeletedColumn("deleted_at")}, true},
		{"no deleted column", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := quarry.MustDefine[archivedRow]("archived_rows", tc.opts...)
			res, err := def.Bind(providertest.Compile(filter.SQLiteDialect{}))
			require.NoError(t, err)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(reg, res))
			routes, err := exchange.Routes(res, func(context.Context, exchange.Request) (quarry.Scope, error) {
				return quarry.Scope{}, nil
			})
			require.NoError(t, err)
			doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "rows", Version: "1"}, reg, quarryopenapi.Resource("/rows", res, routes))
			require.NoError(t, err)
			requireValidOpenAPI(t, doc)

			native := reg.SchemaFor("archived_rows")
			require.NotNil(t, native)
			require.NotNil(t, native.List)
			assert.Equal(t, &tc.deleted, native.List.DeletedRows, "the native document's list.deleted_rows")
			list := operation(doc, "GET", "/rows")
			require.NotNil(t, list)
			hasParameter := slices.ContainsFunc(list.Parameters, func(p *quarryopenapi.Parameter) bool {
				named := p.In == "query" && p.Name == filter.ParamIncludeDeleted
				return named
			})
			assert.Equal(t, tc.deleted, hasParameter, "the list's include_deleted parameter")
			query := operation(doc, "POST", "/rows/query")
			require.NotNil(t, query)
			require.NotNil(t, query.RequestBody)
			ref := query.RequestBody.Content["application/json"].Schema.Ref
			body := doc.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
			require.NotNil(t, body, "the list body component %s", ref)
			_, hasMember := body.Properties[filter.ParamIncludeDeleted]
			assert.Equal(t, tc.deleted, hasMember, "the list body's include_deleted member")
		})
	}
}

// addressed is a row with a document whose members leave their nil out.
type addressed struct {
	ID      string  `json:"id"                db:"id"       quarry:"filter,sort"`
	Nick    *string `json:"nick,omitempty"    db:"nick"     quarry:"patch"`
	Address address `json:"address,omitempty" db:"address"  quarry:"patch"`
}

type address struct {
	Unit  *string  `json:"unit,omitempty"`
	Lines []string `json:"lines,omitzero"`
}

// A member that leaves its nil out is never null in an answer, in a document
// within the row too, and takes null in each body that writes it.
func TestBuild_AMemberThatLeavesItsNilOutTakesNullInBodiesAlone(t *testing.T) {
	rows, err := quarry.New[addressed](providertest.Compile(filter.SQLiteDialect{}), "addressed")
	require.NoError(t, err)
	routes, err := exchange.Routes(rows, func(context.Context, exchange.Request) (quarry.Scope, error) { return quarry.Scope{}, nil })
	require.NoError(t, err)
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, rows))
	doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "rows", Version: "1"}, reg, quarryopenapi.Resource("/rows", rows, routes))
	require.NoError(t, err)
	requireValidOpenAPI(t, doc)
	for _, tt := range []struct{ suffix, text, list string }{
		{"", `"string"`, `"array"`},
		{"Create", `["string","null"]`, `["array","null"]`},
		{"Replace", `["string","null"]`, `["array","null"]`},
	} {
		t.Run("Addressed"+tt.suffix, func(t *testing.T) {
			schema := doc.Components.Schemas["Addressed"+tt.suffix]
			require.NotNil(t, schema)
			assert.JSONEq(t, tt.text, typesOf(t, schema.Properties["nick"]))
			within := schema.Properties["address"]
			require.NotNil(t, within)
			assert.JSONEq(t, tt.text, typesOf(t, within.Properties["unit"]))
			assert.JSONEq(t, tt.list, typesOf(t, within.Properties["lines"]))
		})
	}
	patched := doc.Components.Schemas["AddressedMergePatch"]
	require.NotNil(t, patched)
	assert.JSONEq(t, `["string","null"]`, typesOf(t, patched.Properties["nick"]), "a merge patch's null clears it")
}

// typesOf is s's type keyword as the document writes it.
func typesOf(t *testing.T, s *quarryopenapi.Schema) string {
	t.Helper()
	require.NotNil(t, s)
	data, err := json.Marshal(s.Type)
	require.NoError(t, err)
	types := string(data)
	return types
}

// page_size's default is the list route's, which the options the routes are
// built with may set.
func TestBuild_PageSizeDefaultsToTheRoutes(t *testing.T) {
	items, err := quarry.New[docOwner](providertest.Compile(filter.SQLiteDialect{}), "owners", quarry.PageSize(20, 100))
	require.NoError(t, err)
	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) { return quarry.Scope{}, nil }
	for _, tt := range []struct {
		name string
		opts []exchange.Option
		want string
	}{
		{"the resource's", nil, "20"},
		{"bounded routes", []exchange.Option{exchange.WithListOptions(quarry.PageBounds(5, 10))}, "5"},
		{"routes of a larger page", []exchange.Option{exchange.WithListOptions(quarry.PageBounds(50, 100))}, "50"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			routes, err := exchange.Routes(items, scopeOf, tt.opts...)
			require.NoError(t, err)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(reg, items))
			doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "owners", Version: "1"}, reg, quarryopenapi.Resource("/owners", items, routes))
			require.NoError(t, err)
			for _, param := range doc.Paths["/owners"].Get.Parameters {
				if param.Name == filter.ParamPageSize {
					assert.JSONEq(t, tt.want, string(param.Schema.Default))
					return
				}
			}
			t.Fatal("the list has no page_size")
		})
	}
}

// include_total offers the totals the schema document names, as a query
// parameter and as a list body's member alike, and states the most rows a
// count reads where the resource bounds it.
func TestBuild_IncludeTotalOffersTheResourcesTotals(t *testing.T) {
	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
		return quarry.Scope{}, nil
	}
	for _, tt := range []struct {
		name  string
		opts  []quarry.Option
		enum  []any
		bound string
	}{
		{name: "every total, counted whole", enum: []any{"exact", "estimated"}},
		{
			name: "estimated alone, counted up to a bound", opts: []quarry.Option{quarry.EstimatedTotalsOnly(), quarry.TotalsUpTo(1000)},
			enum: []any{"estimated"}, bound: "A count reads at most 1000 rows, so a counted total of 1000 means 1000 or more.",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := providertest.Compile(filter.SQLiteDialect{})
			owners, err := quarry.New[docOwner](p, "doc_owners", append([]quarry.Option{quarry.PrimaryKey("id", "name")}, tt.opts...)...)
			require.NoError(t, err)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(reg, owners))
			routes, err := exchange.Routes(owners, scopeOf)
			require.NoError(t, err)
			doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "owners", Version: "1"}, reg, quarryopenapi.Resource("/api/owners", owners, routes))
			require.NoError(t, err)
			requireValidOpenAPI(t, doc)

			list := operation(doc, "GET", "/api/owners")
			require.NotNil(t, list)
			at := slices.IndexFunc(list.Parameters, func(p *quarryopenapi.Parameter) bool {
				named := p.In == "query" && p.Name == filter.ParamIncludeTotal
				return named
			})
			require.GreaterOrEqual(t, at, 0)
			param := list.Parameters[at]
			body := doc.Components.Schemas["DocOwnerListBody"]
			require.NotNil(t, body)
			member := body.Properties[filter.ParamIncludeTotal]
			require.NotNil(t, member)
			for where, got := range map[string]struct {
				enum        []any
				description string
			}{"the parameter": {param.Schema.Enum, param.Description}, "the body member": {member.Enum, member.Description}} {
				assert.Equal(t, tt.enum, got.enum, where)
				assert.True(t, strings.HasPrefix(got.description, "Counts the rows the list matches in page_info.total_count."), where)
				if tt.bound == "" {
					assert.NotContains(t, got.description, "at most", where)
					continue
				}
				assert.True(t, strings.HasSuffix(got.description, tt.bound), "%s: %s", where, got.description)
			}
		})
	}
}

// The validation the tests rely on refuses what the OpenAPI schema
// refuses: another version, an operation with no responses, a schema
// keyword of the wrong type.
func TestValidateOpenAPI_RefusesAnInvalidDocument(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(doc *quarryopenapi.Document)
	}{
		{name: "OpenAPI 3.0", mutate: func(doc *quarryopenapi.Document) { doc.OpenAPI = "3.0.3" }},
		{name: "no responses", mutate: func(doc *quarryopenapi.Document) { doc.Paths["/api/items"].Get.Responses = nil }},
		{name: "negative minLength", mutate: func(doc *quarryopenapi.Document) {
			negative := -1
			doc.Components.Schemas["DocItemRow"].MinLength = &negative
		}},
	}
	api := newDocAPI(t)
	require.NoError(t, validateOpenAPI(t, api.build(t)))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := api.build(t)
			tt.mutate(doc)
			assert.Error(t, validateOpenAPI(t, doc))
		})
	}
}

// Every status an operation answers a refusal with is the one exchange
// answers each of its codes with, and its codes are quarry's.
func TestBuild_RefusalsAnswerExchangeStatuses(t *testing.T) {
	doc := newDocAPI(t).build(t)
	known := make(map[string]bool)
	for _, code := range quarry.Codes() {
		known[code.String()] = true
	}
	require.NotEmpty(t, doc.Components.Responses)
	for name, response := range doc.Components.Responses {
		status, err := strconv.Atoi(name[len(name)-3:])
		require.NoError(t, err, name)
		schema := response.Content["application/json"].Schema
		assert.Equal(t, "#/components/schemas/Problem", schema.Ref)
		codes := schema.Properties["code"].Enum
		require.NotEmpty(t, codes, name)
		for _, code := range codes {
			text := code.(string)
			assert.True(t, known[text], "%s answers %s, no code of quarry's", name, text)
			assert.Equal(t, status, exchange.Status(quarry.Code(text)), "%s answers %s", name, text)
		}
	}
}

// A route that reads a body documents its 415, E2123 alone, with the
// fields exchange lists the media types it reads in: Accept, and
// Accept-Patch for a PATCH or Accept-Post for a POST.
func TestBuild_DocumentsAnUnsupportedMediaTypesFields(t *testing.T) {
	doc := newDocAPI(t).build(t)
	for name, fields := range map[string][]string{
		"Query415":      {"Accept", "Accept-Post"},
		"HttpQuery415":  {"Accept", "Accept-Query"},
		"Create415":     {"Accept", "Accept-Post"},
		"Replace415":    {"Accept"},
		"Update415":     {"Accept", "Accept-Patch"},
		"UpdateMany415": {"Accept", "Accept-Patch"},
	} {
		response, ok := doc.Components.Responses[name]
		require.True(t, ok, "no %s", name)
		assert.Equal(t, []any{"E2123"}, response.Content["application/json"].Schema.Properties["code"].Enum, name)
		assert.ElementsMatch(t, fields, slices.Collect(maps.Keys(response.Headers)), name)
	}
}

// Refusals adds the application's codes to every operation's response of
// their status, beside quarry's, and Build refuses a refusal no problem
// answers.
func TestBuild_AddsTheApplicationsRefusals(t *testing.T) {
	api := newDocAPI(t)
	challenge := map[string]*quarryopenapi.Header{"WWW-Authenticate": {Schema: &quarryopenapi.Schema{Type: quarryopenapi.Types{"string"}}}}
	doc := api.build(t, quarryopenapi.Refusals(
		quarryopenapi.Refusal{Status: http.StatusUnauthorized, Code: "E4010", Message: "no valid bearer token", Headers: challenge},
		quarryopenapi.Refusal{Status: http.StatusInternalServerError, Code: "E5001", Message: "internal error"},
	))
	requireValidOpenAPI(t, doc)
	for path, item := range doc.Paths {
		for _, op := range []*quarryopenapi.Operation{item.Get, item.Put, item.Post, item.Delete, item.Patch, item.AdditionalOperations["QUERY"]} {
			if op == nil {
				continue
			}
			unauthorized := op.Responses["401"]
			require.NotNil(t, unauthorized, "%s %s", path, op.OperationID)
			response := doc.Components.Responses[strings.TrimPrefix(unauthorized.Ref, "#/components/responses/")]
			require.NotNil(t, response)
			assert.Contains(t, response.Headers, "WWW-Authenticate")
		}
	}
	failed := doc.Components.Responses["List500"]
	require.NotNil(t, failed)
	assert.ElementsMatch(t, []any{"E2122", "E5001"}, failed.Content["application/json"].Schema.Properties["code"].Enum)

	for _, refusal := range []quarryopenapi.Refusal{{Status: 200, Code: "E4001"}, {Status: 400, Code: "bad"}} {
		_, err := quarryopenapi.Build(quarryopenapi.Info{Title: "items", Version: "1"}, api.reg, quarryopenapi.Refusals(refusal))
		assert.ErrorIs(t, err, quarryopenapi.ErrBuild)
	}
}

// Build refuses parts it cannot describe, naming what is wrong.
func TestBuild_RefusesWhatItCannotDescribe(t *testing.T) {
	api := newDocAPI(t)
	info := quarryopenapi.Info{Title: "items", Version: "1"}
	tests := []struct {
		name  string
		info  quarryopenapi.Info
		reg   *quarry.SchemaRegistry
		parts []quarryopenapi.Part
		want  string
	}{
		{name: "untitled", info: quarryopenapi.Info{Version: "1"}, reg: api.reg, want: "title"},
		{name: "no registry", info: info, want: "registry"},
		{
			name: "unregistered", info: info, reg: quarry.NewSchemaRegistry(),
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/items", api.items, api.itemRoutes)}, want: "no schema document of doc_items",
		},
		{
			name: "mounted twice", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/a", api.items, api.itemRoutes), quarryopenapi.Resource("/b", api.items, api.itemRoutes)}, want: "mounted twice",
		},
		{
			name: "named alike", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{
				quarryopenapi.Resource("/a", api.items, api.itemRoutes, quarryopenapi.Named("Thing")),
				quarryopenapi.Resource("/b", api.owners, api.ownerRoutes, quarryopenapi.Named("ThingFilter")),
			},
			want: "name the resource with Named",
		},
		{
			name: "duplicate operation ID", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{
				quarryopenapi.Resource("/a", api.items, api.itemRoutes, quarryopenapi.Named("Product")),
				quarryopenapi.Resource("/b", api.owners, api.ownerRoutes, quarryopenapi.Named("ManyProduct")),
			},
			want: "operationId",
		},
		{
			name: "named as a shared component", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/a", api.items, api.itemRoutes, quarryopenapi.Named("Problem"))},
			want:  "every document",
		},
		{
			name: "no identifier", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/a", api.items, api.itemRoutes, quarryopenapi.Named("doc-items"))},
			want:  "no identifier",
		},
		{
			name: "routed twice", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/a", api.items, api.itemRoutes), quarryopenapi.Resource("/a", api.owners, slices.Clone(api.itemRoutes[:1]))},
			want:  "routed twice",
		},
		{
			name: "no route of exchange's", info: info, reg: api.reg,
			parts: []quarryopenapi.Part{quarryopenapi.Resource("/a", api.items, []exchange.Route{{Operation: quarry.OperationList, Method: "PUT", Path: "x"}})},
			want:  "no route of exchange.Routes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := quarryopenapi.Build(tt.info, tt.reg, tt.parts...)
			require.ErrorIs(t, err, quarryopenapi.ErrBuild)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// Handler serves the document with an ETag of its content, answers 304
// while If-None-Match names it, 412 when If-Match names another, and
// refuses a method other than GET and HEAD.
func TestHandler_ServesTheDocument(t *testing.T) {
	doc := newDocAPI(t).build(t)
	h, err := quarryopenapi.Handler(doc)
	require.NoError(t, err)
	serve := func(method string, header http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, "/openapi.json", nil)
		maps.Copy(req.Header, header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	got := serve(http.MethodGet, nil)
	require.Equal(t, http.StatusOK, got.Code)
	assert.Equal(t, quarryopenapi.DocumentMediaType, got.Header().Get("Content-Type"))
	etag := got.Header().Get("ETag")
	require.NotEmpty(t, etag)
	var served quarryopenapi.Document
	require.NoError(t, json.Unmarshal(got.Body.Bytes(), &served))
	assert.Equal(t, doc.Info, served.Info)
	again, err := json.Marshal(&served)
	require.NoError(t, err)
	assert.JSONEq(t, got.Body.String(), string(again), "the document reads back as it was written")

	assert.Equal(t, http.StatusNotModified, serve(http.MethodGet, http.Header{"If-None-Match": {etag}}).Code)
	assert.Equal(t, http.StatusOK, serve(http.MethodGet, http.Header{"If-None-Match": {`"other"`}}).Code)
	refused := serve(http.MethodGet, http.Header{"If-Match": {`"other"`}})
	assert.Equal(t, http.StatusPreconditionFailed, refused.Code)
	problem := client.DecodeError(refused.Code, refused.Body.Bytes())
	assert.Equal(t, client.Code(exchange.ECodePreconditionFailed.String()), problem.Code)
	head := serve(http.MethodHead, nil)
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Equal(t, etag, head.Header().Get("ETag"))
	post := serve(http.MethodPost, nil)
	assert.Equal(t, http.StatusMethodNotAllowed, post.Code)
	assert.Equal(t, "GET, HEAD", post.Header().Get("Allow"))

	other := newDocAPI(t).build(t)
	other.Info.Version = "2"
	h2, err := quarryopenapi.Handler(other)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	h2.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/openapi.json", nil))
	assert.NotEqual(t, etag, rec.Header().Get("ETag"), "another document has another ETag")
}
