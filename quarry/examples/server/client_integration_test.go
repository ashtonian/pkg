//go:build integration

package main

// The Go resource client (quarry/client/quarryclient) against the example's
// routes on every backend: what a generated Go SDK sends and reads.

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/client/quarryclient"
)

// productPatch is the products' merge patch, as a generator emits it.
type productPatch struct {
	Name     client.Nullable[string]         `json:"name,omitzero"`
	Category client.Nullable[string]         `json:"category,omitzero"`
	Price    client.Nullable[float64]        `json:"price,omitzero"`
	Labels   client.Nullable[map[string]any] `json:"labels,omitzero"`
}

// newProduct is the products' create body, as a generator emits it from the
// schema document's create section: each member a create requires as its
// value, and the labels, which a create may leave to their default, a
// Nullable left out while unset.
type newProduct struct {
	ID         string                          `json:"id"`
	SupplierID string                          `json:"supplier_id"`
	Name       string                          `json:"name"`
	Category   string                          `json:"category"`
	Price      float64                         `json:"price"`
	Labels     client.Nullable[map[string]any] `json:"labels,omitzero"`
}

// linenShirt is a product no seed holds.
func linenShirt() newProduct {
	shirt := newProduct{ID: "p14", SupplierID: "s02", Name: "Linen Shirt", Category: "clothing", Price: 35}
	return shirt
}

// productFields is the products' catalog, as a generator emits it.
type productFields struct {
	Name      client.SortableText[Product]
	Category  client.Field[Product, string]
	Price     client.SortableOrdered[Product, float64]
	CreatedAt client.SortableTime[Product]
}

func productCatalog() productFields {
	fields := productFields{
		Name:      client.NewSortableText[Product]("name"),
		Category:  client.NewField[Product, string]("category"),
		Price:     client.NewSortableOrdered[Product, float64]("price"),
		CreatedAt: client.NewSortableTime[Product]("created_at"),
	}
	return fields
}

// apiAt is the API of the example at srv below path, with cfg's other
// settings, its requests carrying srv's credential.
func apiAt(t *testing.T, srv *apiServer, path string, cfg quarryclient.Config) *quarryclient.API {
	t.Helper()
	cfg.BaseURL = srv.URL + path
	httpClient := srv.httpClient()
	httpClient.Timeout = 10 * time.Second
	api, err := quarryclient.NewAPI(cfg, httpClient)
	require.NoError(t, err)
	return api
}

// productsAt is the products collection of the example at srv, the API at
// its /api with cfg's other settings.
func productsAt(t *testing.T, srv *apiServer, cfg quarryclient.Config) *quarryclient.Client[Product, newProduct, productPatch] {
	t.Helper()
	products, err := quarryclient.NewClient[Product, newProduct, productPatch](apiAt(t, srv, "/api", cfg), "products")
	require.NoError(t, err)
	return products
}

