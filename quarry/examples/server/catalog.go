package main

import (
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
)

// Product is the resource the example serves: its tags declare what
// clients may filter, sort, facet, search and patch. Every product belongs
// to a tenant, which the tenant floor (quarry.TenantColumn) holds each
// request to and the wire never carries, and to one of its tenant's
// suppliers.
type Product struct {
	ID         string         `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   string         `json:"-"           db:"tenant_id"`
	SupplierID string         `json:"supplier_id" db:"supplier_id" quarry:"filter,facet" facet:"terms:10" label:"Supplier"`
	Name       string         `json:"name"        db:"name"        quarry:"filter,sort,patch" filter_ops:"eq,ilike,contains" label:"Name"`
	Category   string         `json:"category"    db:"category"    quarry:"filter,facet,patch" facet:"terms:10" enum:"electronics,clothing,books,home" label:"Category"`
	Price      float64        `json:"price"       db:"price"       quarry:"filter,sort,facet,patch" filter_ops:"gte,lte" facet:"range:0-50,50-100,100+" label:"Price"`
	Labels     map[string]any `json:"labels"      db:"labels"      quarry:"filter,patch" indexed:"true"`
	CreatedAt  time.Time      `json:"created_at"  db:"created_at"  quarry:"filter,sort" sort_default:"desc"`
}

// Supplier is a tenant's supplier, which a product belongs to: a list
// filters products by their supplier's fields through the supplier
// relation.
type Supplier struct {
	ID       string `json:"id"      db:"id"         quarry:"filter,sort"`
	TenantID string `json:"-"       db:"tenant_id"`
	Name     string `json:"name"    db:"name"       quarry:"filter,sort" label:"Name"`
	Country  string `json:"country" db:"country"    quarry:"filter,facet" facet:"terms:10" label:"Country"`
}

const (
	// productsPath is the products collection; one product is below it.
	productsPath    = "/api/products"
	defaultPageSize = 25
	maxPageSize     = 100
	// maxPatchIDs bounds a batch patch as maxPageSize bounds a list page:
	// the answer carries every updated row.
	maxPatchIDs = maxPageSize
	// tenantColumn is the column holding each row's tenant.
	tenantColumn = "tenant_id"
)

// catalog is the example's resources, built once on one provider: every
// handler and every test serves these declarations, on every provider.
type catalog struct {
	products  *quarry.Resource[Product]
	suppliers *quarry.Resource[Supplier]
}

// newCatalog declares the resources on p, which they run on for their
// whole life: suppliers, and products related to them by supplier_id
// (`{"supplier":{"$is":{"country":"DE"}}}`). Both are tenant-scoped, so a
// relation reaches only the request's tenant's suppliers.
func newCatalog(p *quarry.Provider) (catalog, error) {
	suppliers, err := quarry.New[Supplier](p, "suppliers", quarry.TenantColumn(tenantColumn))
	if err != nil {
		return catalog{}, fmt.Errorf("suppliers resource: %w", err)
	}
	// The verbs the server routes: lists, facets and patches. A batch patch
	// reaches at most maxPatchIDs products.
	products, err := quarry.New[Product](p, "products", quarry.TenantColumn(tenantColumn), quarry.PageSize(defaultPageSize, maxPageSize),
		quarry.Operations(quarry.OperationList, quarry.OperationFacets, quarry.OperationUpdate), quarry.WriteLimits(quarry.Limits{MaxRows: maxPatchIDs}))
	if err != nil {
		return catalog{}, fmt.Errorf("products resource: %w", err)
	}
	err = products.Relate("supplier", quarry.BelongsTo(suppliers, "supplier_id"))
	if err != nil {
		return catalog{}, fmt.Errorf("products resource: supplier relation: %w", err)
	}
	c := catalog{products: products, suppliers: suppliers}
	return c, nil
}
