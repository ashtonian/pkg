//go:build integration

package quarrypgx_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

type product struct {
	ID       uuid.UUID `json:"id"         db:"id"         quarry:"filter,sort" indexed:"true"`
	TenantID uuid.UUID `json:"tenant_id"  db:"tenant_id"`
	Name     string    `json:"name"       db:"name"       quarry:"filter,sort,patch"`
	Category string    `json:"category"   db:"category"   quarry:"filter,facet,patch" facet:"terms:10"`
	// Ranges declared out of count order: a page lists them as declared.
	Price     float64    `json:"price"      db:"price"      quarry:"filter,sort,patch,facet" facet:"range:40-50,0-40,50+"`
	Sizes     []string   `json:"sizes"      db:"sizes"      quarry:"filter,patch,facet" indexed:"true"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Labels    []string   `json:"labels"     db:"-"          quarry:"filter,include,patch" relation:"product_labels,product_id,label_id,id,tenant_id" indexed:"true"`
}

// newProducts is the products resource on p.
func newProducts(p *quarry.Provider) *quarry.Resource[product] {
	products := quarry.MustNew[product](p, "products",
		quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"), quarry.PageSize(2, 10))
	return products
}

// provider opens the PostgreSQL provider on pool.
func provider(t *testing.T, ctx context.Context, pool *pgxpool.Pool, opts ...quarrypgx.Option) *quarry.Provider {
	t.Helper()
	p, err := quarrypgx.New(ctx, pool, opts...)
	require.NoError(t, err)
	return p
}

// catalog is one schema's products: tenant A holds a–f (d deleted; e and f
// tie on price), tenant B holds g. Labels pair in their row's tenant, except
// one B pair that names A's product a.
type catalog struct {
	// config is the schema's; each pool opens on a copy.
	config  *pgxpool.Config
	tenantA uuid.UUID
	tenantB uuid.UUID
	ids     map[string]uuid.UUID
	pool    *pgxpool.Pool
	// provider is the provider on pool, and products the resource on it.
	provider *quarry.Provider
	products *quarry.Resource[product]
	scopeA   quarry.Scope
	matchedA []uuid.UUID // A's live products sized m
}

func newCatalog(t *testing.T) *catalog {
	t.Helper()
	catalogOn := newCatalogOn(t, pgtest.PostgresPoolConfig(t))
	return catalogOn
}

// newCatalogOn creates the catalog where config connects.
func newCatalogOn(t *testing.T, config *pgxpool.Config) *catalog {
	t.Helper()
	ctx := testContext(t)
	c := &catalog{config: config, tenantA: uuid.New(), tenantB: uuid.New(), ids: map[string]uuid.UUID{}}
	c.pool = c.open(t, ctx, pgx.QueryExecModeCacheStatement)
	c.provider = provider(t, ctx, c.pool)
	c.products = newProducts(c.provider)
	c.scopeA = quarry.Scope{Tenant: c.tenantA.String()}

	for _, stmt := range []string{
		`CREATE TABLE products (id uuid PRIMARY KEY, tenant_id uuid NOT NULL, name text NOT NULL, category text NOT NULL,
			price float8 NOT NULL, sizes text[] NOT NULL DEFAULT '{}', deleted_at timestamptz)`,
		`CREATE TABLE product_labels (product_id uuid NOT NULL, label_id text NOT NULL CHECK (label_id <> 'forbidden'), tenant_id uuid NOT NULL,
			PRIMARY KEY (product_id, label_id, tenant_id))`,
	} {
		_, err := c.pool.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	rows := []struct {
		name, category string
		price          float64
		sizes          []string
		tenant         uuid.UUID
		deleted        bool
	}{
		{"a", "tools", 50, []string{"m", "l"}, c.tenantA, false},
		{"b", "tools", 40, []string{"m"}, c.tenantA, false},
		{"c", "toys", 30, []string{"s"}, c.tenantA, false},
		{"d", "toys", 20, []string{"m"}, c.tenantA, true},
		{"e", "books", 10, []string{"m", "s"}, c.tenantA, false},
		{"f", "books", 10, []string{"m"}, c.tenantA, false},
		{"g", "tools", 60, []string{"m"}, c.tenantB, false},
	}
	for _, r := range rows {
		id := uuid.Must(uuid.NewV7())
		c.ids[r.name] = id
		var deleted *time.Time
		if r.deleted {
			at := time.Now()
			deleted = &at
		}
		_, err := c.pool.Exec(ctx, `INSERT INTO products VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, r.tenant, r.name, r.category, r.price, r.sizes, deleted)
		require.NoError(t, err)
		if r.tenant == c.tenantA && !r.deleted && slices.Contains(r.sizes, "m") {
			c.matchedA = append(c.matchedA, id)
		}
	}
	for _, l := range []struct {
		product, label string
		tenant         uuid.UUID
	}{{"a", "red", c.tenantA}, {"a", "blue", c.tenantA}, {"b", "red", c.tenantA}, {"a", "green", c.tenantB}, {"g", "red", c.tenantB}} {
		_, err := c.pool.Exec(ctx, `INSERT INTO product_labels VALUES ($1, $2, $3)`, c.ids[l.product], l.label, l.tenant)
		require.NoError(t, err)
	}
	return c
}

// open opens a pool on the catalog's schema in mode; configure adjusts
// its settings first.
func (c *catalog) open(t *testing.T, ctx context.Context, mode pgx.QueryExecMode, configure ...func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	pool := openPool(t, ctx, c.config, mode, configure...)
	return pool
}