// An application loads the client's settings with its own, through
// pkg/config: the defaults fill what the source leaves out.
func TestClient_ConfigLoadsThroughPkgConfig(t *testing.T) {
	srv := sqliteBackend().server(t)
	cfg, err := config.Decode[quarryclient.Config](t.Context(), map[string]any{"base_url": srv.URL + "/api", "max_url_length": 2048})
	require.NoError(t, err)
	assert.Equal(t, quarryclient.Config{BaseURL: srv.URL + "/api", MaxURLLength: 2048, ListBodyMethod: http.MethodPost, MaxResponseBytes: 10 << 20}, *cfg)
	api, err := quarryclient.NewAPI(*cfg, srv.httpClient())
	require.NoError(t, err)
	products, err := quarryclient.NewClient[Product, newProduct, productPatch](api, "products")
	require.NoError(t, err)
	page, err := products.List(t.Context(), client.ListParams[Product]{PageSize: 1})
	require.NoError(t, err)
	assert.Len(t, page.Items, 1)

	_, err = config.Decode[quarryclient.Config](t.Context(), map[string]any{})
	require.Error(t, err, "the base URL is required")
	assert.Contains(t, err.Error(), "base_url")
	_, err = config.Decode[quarryclient.Config](t.Context(), map[string]any{"base_url": "http://127.0.0.1", "max_url_length": -1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "max_url_length")
	_, err = config.Decode[quarryclient.Config](t.Context(), map[string]any{"base_url": "http://127.0.0.1", "list_body_method": "PUT"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list_body_method")
}

// listTransports are the configurations that send a list by GET, and its
// body by POST and by QUERY.
func listTransports() map[string]quarryclient.Config {
	transports := map[string]quarryclient.Config{
		"GET":   {},
		"POST":  {MaxURLLength: 1},
		"QUERY": {MaxURLLength: 1, ListBodyMethod: "QUERY"},
	}
	return transports
}

// A walk follows the server's cursors to the last page on each transport,
// and the cursor of one transport's page continues the walk on every other.
func TestClient_WalksThePagesOnEachTransport(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		f := productCatalog()
		params := client.ListParams[Product]{Filter: f.Category.Eq("books"), Sort: client.Sort[Product]{f.Price.Desc()}, PageSize: 2, IncludeTotal: client.TotalExact}
		for method, cfg := range listTransports() {
			products := productsAt(t, srv, cfg)
			var names []string
			for page, err := range products.Pages(t.Context(), params) {
				require.NoError(t, err)
				require.NotNil(t, page.PageInfo.TotalCount)
				assert.Equal(t, int64(3), *page.PageInfo.TotalCount)
				for _, p := range page.Items {
					names = append(names, p.Name)
				}
			}
			assert.Equal(t, []string{"Go Programming", "Clean Code", "Design Patterns"}, names, method)

			first, err := products.List(t.Context(), params)
			require.NoError(t, err)
			next := params
			next.Cursor = first.PageInfo.EndCursor
			for other, cfg := range listTransports() {
				second, err := productsAt(t, srv, cfg).List(t.Context(), next)
				require.NoError(t, err)
				require.Len(t, second.Items, 1)
				assert.Equal(t, "Design Patterns", second.Items[0].Name, "a %s page's cursor, continued by %s", method, other)
				assert.False(t, second.PageInfo.HasNextPage)
			}
		}
	})
}

func TestClient_CountsFacets(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		products := productsAt(t, srv, quarryclient.Config{})
		f := productCatalog()
		counts, err := products.Facets(t.Context(), quarryclient.FacetParams[Product]{Facets: []string{"category"}, Filter: f.Price.Lte(50)})
		require.NoError(t, err)
		assert.Equal(t, []client.FacetBucket{{Key: "books", Count: 3}, {Key: "electronics", Count: 2}, {Key: "clothing", Count: 1}}, counts.Facets["category"])

		page, err := products.List(t.Context(), client.ListParams[Product]{Filter: f.Price.Lte(50), Facets: []string{"category"}, PageSize: 1})
		require.NoError(t, err)
		assert.Equal(t, counts.Facets, page.Facets, "a page carries the counts of the whole matched population")

		for method, cfg := range listTransports() {
			same, err := productsAt(t, srv, cfg).Facets(t.Context(), quarryclient.FacetParams[Product]{Facets: []string{"category"}, Filter: f.Price.Lte(50)})
			require.NoError(t, err)
			assert.Equal(t, counts, same, method)
		}
	})
}

func TestClient_PatchesProducts(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		products := productsAt(t, b.server(t), quarryclient.Config{})
		ctx := t.Context()

		one, err := products.Patch(ctx, quarryclient.Key{"p01"}, productPatch{Price: client.Set(999.0), Labels: client.Set(map[string]any{"sale": "summer"})})
		require.NoError(t, err)
		require.Len(t, one.Updated, 1)
		assert.InDelta(t, 999.0, one.Updated[0].Price, 0)
		assert.Equal(t, map[string]any{"brand": "zephyr", "refurb": false, "sale": "summer"}, one.Updated[0].Labels, "a merge patch keeps the document's siblings")

		ops, err := products.PatchOps(ctx, quarryclient.Key{"p02"}, []client.Operation{client.Replace("/name", "Silent Mouse")})
		require.NoError(t, err)
		require.Len(t, ops.Updated, 1)
		assert.Equal(t, "Silent Mouse", ops.Updated[0].Name)

		many, err := products.PatchMany(ctx, []any{"p03", "nope"}, productPatch{Category: client.Set("home")})
		require.NoError(t, err)
		require.Len(t, many.Updated, 1)
		assert.Equal(t, "home", many.Updated[0].Category)
		require.Len(t, many.Failed, 1)
		assert.Equal(t, client.Failure{ID: "nope", Code: string(client.CodeNotFound), Error: "the scope reaches no row with key nope"}, many.Failed[0])

		_, err = products.Patch(ctx, quarryclient.Key{"nope"}, productPatch{Price: client.Set(1.0)})
		refused, ok := errors.AsType[*client.Error](err)
		require.True(t, ok, "%v is a *client.Error", err)
		assert.Equal(t, http.StatusNotFound, refused.Status)
		assert.Equal(t, client.CodeNotFound, refused.Code)

		_, err = products.Patch(ctx, quarryclient.Key{"p01"}, productPatch{Category: client.Set("toys")})
		assert.ErrorIs(t, err, client.CodePatchValueInvalid)
	})
}

