package main

import (
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/examples/server/internal/catalogmodel"
)

// Product and Supplier are the resources' rows, declared in catalogmodel so
// the generator reads the declarations the server binds.
type (
	Product  = catalogmodel.Product
	Supplier = catalogmodel.Supplier
)

const (
	// productsPath is the products collection; one product is below it.
	productsPath = "/api/products"
	// maxBatchRows bounds a batch create, patch or delete.
	maxBatchRows = catalogmodel.MaxBatchRows
)

// catalog is the example's resources, built once on one provider: every
// handler and every test serves these declarations, on every provider.
type catalog struct {
	products  *quarry.Resource[Product]
	suppliers *quarry.Resource[Supplier]
}

// newCatalog binds the resources (catalogmodel.Define) on p, which they run
// on for their whole life, complete: nothing changes them after. now is the
// resources' clock, which stamps a product's creation and deletion times.
func newCatalog(p *quarry.Provider, now func() time.Time) (catalog, error) {
	defs, err := catalogmodel.Define()
	if err != nil {
		return catalog{}, err
	}
	clock := quarry.WithClock(now)
	bound, err := defs.Model.Bind(p, clock)
	if err != nil {
		err = fmt.Errorf("binding the catalog: %w", err)
		return catalog{}, err
	}
	products := quarry.Of(bound, defs.Products)
	suppliers := quarry.Of(bound, defs.Suppliers)
	c := catalog{products: products, suppliers: suppliers}
	return c, nil
}