// openPool opens a pool on a copy of config in mode; configure adjusts its
// settings first.
func openPool(t *testing.T, ctx context.Context, config *pgxpool.Config, mode pgx.QueryExecMode, configure ...func(*pgxpool.Config)) *pgxpool.Pool {
	t.Helper()
	cfg := config.Copy()
	cfg.ConnConfig.DefaultQueryExecMode = mode
	cfg.MaxConns = 4
	cfg.MaxConnLifetime = time.Minute
	cfg.MaxConnIdleTime = 30 * time.Second
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	for _, f := range configure {
		f(cfg)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func (c *catalog) names(ids ...uuid.UUID) []string {
	var out []string
	for _, id := range ids {
		for name, known := range c.ids {
			if known == id {
				out = append(out, name)
			}
		}
	}
	return out
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx := pgtest.Context(t)
	return ctx
}

// listRequest is query, a list request's query string, parsed by r.
func listRequest[T any](t *testing.T, r *quarry.Resource[T], query string) *quarry.ListRequest {
	t.Helper()
	q, err := url.ParseQuery(query)
	require.NoError(t, err)
	req, err := r.ParseList(q)
	require.NoError(t, err)
	return req
}

// listProducts lists query, a list request's query string, on products
// under s.
func listProducts(t *testing.T, ctx context.Context, products *quarry.Resource[product], query string, s quarry.Scope) (*filter.Page[product], error) {
	t.Helper()
	page, err := products.List(ctx, listRequest(t, products, query), s)
	return page, err
}

func pageIDs(p *filter.Page[product]) []uuid.UUID {
	iDs := productIDs(p.Items)
	return iDs
}

func productIDs(products []product) []uuid.UUID {
	ids := make([]uuid.UUID, len(products))
	for i, p := range products {
		ids[i] = p.ID
	}
	return ids
}

const walkQuery = `filter={"sizes":{"$contains":["m"]}}&sort=-price&include_total=exact&facets=category,price,sizes&include=labels`

// A walk reads every matched row once, in order, each page with the
// population's total and facets and its own rows' labels in its tenant; the
// walk back returns the same pages.
func TestList_WalksATenantsPages(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)

	var pages []*filter.Page[product]
	cursor := ""
	for n := 0; ; n++ {
		require.Less(t, n, 5, "walk did not terminate")
		q := walkQuery
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		page, err := listProducts(t, ctx, c.products, q, c.scopeA)
		require.NoError(t, err)
		require.NotNil(t, page.PageInfo.TotalCount)
		assert.EqualValues(t, 4, *page.PageInfo.TotalCount, "A's live rows sized m")
		assert.Equal(t, map[string][]filter.FacetBucket{
			"category": {{Key: "books", Count: 2}, {Key: "tools", Count: 2}},
			"price":    {{Key: "40-50", Count: 1}, {Key: "0-40", Count: 2}, {Key: "50+", Count: 1}},
			"sizes":    {{Key: "m", Count: 4}, {Key: "l", Count: 1}, {Key: "s", Count: 1}},
		}, page.Facets, "the population's counts on every page, in their order")
		pages = append(pages, page)
		if !page.PageInfo.HasNextPage {
			break
		}
		cursor = string(page.PageInfo.EndCursor)
	}

	var walked []uuid.UUID
	for _, p := range pages {
		walked = append(walked, pageIDs(p)...)
	}
	require.ElementsMatch(t, c.matchedA, walked, "every matched row once")
	assert.Equal(t, []string{"a", "b"}, c.names(walked[:2]...), "by price, descending")
	require.Len(t, pages, 2)

	assert.Equal(t, map[string]map[string][]string{"labels": {
		c.ids["a"].String(): {"blue", "red"},
		c.ids["b"].String(): {"red"},
	}}, pages[0].Relations, "a's green pair is B's")
	assert.Empty(t, pages[1].Relations, "e and f have no labels; empty projections are omitted")

	back, err := listProducts(t, ctx, c.products, walkQuery+"&cursor="+url.QueryEscape(string(pages[1].PageInfo.StartCursor)), c.scopeA)
	require.NoError(t, err)
	assert.Equal(t, pageIDs(pages[0]), pageIDs(back), "the walk back returns the first page")
	assert.False(t, back.PageInfo.HasPrevPage)
	assert.Equal(t, pages[0].Relations, back.Relations)
}

// An owner with more related rows than the include cap gets the first 100
// and is listed in the page's _truncated.
func TestList_ReportsTruncatedIncludes(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	_, err := c.pool.Exec(ctx, `INSERT INTO product_labels SELECT $1, 'l' || lpad(g::text, 3, '0'), $2 FROM generate_series(1, 101) g`, c.ids["f"], c.tenantA)
	require.NoError(t, err)
	page, err := listProducts(t, ctx, c.products, `name=f&include=labels`, c.scopeA)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Len(t, page.Relations["labels"][c.ids["f"].String()], 100)
	assert.Equal(t, map[string][]string{"labels": {c.ids["f"].String()}}, page.Truncated)
}

// Another tenant's list reaches neither A's rows nor A's labels.
func TestList_HoldsRowsAndIncludesToTheTenant(t *testing.T) {
	c := newCatalog(t)
	page, err := listProducts(t, testContext(t), c.products, "include=labels&include_total=exact", quarry.Scope{Tenant: c.tenantB.String()})
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{c.ids["g"]}, pageIDs(page))
	assert.EqualValues(t, 1, *page.PageInfo.TotalCount)
	assert.Equal(t, map[string]map[string][]string{"labels": {c.ids["g"].String(): {"red"}}}, page.Relations)
}