func TestClient_ReadsSchemasAndCodedErrors(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		products := productsAt(t, srv, quarryclient.Config{})
		ctx := t.Context()

		doc, err := products.Schema(ctx)
		require.NoError(t, err)
		assert.Equal(t, "products", doc.Resource)
		assert.Equal(t, []string{"id"}, doc.Key)
		assert.Contains(t, doc.Filter.Fields["name"].Operators, "ilike")

		_, err = products.List(ctx, client.ListParams[Product]{Filter: client.NewField[Product, string]("colour").Eq("red")})
		require.ErrorIs(t, err, client.CodeUnknownField)
		_, err = products.List(ctx, client.ListParams[Product]{Filter: productCatalog().Name.Gt("a")})
		require.ErrorIs(t, err, client.CodeInvalidOperator)

		list, err := apiAt(t, srv, "/api", quarryclient.Config{}).Schemas(ctx)
		require.NoError(t, err)
		require.Len(t, list.Schemas, 2, "the products and the suppliers")
		assert.Equal(t, doc, list.Schemas[0])
		assert.Equal(t, "suppliers", list.Schemas[1].Resource)
		assert.Equal(t, []string{"list", "facets", "get", "create", "replace", "update", "delete", "restore"}, doc.Operations)
		assert.Empty(t, list.Schemas[1].Operations, "no route serves the suppliers")
		gadgets, err := quarryclient.NewClient[Product, newProduct, productPatch](apiAt(t, srv, "/api", quarryclient.Config{}), "products", quarryclient.WithSchemaName("gadgets"))
		require.NoError(t, err)
		_, err = gadgets.Schema(ctx)
		require.ErrorIs(t, err, client.CodeSchemaNotFound, "no resource is registered as gadgets")

		// The application's own routes go through Do: the readiness probe,
		// and a route the example does not serve.
		var ready readyAnswer
		require.NoError(t, apiAt(t, srv, "", quarryclient.Config{}).Do(ctx, http.MethodGet, quarryclient.Call{Path: "readyz"}, &ready))
		assert.Equal(t, "ready", ready.Status)
		err = products.Do(ctx, http.MethodPut, nil, quarryclient.Call{}, nil)
		refused, ok := errors.AsType[*client.Error](err)
		require.True(t, ok, "%v is a *client.Error", err)
		assert.Equal(t, http.StatusMethodNotAllowed, refused.Status)
	})
}

// The typed methods read and write one row as the routes serve it: the
// product's version as each answer's ETag, a write held to the tag it
// names, and a refusal the *client.Error of its code.
func TestClient_ReadsAndWritesRows(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := t.Context()
		products := productsAt(t, b.server(t), quarryclient.Config{})
		key := quarryclient.Key{"p14"}

		made, err := products.Create(ctx, linenShirt())
		require.NoError(t, err)
		assert.Equal(t, `"1"`, made.ETag)
		assert.Equal(t, "/api/products/p14", made.Location)
		require.Len(t, made.Created, 1)
		assert.Equal(t, map[string]any{}, made.Created[0].Labels, "labels left out take their default")

		row, err := products.Get(ctx, key, client.GetParams{})
		require.NoError(t, err)
		assert.Equal(t, made.ETag, row.ETag)
		assert.Equal(t, "Linen Shirt", row.Item.Name)

		changed := row.Item
		changed.Price = 32
		replaced, err := products.Replace(ctx, key, changed, quarryclient.IfMatch(row.ETag))
		require.NoError(t, err)
		assert.Equal(t, `"2"`, replaced.ETag)
		require.Len(t, replaced.Updated, 1)
		assert.InDelta(t, 32.0, replaced.Updated[0].Price, 0)

		_, err = products.Patch(ctx, key, productPatch{Price: client.Set(1.0)}, quarryclient.IfMatch(row.ETag))
		require.ErrorIs(t, err, client.CodePreconditionFailed)
		var stale *client.Error
		require.ErrorAs(t, err, &stale)
		assert.Equal(t, http.StatusPreconditionFailed, stale.Status)

		moved := replaced.Updated[0]
		moved.SupplierID = "s01"
		_, err = products.Replace(ctx, key, moved)
		require.ErrorIs(t, err, client.CodeStoredValueDiffers, "the supplier is named once, at creation")
		_, err = products.Create(ctx, linenShirt())
		require.ErrorIs(t, err, client.CodeConflict)

		gone, err := products.Delete(ctx, key, quarryclient.IfMatch(replaced.ETag))
		require.NoError(t, err)
		require.Len(t, gone.Deleted, 1)
		assert.NotNil(t, gone.Deleted[0].DeletedAt)
		_, err = products.Get(ctx, key, client.GetParams{})
		require.ErrorIs(t, err, client.CodeNotFound)

		back, err := products.Restore(ctx, key)
		require.NoError(t, err)
		require.Len(t, back.Updated, 1)
		assert.Nil(t, back.Updated[0].DeletedAt)
		assert.InDelta(t, 32.0, back.Updated[0].Price, 0, "the row comes back as the delete left it")
	})
}

