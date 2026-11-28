package main

import (
	"fmt"
	"time"

	"github.com/ashtonian/pkg/parse"
)

// Product is the resource the example serves: its tags declare what
// clients may filter, sort, facet, search and patch. Every product belongs
// to a tenant, which the tenant floor (parse.TenantColumn) holds each
// request to and the wire never carries, and to one of its tenant's
// suppliers.
type Product struct {
	ID         string         `json:"id"          db:"id"          parse:"filter,sort"`
	TenantID   string         `json:"-"           db:"tenant_id"`
	SupplierID string         `json:"supplier_id" db:"supplier_id" parse:"filter,facet" facet:"terms:10" label:"Supplier"`
	Name       string         `json:"name"        db:"name"        parse:"filter,sort,patch" filter_ops:"eq,ilike,contains" label:"Name"`
	Category   string         `json:"category"    db:"category"    parse:"filter,facet,patch" facet:"terms:10" enum:"electronics,clothing,books,home" label:"Category"`
	Price      float64        `json:"price"       db:"price"       parse:"filter,sort,facet,patch" filter_ops:"gte,lte" facet:"range:0-50,50-100,100+" label:"Price"`
	Labels     map[string]any `json:"labels"      db:"labels"      parse:"filter,patch" indexed:"true"`
	CreatedAt  time.Time      `json:"created_at"  db:"created_at"  parse:"filter,sort" sort_default:"desc"`
}

// Supplier is a tenant's supplier, which a product belongs to: a list
// filters products by their supplier's fields through the supplier
// relation.
type Supplier struct {
	ID       string `json:"id"      db:"id"         parse:"filter,sort"`
	TenantID string `json:"-"       db:"tenant_id"`
	Name     string `json:"name"    db:"name"       parse:"filter,sort" label:"Name"`
	Country  string `json:"country" db:"country"    parse:"filter,facet" facet:"terms:10" label:"Country"`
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
	products  *parse.Resource[Product]
	suppliers *parse.Resource[Supplier]
}

// newCatalog declares the resources on p, which they run on for their
// whole life: suppliers, and products related to them by supplier_id
// (`{"supplier":{"$is":{"country":"DE"}}}`). Both are tenant-scoped, so a
// relation reaches only the request's tenant's suppliers.
func newCatalog(p *parse.Provider) (catalog, error) {
	suppliers, err := parse.NewResource[Supplier](p, "suppliers", parse.TenantColumn(tenantColumn))
	if err != nil {
		return catalog{}, fmt.Errorf("suppliers resource: %w", err)
	}
	products, err := parse.NewResource[Product](p, "products", parse.TenantColumn(tenantColumn), parse.PageSize(defaultPageSize, maxPageSize))
	if err != nil {
		return catalog{}, fmt.Errorf("products resource: %w", err)
	}
	err = products.Relate("supplier", parse.BelongsTo(suppliers, "supplier_id"))
	if err != nil {
		return catalog{}, fmt.Errorf("products resource: supplier relation: %w", err)
	}
	c := catalog{products: products, suppliers: suppliers}
	return c, nil
}