// A plan that asks for no total, facets or includes leaves them unset, and
// an empty page needs no include read.
func TestList_ReadsOnlyWhatThePlanAsks(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	page, err := listProducts(t, ctx, c.products, "page_size=10", c.scopeA)
	require.NoError(t, err)
	assert.Len(t, page.Items, 5)
	assert.Nil(t, page.PageInfo.TotalCount)
	assert.Nil(t, page.Facets)
	assert.Nil(t, page.Relations)

	withoutLabels, err := listProducts(t, ctx, c.products, "name=f&include=labels", c.scopeA)
	require.NoError(t, err)
	assert.Len(t, withoutLabels.Items, 1)
	assert.Nil(t, withoutLabels.Relations)
	assert.Nil(t, withoutLabels.Truncated)

	empty, err := listProducts(t, ctx, c.products, "name=nothing&include=labels&facets=category", c.scopeA)
	require.NoError(t, err)
	assert.Empty(t, empty.Items)
	assert.Nil(t, empty.Relations)
	assert.Nil(t, empty.Facets, "no rows, no buckets")
}

// execModes are pgx's query execution modes, by name.
func execModes() map[string]pgx.QueryExecMode {
	modes := map[string]pgx.QueryExecMode{
		"cache statement": pgx.QueryExecModeCacheStatement,
		"cache describe":  pgx.QueryExecModeCacheDescribe,
		"describe exec":   pgx.QueryExecModeDescribeExec,
		"exec":            pgx.QueryExecModeExec,
		"simple protocol": pgx.QueryExecModeSimpleProtocol,
	}
	return modes
}

// List and update plans encode in every pgx execution mode, the
// no-describe ones included: UUID lists, text arrays, floats and keyset
// seeks.
func TestEveryExecMode(t *testing.T) {
	c := newCatalog(t)
	everyExecMode(t, c, c.config)
}

