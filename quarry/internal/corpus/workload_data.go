//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The workload's catalog: wlTenants tenants, each with its own suppliers,
// tags and products, every product's tags in a pair table. A tenant holds
// enough products that an engine's planner prefers an index to a scan
// where one serves the request, and the catalog stays under PostgreSQL's
// ANALYZE sample (30,000 rows a table at the default statistics target),
// so every run plans from the same statistics. A tenant's tags are a
// vocabulary of wlTagsEach, of which its products carry the first
// wlTagsCarried: a planner reads a table of a page or two whole, once for
// each row of a loop where it would read a larger one by key, and the tag
// table is as large as a catalog's vocabulary, so the plans read it as
// they would in production, while each carried tag marks some hundreds of
// a tenant's products.
const (
	wlTenants          = 4
	wlProductsEach     = 6000
	wlSuppliersEach    = 50
	wlTagsEach         = 2500
	wlTagsCarried      = 20
	wlInsertRowsAtOnce = 500
)

// wlProduct is a catalog product: a tenant's row, its supplier's key, a
// status of three, a price, a rating that may be missing, its creation
// time and a document of attributes: a color, a size, labels, and the
// product's own sku, which makes each document distinct, as a catalog's
// are, so no planner estimates a containment from a list of common
// documents.
type wlProduct struct {
	ID         int64           `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   int64           `json:"tenant_id"   db:"tenant_id"`
	SupplierID int64           `json:"supplier_id" db:"supplier_id" quarry:"filter,facet" facet:"terms"`
	Name       string          `json:"name"        db:"name"        quarry:"filter,sort,patch"`
	Status     string          `json:"status"      db:"status"      quarry:"filter,facet,patch" enum:"active,draft,archived" facet:"terms"`
	Price      float64         `json:"price"       db:"price"       quarry:"filter,sort,patch"`
	Rating     *float64        `json:"rating"      db:"rating"      quarry:"filter,sort"`
	CreatedAt  time.Time       `json:"created_at"  db:"created_at"  quarry:"filter,sort"`
	Attrs      json.RawMessage `json:"attrs"       db:"attrs"       quarry:"filter" paths:"color:string:filter+facet+indexed;size:int;labels:[]string:filter+indexed"`
}

type wlSupplier struct {
	ID       int64  `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID int64  `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter,sort"`
	Country  string `json:"country"   db:"country"   quarry:"filter,facet"`
}

type wlTag struct {
	ID       int64  `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID int64  `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
}

// wlCatalog is the catalog's resources on one provider: a product belongs
// to its supplier and has its tags through wl_product_tags, each held to
// the request's tenant.
type wlCatalog struct {
	products  *quarry.Resource[wlProduct]
	suppliers *quarry.Resource[wlSupplier]
	tags      *quarry.Resource[wlTag]
}