// A row read through the client, changed and sent back whole keeps the
// numbers of its labels, which the replace writes as they were.
func TestClient_AReplaceKeepsALabelsDigits(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := t.Context()
		products := productsAt(t, b.server(t), quarryclient.Config{})
		key := quarryclient.Key{"p02"}
		labels := map[string]any{"brand": "zephyr", "serial": json.Number("9007199254740993"), "ratio": json.Number("0.1234567890123456789")}

		patched, err := products.Patch(ctx, key, productPatch{Labels: client.Set(labels)})
		require.NoError(t, err)
		require.Len(t, patched.Updated, 1)
		assert.Equal(t, labels, patched.Updated[0].Labels)

		row, err := products.Get(ctx, key, client.GetParams{})
		require.NoError(t, err)
		changed := row.Item
		changed.Price = 32
		_, err = products.Replace(ctx, key, changed, quarryclient.IfMatch(row.ETag))
		require.NoError(t, err)

		var stored struct {
			Labels json.RawMessage `json:"labels"`
		}
		err = products.Do(ctx, http.MethodGet, key, quarryclient.Call{}, &stored)
		require.NoError(t, err)
		assert.Contains(t, string(stored.Labels), "9007199254740993")
		assert.Contains(t, string(stored.Labels), "0.1234567890123456789")
	})
}

// A batch create writes every row or none, and its answer names no one
// row's state; a batch delete reports each key that reached no row.
func TestClient_WritesBatches(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		ctx := t.Context()
		products := productsAt(t, b.server(t), quarryclient.Config{})

		made, err := products.CreateMany(ctx, []newProduct{
			{ID: "p15", SupplierID: "s01", Name: "Kettle", Category: "home", Price: 25},
			{ID: "p16", SupplierID: "s03", Name: "Notebook", Category: "books", Price: 4.5, Labels: client.Set(map[string]any{"paper": "recycled"})},
		})
		require.NoError(t, err)
		assert.Empty(t, made.ETag)
		assert.Empty(t, made.Location)
		require.Len(t, made.Created, 2)
		assert.Equal(t, map[string]any{"paper": "recycled"}, made.Created[1].Labels)

		_, err = products.CreateMany(ctx, []newProduct{
			{ID: "p17", SupplierID: "s01", Name: "Mug", Category: "home", Price: 9},
			{ID: "p15", SupplierID: "s01", Name: "Kettle", Category: "home", Price: 25},
		})
		require.ErrorIs(t, err, client.CodeConflict)
		_, err = products.Get(ctx, quarryclient.Key{"p17"}, client.GetParams{})
		require.ErrorIs(t, err, client.CodeNotFound, "a refused batch writes none of its rows")

		deleted, err := products.DeleteMany(ctx, []any{"p15", "zz"})
		require.NoError(t, err)
		require.Len(t, deleted.Deleted, 1)
		assert.Equal(t, "p15", deleted.Deleted[0].ID)
		require.Len(t, deleted.Failed, 1)
		assert.Equal(t, "zz", deleted.Failed[0].ID)
		assert.Equal(t, string(client.CodeNotFound), deleted.Failed[0].Code)
	})
}
