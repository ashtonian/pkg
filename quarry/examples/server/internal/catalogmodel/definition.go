// Package catalogmodel declares the example's resources with no provider:
// the server binds them on its database, and the generator (cmd/generate)
// writes their query catalogs from the same declarations.
package catalogmodel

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
	SupplierID string         `json:"supplier_id" db:"supplier_id" quarry:"filter,facet,create" required:"create" facet:"terms:10" label:"Supplier"`
	Name       string         `json:"name"        db:"name"        quarry:"filter,sort,patch" required:"create,replace" filter_ops:"eq,ilike,contains" label:"Name"`
	Category   string         `json:"category"    db:"category"    quarry:"filter,facet,patch" required:"create,replace" facet:"terms:10" enum:"electronics,clothing,books,home" label:"Category"`
	Price      float64        `json:"price"       db:"price"       quarry:"filter,sort,facet,patch" required:"create,replace" filter_ops:"gte,lte" facet:"range:0-50,50-100,100+" label:"Price"`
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
	defaultPageSize = 25
	maxPageSize     = 100
	// MaxBatchRows bounds a batch create, patch or delete as maxPageSize
	// bounds a list page: the answer carries every row it wrote.
	MaxBatchRows = maxPageSize
	// tenantColumn is the column holding each row's tenant.
	tenantColumn = "tenant_id"
)

// Definitions are the example's resources as declared, with no provider,
// and the model relating them: products belong to a supplier by
// supplier_id (`{"supplier":{"$is":{"country":"DE"}}}`). A tool reads a
// product's schema document, the supplier relation included, from the
// model (quarry.Model.Schema) without opening a database.
type Definitions struct {
	Model     *quarry.Model
	Products  *quarry.Definition[Product]
	Suppliers *quarry.Definition[Supplier]
}

// Define declares the resources and their relation. Both are
// tenant-scoped, so a relation reaches only the request's tenant's
// suppliers.
func Define() (Definitions, error) {
	// Suppliers are registered for their schema document alone, the
	// relation's target a client builds a supplier filter from; no route
	// serves them, so their document offers no verb.
	suppliers, err := quarry.Define[Supplier]("suppliers", quarry.TenantColumn(tenantColumn), quarry.Operations())
	if err != nil {
		err = fmt.Errorf("suppliers resource: %w", err)
		return Definitions{}, err
	}
	// Products serve every verb, the restore of a soft-deleted product
	// among them; a batch writes at most MaxBatchRows. A product created
	// without labels has none, never NULL, which the column refuses.
	products, err := quarry.Define[Product]("products", quarry.TenantColumn(tenantColumn), quarry.PageSize(defaultPageSize, maxPageSize),
		quarry.CreatedAt("created_at"), quarry.VersionColumn("version"), quarry.DeletedColumn("deleted_at"),
		quarry.Default("labels", map[string]any{}), quarry.WriteLimits(quarry.Limits{MaxRows: MaxBatchRows}))
	if err != nil {
		err = fmt.Errorf("products resource: %w", err)
		return Definitions{}, err
	}
	supplier := quarry.BelongsTo(suppliers, "supplier_id")
	relation := quarry.Related(products, "supplier", supplier)
	model, err := quarry.NewModel(relation)
	if err != nil {
		err = fmt.Errorf("catalog model: %w", err)
		return Definitions{}, err
	}
	defs := Definitions{Model: model, Products: products, Suppliers: suppliers}
	return defs, nil
}