func wlResources(t testing.TB, p *quarry.Provider) wlCatalog {
	t.Helper()
	products := quarry.MustDefine[wlProduct]("wl_products", quarry.TenantColumn("tenant_id"), quarry.PageSize(wlPageLen, 100))
	suppliers := quarry.MustDefine[wlSupplier]("wl_suppliers", quarry.TenantColumn("tenant_id"))
	tags := quarry.MustDefine[wlTag]("wl_tags", quarry.TenantColumn("tenant_id"))
	pairs := quarry.Junction{Table: "wl_product_tags", Source: []string{"product_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}
	model, err := quarry.NewModel(
		quarry.Related(products, "supplier", quarry.BelongsTo(suppliers, "supplier_id", quarry.Unenforced())),
		quarry.Related(products, "tags", quarry.ManyToMany(tags, pairs, quarry.Indexed(), quarry.Includable(), quarry.Facetable())),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	c := wlCatalog{
		products:  quarry.Of(bound, products),
		suppliers: quarry.Of(bound, suppliers),
		tags:      quarry.Of(bound, tags),
	}
	return c
}

// wlHash is splitmix64's output for i: the catalog derives every value from
// it, so each run, on every engine, holds the same rows.
func wlHash(i uint64) uint64 {
	z := i + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	hash := z ^ (z >> 31)
	return hash
}

// wlEpoch is the earliest creation time. Times are whole seconds, which
// every engine's timestamp holds exactly.
func wlEpoch() time.Time {
	epoch := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	return epoch
}

// The catalog's vocabularies. Names mix cases and a non-ASCII letter, so a
// text sort's order is code point order only under quarry's collation.
func wlCountries() []string {
	countries := []string{"DE", "US", "FR", "JP", "BR"}
	return countries
}

func wlColors() []string {
	colors := []string{"red", "teal", "black", "white", "olive", "Ruby"}
	return colors
}

func wlLabels() []string {
	labels := []string{"eco", "sale", "new", "bulk", "fragile", "imported", "local", "promo"}
	return labels
}
func wlWords() []string {
	words := []string{"Anvil", "bracket", "Cog", "Écrou", "flange", "Gear", "hinge", "Lever"}
	return words
}

// wlStatus is a product's status: three in five active, a quarter draft,
// the rest archived.
func wlStatus(h uint64) string {
	n := h % 20
	switch {
	case n < 12:
		return "active"
	case n < 17:
		return "draft"
	}
	return "archived"
}

// wlTenantOf is the tenant product id belongs to: the tenants' products
// interleave, as rows inserted over time by every tenant do.
func wlTenantOf(id int64) int64 {
	tenantOf := (id-1)%wlTenants + 1
	return tenantOf
}

// wlProducts is every product of the catalog, by id.
func wlProducts() []wlProduct {
	n := wlTenants * wlProductsEach
	out := make([]wlProduct, 0, n)
	words, colors, labels := wlWords(), wlColors(), wlLabels()
	for id := int64(1); id <= int64(n); id++ {
		h := wlHash(uint64(id))
		tenant := wlTenantOf(id)
		p := wlProduct{
			ID:         id,
			TenantID:   tenant,
			SupplierID: (tenant-1)*wlSuppliersEach + int64(h%wlSuppliersEach) + 1,
			Name:       fmt.Sprintf("%s %s %05d", words[(h>>8)%8], words[(h>>12)%8], id),
			Status:     wlStatus(h >> 16),
			Price:      float64((h>>24)%20000) / 100,
			CreatedAt:  wlEpoch().Add(time.Duration((h>>32)%(365*24*3600)) * time.Second),
			Attrs:      wlAttrs(id, colors[(h>>40)%6], int((h>>44)%5), labels[(h>>56)%8], labels[(h>>60)%8]),
		}
		if (h>>48)%10 >= 2 {
			rating := float64((h>>52)%50) / 10
			p.Rating = &rating
		}
		out = append(out, p)
	}
	return out
}

// wlAttrs is a product's document of attributes: one label, or two when
// they differ.
func wlAttrs(id int64, color string, size int, first, second string) json.RawMessage {
	labels := []string{first}
	if second != first {
		labels = append(labels, second)
	}
	doc, err := json.Marshal(map[string]any{"color": color, "size": size, "labels": labels, "sku": fmt.Sprintf("sku-%05d", id)})
	if err != nil {
		panic("corpus: a product's attributes marshal: " + err.Error())
	}
	return doc
}

// wlProductTags are each product's tags, none to two of its tenant's
// carried tags, as (tenant, product, tag) rows.
func wlProductTags(products []wlProduct) [][]any {
	var rows [][]any
	for _, p := range products {
		h := wlHash(uint64(p.ID) ^ 0x5bd1e995)
		first := h % wlTagsCarried
		count := (h >> 8) % 3
		for k := range count {
			tag := (p.TenantID-1)*wlTagsEach + int64((first+k*7)%wlTagsCarried) + 1
			rows = append(rows, []any{p.TenantID, p.ID, tag})
		}
	}
	return rows
}

// wlTables are the catalog's tables, as the resources read them.
func wlTables() (products, suppliers, tags, pairs sqlTable) {
	id := func(name string) sqlColumn {
		id := column[int64](name).required()
		return id
	}
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	products = sqlTable{name: "wl_products", key: []string{"id"}, columns: []sqlColumn{
		id("id"), id("tenant_id"), id("supplier_id"), text("name"), text("status"),
		column[float64]("price").required(), column[*float64]("rating"),
		column[time.Time]("created_at").required(), column[json.RawMessage]("attrs").required(),
	}}
	suppliers = sqlTable{name: "wl_suppliers", key: []string{"id"}, columns: []sqlColumn{id("id"), id("tenant_id"), text("name"), text("country")}}
	tags = sqlTable{name: "wl_tags", key: []string{"id"}, columns: []sqlColumn{id("id"), id("tenant_id"), text("name")}}
	pairs = sqlTable{name: "wl_product_tags", key: []string{"product_id", "tag_id"}, columns: []sqlColumn{id("tenant_id"), id("product_id"), id("tag_id")}}
	return products, suppliers, tags, pairs
}

// wlIndexes are the indexes an operator following the operations guide
// creates for the workload's requests, on each engine: a tenant-led index
// per sort, its key last; the foreign keys; the attributes' document, by
// PostgreSQL's GIN index and CockroachDB's inverted index (SQLite has no
// index a path's comparison reads); the pair table both ways. On
// PostgreSQL a text sort's index takes the collation quarry compares under,
// and a nullable key's the NULLS LAST its ascending order puts NULLs at.
func wlIndexes(engine Kind) []string {
	common := []string{
		"CREATE INDEX wl_products_tenant ON wl_products (tenant_id, id)",
		"CREATE INDEX wl_products_created ON wl_products (tenant_id, created_at, id)",
		"CREATE INDEX wl_products_status_created ON wl_products (tenant_id, status, created_at, id)",
		"CREATE INDEX wl_products_price ON wl_products (tenant_id, price, id)",
		"CREATE INDEX wl_products_supplier ON wl_products (tenant_id, supplier_id)",
		"CREATE INDEX wl_suppliers_country ON wl_suppliers (tenant_id, country)",
		"CREATE INDEX wl_tags_name ON wl_tags (tenant_id, name)",
		"CREATE INDEX wl_product_tags_tenant ON wl_product_tags (tenant_id, product_id, tag_id)",
		"CREATE INDEX wl_product_tags_tag ON wl_product_tags (tag_id, product_id)",
	}
	switch engine {
	case SQLite:
		common = append(common,
			"CREATE INDEX wl_products_name ON wl_products (tenant_id, name, id)",
			"CREATE INDEX wl_products_rating ON wl_products (tenant_id, rating, id)")
		return common
	case Postgres:
		common = append(common,
			"CREATE INDEX wl_products_name ON wl_products (tenant_id, name COLLATE pg_c_utf8, id)",
			"CREATE INDEX wl_products_rating ON wl_products (tenant_id, rating NULLS LAST, id)",
			"CREATE INDEX wl_products_attrs ON wl_products USING gin (attrs jsonb_path_ops)")
		return common
	case Cockroach:
		common = append(common,
			"CREATE INDEX wl_products_name ON wl_products (tenant_id, name, id)",
			"CREATE INDEX wl_products_rating ON wl_products (tenant_id, rating, id)",
			"CREATE INVERTED INDEX wl_products_attrs ON wl_products (attrs)")
		return common
	}
	return nil
}

// wlSeed creates the catalog's tables and indexes on b, writes every row
// and gathers the statistics each planner reads. On the Memory engine the
// resources have declared their tables, and the pair table is declared to
// the store.
func wlSeed(t testing.TB, b sqlBackend, db *sql.DB) {
	t.Helper()
	productTable, supplierTable, tagTable, pairTable := wlTables()
	b.create(t, db, productTable, supplierTable, tagTable, pairTable)
	if b.engine != Memory {
		dbtest.Exec(t, db, wlIndexes(b.engine)...)
	}

	var suppliers, tags [][]any
	countries := wlCountries()
	for tenant := int64(1); tenant <= wlTenants; tenant++ {
		for k := range int64(wlSuppliersEach) {
			id := (tenant-1)*wlSuppliersEach + k + 1
			suppliers = append(suppliers, []any{id, tenant, fmt.Sprintf("supplier %03d", id), countries[k%int64(len(countries))]})
		}
		for k := range int64(wlTagsEach) {
			tags = append(tags, []any{(tenant-1)*wlTagsEach + k + 1, tenant, fmt.Sprintf("tag-%02d", k)})
		}
	}
	products := wlProducts()
	b.insertMany(t, db, supplierTable, suppliers)
	b.insertMany(t, db, tagTable, tags)
	b.insertMany(t, db, productTable, recordRows(t, productTable, products))
	b.insertMany(t, db, pairTable, wlProductTags(products))

	// PostgreSQL's VACUUM also sets the visibility map, without which no
	// index-only scan skips the heap, as autovacuum would on a live table.
	tables := []sqlTable{productTable, supplierTable, tagTable, pairTable}
	switch b.engine {
	case SQLite:
		dbtest.Exec(t, db, "ANALYZE")
	case Postgres:
		for _, table := range tables {
			dbtest.Exec(t, db, "VACUUM (ANALYZE) "+table.name)
		}
	case Cockroach:
		for _, table := range tables {
			dbtest.Exec(t, db, "ANALYZE "+table.name)
		}
	}
}

// insertMany writes rows into table as insert does, wlInsertRowsAtOnce
// rows a statement on a SQL engine.
func (b sqlBackend) insertMany(t testing.TB, db *sql.DB, table sqlTable, rows [][]any) {
	t.Helper()
	if b.engine == Memory {
		b.insert(t, db, table, rows...)
		return
	}
	names := make([]string, len(table.columns))
	for i, c := range table.columns {
		names[i] = c.name
	}
	head := "INSERT INTO " + b.dialect.QuoteIdent(table.name) + " (" + b.quoteIdents(names) + ") VALUES "
	for start := 0; start < len(rows); start += wlInsertRowsAtOnce {
		chunk := rows[start:min(start+wlInsertRowsAtOnce, len(rows))]
		tuples := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)*len(table.columns))
		for r, row := range chunk {
			require.Len(t, row, len(table.columns), "a row of %s", table.name)
			phs := make([]string, len(row))
			for i, v := range row {
				args = append(args, b.arg(t, table.columns[i].kind, v))
				phs[i] = b.placeholder(len(args), table.columns[i])
			}
			tuples[r] = "(" + strings.Join(phs, ", ") + ")"
		}
		_, err := db.ExecContext(t.Context(), head+strings.Join(tuples, ", "), args...)
		require.NoError(t, err, "writing %s", table.name)
	}
}