// everyExecMode walks c's list and updates it in every execution mode, on
// pools that config opens: plain lists, lists in one snapshot with and
// without includes, and plain and guarded updates.
func everyExecMode(t *testing.T, c *catalog, config *pgxpool.Config) {
	t.Helper()
	ctx := testContext(t)
	query := `filter=` + url.QueryEscape(`{"sizes":{"$contains":["m"]},"id":{"$in":["`+
		c.ids["a"].String()+`","`+c.ids["b"].String()+`","`+c.ids["e"].String()+`","`+c.ids["g"].String()+`"]}}`) +
		`&sort=-price&include_total=exact&facets=category&include=labels`

	for name, mode := range execModes() {
		t.Run(name, func(t *testing.T) {
			products := newProducts(provider(t, ctx, openPool(t, ctx, config, mode)))
			page, err := listProducts(t, ctx, products, query, c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
			assert.EqualValues(t, 3, *page.PageInfo.TotalCount, "g is B's")
			assert.Equal(t, []filter.FacetBucket{{Key: "tools", Count: 2}, {Key: "books", Count: 1}}, page.Facets["category"])
			assert.Equal(t, map[string][]string{c.ids["a"].String(): {"blue", "red"}, c.ids["b"].String(): {"red"}}, page.Relations["labels"])

			// In one snapshot: BEGIN leads the first batch, and COMMIT ends
			// the includes' batch, or the first when there are none.
			for _, q := range []string{query, strings.Replace(query, "&include=labels", "", 1)} {
				one, err := products.List(ctx, listRequest(t, products, q), c.scopeA, quarry.OneSnapshot())
				require.NoError(t, err, q)
				plain, err := listProducts(t, ctx, products, q, c.scopeA)
				require.NoError(t, err, q)
				assert.Equal(t, plain, one, q)
			}

			// An estimated total plans its rows in every mode: below the
			// threshold it is the count, at it the planner's estimate.
			estimated := strings.Replace(query, "include_total=exact", "include_total=estimated", 1)
			counted, err := listProducts(t, ctx, products, estimated, c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, page, counted, "an estimate below the threshold is counted")
			planned, err := products.List(ctx, listRequest(t, products, estimated), c.scopeA, quarry.ExactBelow(0))
			require.NoError(t, err)
			assert.True(t, planned.PageInfo.TotalCountEstimated)
			assert.Positive(t, *planned.PageInfo.TotalCount)
			assert.Equal(t, page.Items, planned.Items)

			next, err := listProducts(t, ctx, products, query+"&cursor="+url.QueryEscape(string(page.PageInfo.EndCursor)), c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, []string{"e"}, c.names(pageIDs(next)...))
			assert.False(t, next.PageInfo.HasNextPage)

			// Rewrites a's array and labels as they are, so modes do not disturb each other.
			got, err := products.Update(ctx, mergePatch(t, products, `{"sizes":["m","l"],"labels":["red","blue"]}`), quarry.ByIDs(c.ids["a"], c.ids["g"]), c.scopeA)
			require.NoError(t, err)
			require.Len(t, got.Changed, 1)
			assert.Empty(t, got.Unchanged)
			assert.Equal(t, []string{"m", "l"}, got.Changed[0].Sizes)
			assert.Equal(t, []string{"blue", "red"}, labels(t, c, "a", c.tenantA))

			// The guarded form reuses its placeholders in the WHERE: a text,
			// an array and a float the database types once for both.
			got, err = products.Update(ctx, mergePatch(t, products, `{"name":"a","price":50,"sizes":["m","l"],"labels":["red","blue"]}`),
				quarry.ByIDs(c.ids["a"], c.ids["g"]), c.scopeA, quarry.SkipUnchanged())
			require.NoError(t, err)
			assert.Empty(t, got.Changed)
			require.Len(t, got.Unchanged, 1, "a is unchanged, and found")
			assert.Equal(t, c.ids["a"], got.Unchanged[0].ID)
			assert.Zero(t, got.RelationRows, "its labels are already red and blue")
		})
	}
}

// In a REPEATABLE READ transaction the total describes the same snapshot as
// the page, whatever commits meanwhile.
func TestList_InATransaction(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	tx, err := c.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	scoped, err := c.products.In(quarrypgx.Tx(tx))
	require.NoError(t, err)

	before, err := listProducts(t, ctx, scoped, walkQuery, c.scopeA)
	require.NoError(t, err)
	_, err = c.pool.Exec(ctx, `UPDATE products SET deleted_at = now() WHERE id = $1`, c.ids["e"])
	require.NoError(t, err)
	after, err := listProducts(t, ctx, scoped, walkQuery, c.scopeA)
	require.NoError(t, err)
	assert.EqualValues(t, 4, *after.PageInfo.TotalCount, "the transaction's snapshot")
	assert.Equal(t, pageIDs(before), pageIDs(after))
}

// facetedProduct is a product whose labels a list facets as well as
// includes, so its facets statement reads product_labels.
type facetedProduct struct {
	ID        uuid.UUID  `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  uuid.UUID  `json:"tenant_id"  db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,sort"`
	Category  string     `json:"category"   db:"category"   quarry:"filter,facet" facet:"terms:10"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Labels    []string   `json:"labels"     db:"-"          quarry:"filter,include,facet" relation:"product_labels,product_id,label_id,id,tenant_id"`
}

// A list that asks for one snapshot (quarry.OneSnapshot) reads its page,
// total, facets and includes from one state while another transaction
// commits between them; without it each statement reads the state as it
// finds it. The writer holds product_labels while the list's page and total
// read, so the facets statement, which reads it for the labels facet, waits;
// the writer then deletes e, labels a green and commits, before the facets
// and the includes read.
func TestList_OneSnapshot(t *testing.T) {
	const query = `sort=name&include_total=exact&facets=category,labels&include=labels`
	for _, tc := range []struct {
		name string
		opts []quarry.ListOption
		// faceted is the population the category facet counts, green
		// whether the labels facet counts a green, and aLabels a's
		// included labels.
		faceted int64
		green   bool
		aLabels []string
	}{
		{name: "one snapshot", opts: []quarry.ListOption{quarry.OneSnapshot()}, faceted: 5, aLabels: []string{"blue", "red"}},
		{name: "a snapshot per statement", faceted: 4, green: true, aLabels: []string{"blue", "green", "red"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalog(t)
			ctx := testContext(t)
			o := c.observed(t, 1)
			products := quarry.MustNew[facetedProduct](provider(t, ctx, o.pool), "products",
				quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"), quarry.PageSize(2, 10))
			req := listRequest(t, products, query)
			// The pool's one connection prepares the list's statements now:
			// one it prepares while the writer holds the table waits at its
			// parse, before any statement of the batch has read.
			_, err := products.List(ctx, req, c.scopeA, tc.opts...)
			require.NoError(t, err)

			writer, err := c.pool.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = writer.Rollback(context.WithoutCancel(ctx)) })
			_, err = writer.Exec(ctx, `LOCK TABLE product_labels IN ACCESS EXCLUSIVE MODE`)
			require.NoError(t, err)
			var page *filter.Page[facetedProduct]
			done := make(chan error, 1)
			go func() {
				var err error
				page, err = products.List(ctx, req, c.scopeA, tc.opts...)
				done <- err
			}()
			o.await(t, ctx, c, "wait_event_type = 'Lock'", 1)
			_, err = writer.Exec(ctx, `UPDATE products SET deleted_at = now() WHERE id = $1`, c.ids["e"])
			require.NoError(t, err)
			_, err = writer.Exec(ctx, `INSERT INTO product_labels VALUES ($1, 'green', $2)`, c.ids["a"], c.tenantA)
			require.NoError(t, err)
			require.NoError(t, writer.Commit(ctx))
			require.NoError(t, result(t, ctx, done))

			ids := make([]uuid.UUID, len(page.Items))
			for i, p := range page.Items {
				ids[i] = p.ID
			}
			assert.Equal(t, []string{"a", "b"}, c.names(ids...))
			assert.EqualValues(t, 5, *page.PageInfo.TotalCount, "the total reads before the writer commits")
			var faceted int64
			for _, b := range page.Facets["category"] {
				faceted += b.Count
			}
			assert.Equal(t, tc.faceted, faceted, "the population the category facet counts")
			green := slices.ContainsFunc(page.Facets["labels"], func(b filter.FacetBucket) bool {
				ok := b.Key == "green"
				return ok
			})
			assert.Equal(t, tc.green, green, "the labels facet counts green")
			assert.Equal(t, tc.aLabels, page.Relations["labels"][c.ids["a"].String()])
		})
	}
}

// In a transaction the resource runs in, a list that asks for one snapshot
// reads there when the transaction holds one for its life, at REPEATABLE
// READ or SERIALIZABLE. At READ COMMITTED, the isolation Provider.Begin and
// pgx's Begin give, it is refused before any row is returned, and the
// transaction is still usable.
func TestList_OneSnapshotInATransaction(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	for _, tc := range []struct {
		name    string
		begin   func(t *testing.T) *quarry.Tx
		refused string
	}{
		{name: "repeatable read", begin: func(t *testing.T) *quarry.Tx {
			begin := quarrypgx.Tx(beginTx(t, ctx, c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}))
			return begin
		}},
		{name: "serializable", begin: func(t *testing.T) *quarry.Tx {
			begin := quarrypgx.Tx(beginTx(t, ctx, c, pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly}))
			return begin
		}},
		{name: "read committed", refused: "READ COMMITTED", begin: func(t *testing.T) *quarry.Tx {
			begin := quarrypgx.Tx(beginTx(t, ctx, c, pgx.TxOptions{}))
			return begin
		}},
		{name: "begun by the provider", refused: "READ COMMITTED", begin: func(t *testing.T) *quarry.Tx {
			tx, err := c.provider.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
			return tx
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scoped, err := c.products.In(tc.begin(t))
			require.NoError(t, err)
			req := listRequest(t, scoped, walkQuery)
			page, err := scoped.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			if tc.refused != "" {
				require.ErrorIs(t, err, quarry.ErrSnapshotIsolation)
				require.ErrorContains(t, err, "quarry: products: snapshot: ")
				require.ErrorContains(t, err, "("+tc.refused+")")
				assert.Nil(t, page)
				page, err = scoped.List(ctx, req, c.scopeA)
				require.NoError(t, err, "the transaction is usable")
			}
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
			assert.EqualValues(t, 4, *page.PageInfo.TotalCount)
			assert.Equal(t, []string{"blue", "red"}, page.Relations["labels"][c.ids["a"].String()])
		})
	}
}

// beginTx begins a transaction on the catalog's pool under opts, rolled
// back at cleanup unless the test settled it.
func beginTx(t *testing.T, ctx context.Context, c *catalog, opts pgx.TxOptions) pgx.Tx {
	t.Helper()
	tx, err := c.pool.BeginTx(ctx, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	return tx
}

// A list in one snapshot whose batch fails rolls its transaction back: the
// pool's one connection goes back idle, kept rather than discarded, and
// serves the next list. The batch that fails is the first of two, which
// BEGIN leads and no COMMIT ends; the last of two, which COMMIT ends; or the
// only one, which holds both.
func TestList_OneSnapshotFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name          string
		query         string
		table, column string
		statement     string
	}{
		{"the first of two batches", walkQuery, "products", "category", "page"},
		{"the last of two batches", walkQuery, "product_labels", "label_id", "include labels"},
		{"the only batch", strings.Replace(walkQuery, "&include=labels", "", 1), "products", "category", "page"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalog(t)
			ctx := testContext(t)
			o := c.observed(t, 1)
			req := listRequest(t, o.products, tc.query)
			_, err := o.products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			require.NoError(t, err)
			before := o.await(t, ctx, c, "true", 1)

			rename(t, ctx, c, tc.table, tc.column, "renamed")
			page, err := o.products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			failed, ok := errors.AsType[*quarry.StatementError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.statement, failed.Statement)
			assert.Nil(t, page)
			o.ended(t, ctx, c)
			assert.Equal(t, before, o.await(t, ctx, c, "true", 1), "the connection was rolled back and kept")

			rename(t, ctx, c, tc.table, "renamed", tc.column)
			page, err = o.products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
		})
	}
}

// A failed list in one snapshot whose ROLLBACK goes unconfirmed, here sent
// after its settle timeout passed, leaves its connection in the
// transaction, and the pool discards it: the backend that held the
// transaction ends, and a new connection serves the next list.
func TestList_OneSnapshotUnconfirmedRollbackDiscards(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	products := newProducts(provider(t, ctx, o.pool, quarrypgx.SettleTimeout(time.Nanosecond)))
	req := listRequest(t, products, walkQuery)
	_, err := products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
	require.NoError(t, err)
	before := o.await(t, ctx, c, "true", 1)

	rename(t, ctx, c, "products", "category", "renamed")
	page, err := products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
	require.ErrorIs(t, err, context.DeadlineExceeded, "the rollback's settle timeout")
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "page", failed.Statement)
	assert.Nil(t, page)
	o.await(t, ctx, c, fmt.Sprintf("pid = %d", before[0]), 0)

	rename(t, ctx, c, "products", "renamed", "category")
	page, err = products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
	assert.NotEqual(t, before, o.await(t, ctx, c, "true", 1), "a new connection")
}

// rename renames table's column from to to, on the catalog's own pool.
func rename(t *testing.T, ctx context.Context, c *catalog, table, from, to string) {
	t.Helper()
	_, err := c.pool.Exec(ctx, `ALTER TABLE `+table+` RENAME COLUMN `+from+` TO `+to)
	require.NoError(t, err)
}

// A failing statement returns the database's error as the statement it
// failed, the batch closed. The statement names a column renamed after the
// catalog check passed, whose verdict holds for the resource's life.
func TestList_StatementErrors(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	require.NoError(t, c.provider.Check(ctx))
	_, err := c.pool.Exec(ctx, `ALTER TABLE products RENAME COLUMN category TO kind`)
	require.NoError(t, err)
	_, err = listProducts(t, ctx, c.products, "", c.scopeA)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "42703", pgErr.Code, "undefined column")
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "products", failed.Table)
	assert.Equal(t, "page", failed.Statement)
	require.ErrorContains(t, err, "quarry: products: page: ")

	page, err := listProducts(t, ctx, c.products, "", c.scopeA)
	require.Error(t, err, "the column is still missing")
	assert.Nil(t, page)
	_, err = c.pool.Exec(ctx, `ALTER TABLE products RENAME COLUMN kind TO category`)
	require.NoError(t, err)
	page, err = listProducts(t, ctx, c.products, "", c.scopeA)
	require.NoError(t, err, "the pool's connections are usable after the failed batch")
	assert.Len(t, page.Items, 2)
}

// mergePatch is body, a JSON Merge Patch, parsed by r.
func mergePatch[T any](t *testing.T, r *quarry.Resource[T], body string) *patch.ParsedPatch {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	return p
}

func labels(t *testing.T, c *catalog, name string, tenant uuid.UUID) []string {
	t.Helper()
	rows, err := c.pool.Query(testContext(t), `SELECT label_id FROM product_labels WHERE product_id = $1 AND tenant_id = $2 ORDER BY label_id`, c.ids[name], tenant)
	require.NoError(t, err)
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return out
}

// An update changes and returns the scope's target rows only, and changes
// the memberships of those rows only, together.
func TestUpdate_ChangesTheScopesTargetsAndTheirRelations(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)

	got, err := c.products.Update(ctx, mergePatch(t, c.products, `{"price":45,"labels":["sale","red"]}`), quarry.ByIDs(c.ids["a"], c.ids["d"], c.ids["g"]), c.scopeA)
	require.NoError(t, err)
	require.Len(t, got.Changed, 1, "d is deleted, g is B's")
	assert.Empty(t, got.Unchanged)
	assert.Equal(t, c.ids["a"], got.Changed[0].ID)
	assert.Equal(t, 45.0, got.Changed[0].Price)
	assert.Equal(t, int64(2), got.RelationRows, "blue removed, sale added")
	assert.Equal(t, []string{"red", "sale"}, labels(t, c, "a", c.tenantA))
	assert.Equal(t, []string{"green"}, labels(t, c, "a", c.tenantB), "B's pair for a is B's")
	assert.Equal(t, []string{"red"}, labels(t, c, "g", c.tenantB))

	only, err := c.products.Update(ctx, mergePatch(t, c.products, `{"labels":[]}`), quarry.ByID(c.ids["b"]), c.scopeA)
	require.NoError(t, err)
	require.Len(t, only.Changed, 1, "a relation-only patch that moves a membership writes its owner")
	assert.Empty(t, only.Unchanged)
	assert.Equal(t, int64(1), only.RelationRows, "red removed")
	assert.Empty(t, labels(t, c, "b", c.tenantA))
	again, err := c.products.Update(ctx, mergePatch(t, c.products, `{"labels":[]}`), quarry.ByID(c.ids["b"]), c.scopeA)
	require.NoError(t, err)
	assert.Empty(t, again.Changed)
	require.Len(t, again.Unchanged, 1)
	assert.Zero(t, again.RelationRows, "no membership changed")

	read, err := c.products.Update(ctx, mergePatch(t, c.products, `{}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	assert.Empty(t, read.Changed)
	require.Len(t, read.Unchanged, 1, "an empty patch reads the row")
	assert.Equal(t, 45.0, read.Unchanged[0].Price)

	none, err := c.products.Update(ctx, mergePatch(t, c.products, `{"price":1}`), quarry.ByID(c.ids["a"]), quarry.Scope{Tenant: c.tenantB.String()})
	require.NoError(t, err)
	assert.Zero(t, none, "another tenant updates nothing")
}

// versioned reads products with a version and a stamp the server moves.
type versioned struct {
	ID        uuid.UUID  `json:"id"         db:"id"         quarry:"filter,sort" indexed:"true"`
	TenantID  uuid.UUID  `json:"tenant_id"  db:"tenant_id"`
	Price     float64    `json:"price"      db:"price"      quarry:"filter,patch"`
	Version   int64      `json:"version"    db:"version"`
	UpdatedAt *time.Time `json:"updated_at" db:"updated_at"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	Labels    []string   `json:"labels"     db:"-"          quarry:"filter,include,patch" relation:"product_labels,product_id,label_id,id,tenant_id" indexed:"true"`
}

func versionedProducts(p *quarry.Provider) *quarry.Resource[versioned] {
	r := quarry.MustNew[versioned](p, "products", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
	return r
}

// countedProduct reads its label count through an expression over the
// junction, so an update that changes memberships rereads its rows.
type countedProduct struct {
	ID         uuid.UUID  `json:"id"          db:"id"          quarry:"filter,sort" indexed:"true"`
	TenantID   uuid.UUID  `json:"tenant_id"   db:"tenant_id"`
	Price      float64    `json:"price"       db:"price"       quarry:"filter,patch"`
	Version    int64      `json:"version"     db:"version"`
	LabelCount int64      `json:"label_count" db:"label_count"`
	DeletedAt  *time.Time `json:"deleted_at"  db:"deleted_at"`
	Labels     []string   `json:"labels"      db:"-"           quarry:"filter,include,patch" relation:"product_labels,product_id,label_id,id,tenant_id" indexed:"true"`
}

func countedProducts(p *quarry.Provider) *quarry.Resource[countedProduct] {
	r := quarry.MustNew[countedProduct](p, "products", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
		quarry.ReadExpr("label_count", quarry.SQL(`(SELECT count(*) FROM product_labels l WHERE l.product_id = "products"."id" AND l.tenant_id = "products"."tenant_id")`)))
	return r
}

// updateIn applies p to target under s on r, or with inTx in a
// transaction of the caller's that commits it, r scoped to it.
func updateIn[T any](t *testing.T, ctx context.Context, pool *pgxpool.Pool, inTx bool, r *quarry.Resource[T], p *patch.ParsedPatch, target quarry.Target, s quarry.Scope, opts ...quarry.UpdateOption) quarry.UpdateResult[T] {
	t.Helper()
	if !inTx {
		res, err := r.Update(ctx, p, target, s, opts...)
		require.NoError(t, err)
		return res
	}
	var res quarry.UpdateResult[T]
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		scoped, err := r.In(quarrypgx.Tx(tx))
		if err != nil {
			return err
		}
		res, err = scoped.Update(ctx, p, target, s, opts...)
		return err
	}))
	return res
}

// A SkipUnchanged plan, on a pool or in the caller's transaction, writes,
// stamps and counts only the rows it changes, reports them apart from the
// targets it left as they were, and changes the memberships of both; with
// computed columns over the pairs, both sides are read again after them.
func TestUpdate_SkipUnchanged(t *testing.T) {
	guardedOpts := []quarry.UpdateOption{quarry.StampSQL("updated_at", "now()"), quarry.Increment("version"), quarry.SkipUnchanged()}
	for name, inTx := range map[string]bool{"on the pool": false, "in the caller's transaction": true} {
		t.Run(name, func(t *testing.T) {
			setup := func(t *testing.T) (*catalog, context.Context, *quarry.Resource[versioned]) {
				c := newCatalog(t)
				ctx := testContext(t)
				_, err := c.pool.Exec(ctx, `ALTER TABLE products ADD COLUMN version bigint NOT NULL DEFAULT 1, ADD COLUMN updated_at timestamptz`)
				require.NoError(t, err)
				products := versionedProducts(c.provider)
				return c, ctx, products
			}
			// guarded is a SkipUnchanged update of body, whose plan reads
			// every target before it writes.
			guarded := func(t *testing.T, ctx context.Context, c *catalog, r *quarry.Resource[versioned], body string, target quarry.Target) quarry.UpdateResult[versioned] {
				t.Helper()
				p := mergePatch(t, r, body)
				plan, err := r.BuildUpdate(p, target, c.scopeA, guardedOpts...)
				require.NoError(t, err)
				require.NotNil(t, plan.Current)
				guarded := updateIn(t, ctx, c.pool, inTx, r, p, target, c.scopeA, guardedOpts...)
				return guarded
			}

			t.Run("columns and relations", func(t *testing.T) {
				c, ctx, r := setup(t)
				body := `{"price":50,"labels":["red","sale"]}`
				got := guarded(t, ctx, c, r, body, quarry.ByIDs(c.ids["a"], c.ids["b"], c.ids["d"], c.ids["g"]))
				require.Len(t, got.Changed, 2, "b's price moved, and a's memberships though it already cost 50; d is deleted, g is B's")
				assert.Empty(t, got.Unchanged)
				for _, row := range got.Changed {
					assert.InDelta(t, 50.0, row.Price, 0, "%v", c.names(row.ID))
					assert.Equal(t, int64(2), row.Version, "%v", c.names(row.ID))
					assert.NotNil(t, row.UpdatedAt, "%v", c.names(row.ID))
				}
				assert.Equal(t, int64(3), got.RelationRows, "a's blue removed, a's and b's sale added")
				assert.Equal(t, []string{"red", "sale"}, labels(t, c, "a", c.tenantA))
				assert.Equal(t, []string{"red", "sale"}, labels(t, c, "b", c.tenantA))
				assert.Equal(t, []string{"green"}, labels(t, c, "a", c.tenantB), "another tenant's pair stays")

				again := guarded(t, ctx, c, r, body, quarry.ByIDs(c.ids["a"], c.ids["b"]))
				assert.Empty(t, again.Changed, "neither a column nor a membership moves")
				require.Len(t, again.Unchanged, 2)
				assert.Zero(t, again.RelationRows)
				for _, row := range again.Unchanged {
					assert.Equal(t, int64(2), row.Version, "the unchanged row keeps its version: %v", c.names(row.ID))
				}
				var version int64
				require.NoError(t, c.pool.QueryRow(ctx, `SELECT version FROM products WHERE id = $1`, c.ids["a"]).Scan(&version))
				assert.Equal(t, int64(2), version, "the stored unchanged row was not written")

				assert.Zero(t, guarded(t, ctx, c, r, `{"price":50}`, quarry.ByID(c.ids["g"])), "another tenant's row is not found")
			})
			t.Run("columns alone", func(t *testing.T) {
				c, ctx, r := setup(t)
				got := guarded(t, ctx, c, r, `{"price":50}`, quarry.ByIDs(c.ids["a"], c.ids["b"]))
				require.Len(t, got.Changed, 1)
				require.Len(t, got.Unchanged, 1)
				assert.Equal(t, []string{"b"}, c.names(got.Changed[0].ID))
				assert.Equal(t, []string{"a"}, c.names(got.Unchanged[0].ID))
				assert.Zero(t, got.RelationRows)
			})
			t.Run("a reread", func(t *testing.T) {
				c, ctx, _ := setup(t)
				counted := countedProducts(c.provider)
				got := updateIn(t, ctx, c.pool, inTx, counted, mergePatch(t, counted, `{"price":50,"labels":["red"]}`),
					quarry.ByIDs(c.ids["a"], c.ids["b"]), c.scopeA, quarry.Increment("version"), quarry.SkipUnchanged())
				require.Len(t, got.Changed, 2, "b's price moved, and a's memberships")
				assert.Empty(t, got.Unchanged)
				for _, row := range got.Changed {
					assert.Equal(t, int64(1), row.LabelCount, "the count is read after the relation statements: %v", c.names(row.ID))
					assert.Equal(t, int64(2), row.Version, "the reread keeps the write, a's touch included: %v", c.names(row.ID))
				}
				assert.Equal(t, int64(1), got.RelationRows, "a's blue removed")
			})
		})
	}
}

// A membership change that fails undoes the row change with it.
func TestUpdate_RelationFailureRollsBackTheRow(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	_, err := c.products.Update(ctx, mergePatch(t, c.products, `{"name":"renamed","labels":["forbidden"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23514", pgErr.Code, "check violation")
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "products", failed.Table)
	assert.Equal(t, "relations", failed.Statement)

	var name string
	require.NoError(t, c.pool.QueryRow(ctx, `SELECT name FROM products WHERE id = $1`, c.ids["a"]).Scan(&name))
	assert.Equal(t, "a", name)
	assert.Equal(t, []string{"blue", "red"}, labels(t, c, "a", c.tenantA))
}

// Inside the caller's transaction an update is a savepoint: the caller's
// rollback undoes it.
func TestUpdate_InTheCallersTransaction(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	tx, err := c.pool.Begin(ctx)
	require.NoError(t, err)
	scoped, err := c.products.In(quarrypgx.Tx(tx))
	require.NoError(t, err)
	got, err := scoped.Update(ctx, mergePatch(t, scoped, `{"name":"renamed","labels":["new"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	require.Len(t, got.Changed, 1)
	require.NoError(t, tx.Rollback(ctx))

	assert.Equal(t, "a", c.name(t, ctx, "a"))
	assert.Equal(t, []string{"blue", "red"}, labels(t, c, "a", c.tenantA))
}

// A failed update in the caller's transaction rolls back to its savepoint:
// the transaction keeps what ran before it and stays usable, and its commit
// keeps an update that ran after.
func TestUpdate_FailedInTheCallersTransactionLeavesItUsable(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	tx, err := c.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE products SET name = 'before' WHERE id = $1`, c.ids["b"])
	require.NoError(t, err)
	scoped, err := c.products.In(quarrypgx.Tx(tx))
	require.NoError(t, err)

	_, err = scoped.Update(ctx, mergePatch(t, scoped, `{"name":"renamed","labels":["forbidden"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23514", pgErr.Code, "check violation")

	got, err := scoped.Update(ctx, mergePatch(t, scoped, `{"labels":["after"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err, "the transaction is not aborted")
	assert.Equal(t, int64(3), got.RelationRows, "blue and red removed, after added")
	require.NoError(t, tx.Commit(ctx))

	assert.Equal(t, "a", c.name(t, ctx, "a"), "the failed update's write is gone")
	assert.Equal(t, "before", c.name(t, ctx, "b"), "the caller's own write is kept")
	assert.Equal(t, []string{"after"}, labels(t, c, "a", c.tenantA))
}

// A transaction the provider begins holds several operations until it
// commits, and a rollback after the commit does nothing.
func TestProvider_BeginHoldsOperationsUntilCommit(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	tx, err := c.provider.Begin(ctx)
	require.NoError(t, err)
	scoped, err := c.products.In(tx)
	require.NoError(t, err)
	_, err = scoped.Update(ctx, mergePatch(t, scoped, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	page, err := listProducts(t, ctx, scoped, "name=renamed", c.scopeA)
	require.NoError(t, err)
	assert.Len(t, page.Items, 1, "the transaction reads its own write")
	assert.Equal(t, "a", c.name(t, ctx, "a"), "outside it the write is not yet visible")

	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, tx.Rollback(ctx), "a rollback after the commit does nothing")
	assert.Equal(t, "renamed", c.name(t, ctx, "a"))

	rolled, err := c.provider.Begin(ctx)
	require.NoError(t, err)
	scoped, err = c.products.In(rolled)
	require.NoError(t, err)
	_, err = scoped.Update(ctx, mergePatch(t, scoped, `{"name":"discarded"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	require.NoError(t, rolled.Rollback(ctx))
	assert.Equal(t, "renamed", c.name(t, ctx, "a"))
}

// The provider opens under either code-point collation PostgreSQL 17+
// has, and names itself postgres.
func TestNew_OpensUnderEitherCollation(t *testing.T) {
	c := &catalog{config: pgtest.PostgresPoolConfig(t)}
	ctx := testContext(t)
	pool := c.open(t, ctx, pgx.QueryExecModeCacheStatement)
	for _, opts := range [][]quarrypgx.Option{nil, {quarrypgx.Collation(filter.CollationC)}, {quarrypgx.Collation(filter.CollationPgCUTF8)}} {
		p := provider(t, ctx, pool, opts...)
		assert.Equal(t, quarrypgx.Name, p.Name())
	}
}

type credential struct {
	ID         uuid.UUID `json:"id"          db:"id"          quarry:"filter,sort"`
	TenantID   uuid.UUID `json:"tenant_id"   db:"tenant_id"`
	Name       string    `json:"name"        db:"name"        quarry:"filter,sort,patch"`
	SecretHash string    `json:"-"           db:"secret_hash"`
}

// A resource that does not read a sensitive column scans its pages and
// update results with that field zero; the column never leaves the database.
func TestReadColumns_LeaveSensitiveColumnsInTheDatabase(t *testing.T) {
	c := &catalog{config: pgtest.PostgresPoolConfig(t)}
	ctx := testContext(t)
	pool := c.open(t, ctx, pgx.QueryExecModeCacheStatement)
	_, err := pool.Exec(ctx, `CREATE TABLE credentials (id uuid PRIMARY KEY, tenant_id uuid NOT NULL, name text NOT NULL, secret_hash text NOT NULL)`)
	require.NoError(t, err)
	tenant, id := uuid.New(), uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO credentials VALUES ($1, $2, 'deploy', 'h4sh')`, id, tenant)
	require.NoError(t, err)

	creds := quarry.MustNew[credential](provider(t, ctx, pool), "credentials", quarry.TenantColumn("tenant_id"), quarry.ReadColumns("id", "tenant_id", "name"))
	scope := quarry.Scope{Tenant: tenant.String()}
	page, err := creds.List(ctx, nil, scope)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "deploy", page.Items[0].Name)
	assert.Empty(t, page.Items[0].SecretHash)

	res, err := creds.Update(ctx, mergePatch(t, creds, `{"name":"ci"}`), quarry.ByID(id), scope)
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	assert.Equal(t, "ci", res.Changed[0].Name)
	assert.Empty(t, res.Changed[0].SecretHash)
}
