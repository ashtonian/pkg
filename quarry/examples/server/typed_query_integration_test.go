//go:build integration

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/examples/server/internal/catalog/productsq"
	"github.com/ashtonian/pkg/quarry/examples/server/internal/catalog/suppliersq"
)

func TestCatalog_TypedQueries(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		db := b.open(t)
		products := db.products
		ctx := t.Context()
		scope := quarry.Scope{Tenant: tenantAcme}
		laptop := products.Query().Where(productsq.Name.Eq("Gaming Laptop"))
		for _, tt := range []struct {
			country string
			matches bool
		}{{"DE", true}, {"FR", false}} {
			t.Run(tt.country, func(t *testing.T) {
				country := suppliersq.Country.Eq(tt.country)
				predicate := productsq.Supplier.Is(country)
				_, found, readErr := laptop.Where(predicate).First(ctx, scope)
				require.NoError(t, readErr)
				assert.Equal(t, tt.matches, found)
			})
		}
		books := products.Query().Where(productsq.Category.Eq("books")).OrderBy(productsq.Price.Desc())
		type summary struct {
			Name string `json:"name"`
		}
		page, err := books.Take(2).Into[summary]().Page(ctx, scope)
		require.NoError(t, err)
		require.Equal(t, []summary{{"Go Programming"}, {"Clean Code"}}, page.Items)
		omitted := books.Where(productsq.Name.OptionalEq(nil))
		total, err := omitted.Count(ctx, scope)
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: 3}, total)
		empty := ""
		matchingEmpty := books.Where(productsq.Name.OptionalEq(&empty))
		zero, err := matchingEmpty.Count(ctx, scope)
		require.NoError(t, err)
		assert.Zero(t, zero.N)
		buckets, err := books.Facet(ctx, scope, productsq.Category)
		require.NoError(t, err)
		assert.Equal(t, []quarry.Bucket[string]{{Key: "books", Count: 3}}, buckets)
		ranges, err := books.Facet(ctx, scope, productsq.Price)
		require.NoError(t, err)
		require.NotEmpty(t, ranges)
		patch := productsq.Patch{Category: client.Set("home")}
		result, err := products.Update(ctx, quarry.Merge(patch), quarry.Matching(books), scope)
		require.NoError(t, err)
		require.Len(t, result.Changed, 3)
	})
}
