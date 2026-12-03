package main

import (
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
)

// Product is the resource the example serves: its tags declare what
// clients may filter, sort, facet, search and write. Every product belongs
// to a tenant, which the tenant floor (quarry.TenantColumn) holds each
// request to and the wire never carries, and to one of its tenant's
// suppliers, named when it is created and never changed. Quarry writes the
// lifecycle columns: the creation time, the version every write moves,
// which tags the product's state (rowtag.Version), and the soft-delete
// time, NULL while the product is live.
type Product struct {
	ID         string         `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   string         `json:"-"           db:"tenant_id"`
	SupplierID string         `json:"supplier_id" db:"supplier_id" quarry:"filter,facet,create,required" facet:"terms:10" label:"Supplier"`
	Name       string         `json:"name"        db:"name"        quarry:"filter,sort,patch,required" filter_ops:"eq,ilike,contains" label:"Name"`
	Category   string         `json:"category"    db:"category"    quarry:"filter,facet,patch,required" facet:"terms:10" enum:"electronics,clothing,books,home" label:"Category"`
	Price      float64        `json:"price"       db:"price"       quarry:"filter,sort,facet,patch,required" filter_ops:"gte,lte" facet:"range:0-50,50-100,100+" label:"Price"`
	Labels     map[string]any `json:"labels"      db:"labels"      quarry:"filter,patch" indexed:"true"`
	CreatedAt  time.Time      `json:"created_at"  db:"created_at"  quarry:"filter,sort" sort_default:"desc"`
	Version    int64          `json:"version"     db:"version"`
	DeletedAt  *time.Time     `json:"deleted_at"  db:"deleted_at"`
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
	// maxBatchRows bounds a batch create, patch or delete as maxPageSize
	// bounds a list page: the answer carries every row it wrote.
	maxBatchRows = maxPageSize
	// tenantColumn is the column holding each row's tenant.
	tenantColumn = "tenant_id"
)

// catalogDefinitions are the example's resources as declared, with no
// provider, and the model relating them: products belong to a supplier by
// supplier_id (`{"supplier":{"$is":{"country":"DE"}}}`). A tool reads a
// product's schema document, the supplier relation included, from the
// model (quarry.Model.Schema) without opening a database.
type catalogDefinitions struct {
	products  *quarry.Definition[Product]
	suppliers *quarry.Definition[Supplier]
	model     *quarry.Model
}

// defineCatalog declares the resources and their relation. Both are
// tenant-scoped, so a relation reaches only the request's tenant's
// suppliers.
func defineCatalog() (catalogDefinitions, error) {
	// Suppliers are registered for their schema document alone, the
	// relation's target a client builds a supplier filter from; no route
	// serves them, so their document offers no verb.
	suppliers, err := quarry.Define[Supplier]("suppliers", quarry.TenantColumn(tenantColumn), quarry.Operations())
	if err != nil {
		err = fmt.Errorf("suppliers resource: %w", err)
		return catalogDefinitions{}, err
	}
	// Products serve every verb, the restore of a soft-deleted product
	// among them; a batch writes at most maxBatchRows. A product created
	// without labels has none, never NULL, which the column refuses.
	products, err := quarry.Define[Product]("products", quarry.TenantColumn(tenantColumn), quarry.PageSize(defaultPageSize, maxPageSize),
		quarry.CreatedAt("created_at"), quarry.VersionColumn("version"), quarry.DeletedColumn("deleted_at"),
		quarry.Default("labels", map[string]any{}), quarry.WriteLimits(quarry.Limits{MaxRows: maxBatchRows}))
	if err != nil {
		err = fmt.Errorf("products resource: %w", err)
		return catalogDefinitions{}, err
	}
	model, err := quarry.NewModel(quarry.Related(products, "supplier", quarry.BelongsTo(suppliers, "supplier_id")))
	if err != nil {
		err = fmt.Errorf("catalog model: %w", err)
		return catalogDefinitions{}, err
	}
	defs := catalogDefinitions{products: products, suppliers: suppliers, model: model}
	return defs, nil
}

// catalog is the example's resources, built once on one provider: every
// handler and every test serves these declarations, on every provider.
type catalog struct {
	products  *quarry.Resource[Product]
	suppliers *quarry.Resource[Supplier]
}

// newCatalog binds the resources (defineCatalog) on p, which they run on
// for their whole life, complete: nothing changes them after. now is the
// resources' clock, which stamps a product's creation and deletion times.
func newCatalog(p *quarry.Provider, now func() time.Time) (catalog, error) {
	defs, err := defineCatalog()
	if err != nil {
		return catalog{}, err
	}
	bound, err := defs.model.Bind(p, quarry.WithClock(now))
	if err != nil {
		err = fmt.Errorf("binding the catalog: %w", err)
		return catalog{}, err
	}
	c := catalog{products: quarry.Of(bound, defs.products), suppliers: quarry.Of(bound, defs.suppliers)}
	return c, nil
}
