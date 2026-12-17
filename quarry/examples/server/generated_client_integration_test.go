//go:build integration

package main

// A client oapi-codegen generates from the OpenAPI document the server
// serves (internal/productsapi), against the server: what a client in a
// language quarry has no SDK for gets from the document alone.

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/examples/server/internal/productsapi"
)

// generatedClient is the generated client of srv, its requests carrying
// srv's credential.
func generatedClient(t *testing.T, srv *apiServer) *productsapi.ClientWithResponses {
	t.Helper()
	c, err := productsapi.NewClientWithResponses(srv.URL, productsapi.WithHTTPClient(srv.httpClient()))
	require.NoError(t, err)
	return c
}

// The generated client lists a page of products by a JSON filter and the
// flat filters, walks to the next page by its cursor, in the query string
// and in a body, creates a product and merge-patches it, each answer decoded
// into the generated types.
func TestGeneratedClient_ListsCreatesAndPatches(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		c := generatedClient(t, srv)
		ctx := t.Context()

		pageSize := 2
		clothing := productsapi.ListProductParamsCategoryNe("clothing")
		params := &productsapi.ListProductParams{PageSize: &pageSize, CategoryNe: &clothing}
		first, err := c.ListProductWithResponse(ctx, params)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, first.StatusCode(), string(first.Body))
		require.NotNil(t, first.JSON200)
		require.Len(t, first.JSON200.Items, pageSize)
		for _, item := range first.JSON200.Items {
			require.NotNil(t, item.Category)
			assert.NotEqual(t, "clothing", *item.Category)
		}
		require.True(t, first.JSON200.PageInfo.HasNextPage)
		require.NotNil(t, first.JSON200.PageInfo.EndCursor)

		params.Cursor = first.JSON200.PageInfo.EndCursor
		second, err := c.ListProductWithResponse(ctx, params)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, second.StatusCode(), string(second.Body))
		require.NotNil(t, second.JSON200)
		require.NotEmpty(t, second.JSON200.Items)
		assert.NotEqual(t, *first.JSON200.Items[0].Id, *second.JSON200.Items[0].Id)

		// A body takes no flat filter, so the walk it continues has none.
		plain, err := c.ListProductWithResponse(ctx, &productsapi.ListProductParams{PageSize: &pageSize})
		require.NoError(t, err)
		require.NotNil(t, plain.JSON200, string(plain.Body))
		cursor := plain.JSON200.PageInfo.EndCursor
		byGet, err := c.ListProductWithResponse(ctx, &productsapi.ListProductParams{PageSize: &pageSize, Cursor: cursor})
		require.NoError(t, err)
		require.NotNil(t, byGet.JSON200, string(byGet.Body))
		require.NotEmpty(t, byGet.JSON200.Items)
		byBody, err := c.QueryProductWithResponse(ctx, nil, productsapi.ProductListBody{PageSize: &pageSize, Cursor: cursor})
		require.NoError(t, err)
		require.NotNil(t, byBody.JSON200, string(byBody.Body))
		assert.Equal(t, byGet.JSON200, byBody.JSON200, "a GET page's cursor continues in a body")

		var cheap productsapi.ProductFilter
		ceiling := 20.0
		cheap.Price = &struct {
			Gte *float64 `json:"$gte,omitempty"`
			Lte *float64 `json:"$lte,omitempty"`
		}{Lte: &ceiling}
		filtered, err := c.ListProductWithResponse(ctx, &productsapi.ListProductParams{Filter: &cheap})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, filtered.StatusCode(), string(filtered.Body))
		require.NotNil(t, filtered.JSON200)
		require.NotEmpty(t, filtered.JSON200.Items)
		for _, item := range filtered.JSON200.Items {
			assert.LessOrEqual(t, *item.Price, ceiling)
		}

		shirt := linenShirt()
		var body productsapi.CreateProductJSONBody
		require.NoError(t, body.FromProductCreate(productsapi.ProductCreate{
			Id: shirt.ID, SupplierId: shirt.SupplierID, Name: shirt.Name,
			Category: productsapi.ProductCreateCategory(shirt.Category), Price: shirt.Price,
		}))
		created, err := c.CreateProductWithResponse(ctx, nil, productsapi.CreateProductJSONRequestBody(body))
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, created.StatusCode(), string(created.Body))
		require.NotNil(t, created.JSON201)
		require.Len(t, created.JSON201.Created, 1)
		row := created.JSON201.Created[0]
		assert.Equal(t, shirt.ID, *row.Id)
		require.NotNil(t, row.Labels, "a create that leaves labels out gets their default")
		assert.Empty(t, *row.Labels)
		require.NotNil(t, created.Headers201)
		require.NotNil(t, created.Headers201.Location)
		assert.Equal(t, productsPath+"/"+shirt.ID, *created.Headers201.Location)

		price := 39.5
		patched, err := c.UpdateProductWithApplicationMergePatchPlusJSONBodyWithResponse(ctx, shirt.ID, nil,
			productsapi.ProductMergePatch{Price: &price})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, patched.StatusCode(), string(patched.Body))
		require.NotNil(t, patched.JSON200)
		require.Len(t, patched.JSON200.Updated, 1)
		assert.InDelta(t, price, *patched.JSON200.Updated[0].Price, 0)

		got, err := c.GetProductWithResponse(ctx, shirt.ID, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))
		require.NotNil(t, got.JSON200)
		assert.InDelta(t, price, *got.JSON200.Price, 0)
		assert.Equal(t, shirt.Name, *got.JSON200.Name)

		missing, err := c.GetProductWithResponse(ctx, "no-such-product", nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusNotFound, missing.StatusCode())
		require.NotNil(t, missing.JSON404)
		assert.Equal(t, "E2101", string(missing.JSON404.Code))
	})
}
