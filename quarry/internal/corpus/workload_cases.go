//go:build integration

package corpus

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
)

// The tenants the workload reads and writes: lists and facets read one,
// updates write another, so a timed update never changes what a list
// answers. wlPageLen is the products' default page size.
const (
	wlReader  = 2
	wlWriter  = 3
	wlPageLen = 25
)

func wlReadScope() quarry.Scope {
	scope := quarry.Scope{Tenant: strconv.Itoa(wlReader)}
	return scope
}

func wlWriteScope() quarry.Scope {
	scope := quarry.Scope{Tenant: strconv.Itoa(wlWriter)}
	return scope
}

// The writer's products the updates write, every fourth id being the
// writer's: update/price writes the first, update/status-batch the twenty
// after it. A timed update leaves its rows as its last run wrote them, one
// patch or the other, so the two write disjoint rows and neither's answer
// depends on how many times the other ran.
const wlRepriced = int64(wlWriter)

func wlBatch() []int64 {
	ids := make([]int64, 20)
	for i := range ids {
		ids[i] = wlRepriced + int64(4*(i+1))
	}
	return ids
}

// wlCases are the workload's requests, each a page, facets or update a
// catalog API serves.
func wlCases() []wlCase {
	recent := func(q wlSQL) (string, []any) {
		args := []any{wlReader, "active"}
		return "WHERE tenant_id = {1} AND status = {2} ORDER BY created_at DESC, id DESC", args
	}
	byName := func(q wlSQL) (string, []any) {
		args := []any{wlReader}
		s := "WHERE tenant_id = {1} ORDER BY name" + q.codePoints() + ", id"
		return s, args
	}
	cases := []wlCase{
		wlListCase("list/recent-active", "status=active&sort=-created_at", recent,
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_status_created"}}},
				Postgres: {"page": {indexes: []string{"wl_products_status_created"}, rows: 30}},
			}).allocating(map[Kind]float64{Memory: 500, SQLite: 750, Postgres: 450}),
		// A seek past the first page is an index span, not a filter over
		// the rows before it: the second page reads as few rows as the first.
		wlNextPageCase("list/recent-active-next", "status=active&sort=-created_at", recent,
			func(q wlSQL, last wlRow) (string, []any) {
				args := []any{wlReader, "active", last.created, last.ID}
				return "WHERE tenant_id = {1} AND status = {2} AND (created_at, id) < ({3}, {4}) ORDER BY created_at DESC, id DESC", args
			},
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_status_created"}}},
				Postgres: {"page": {indexes: []string{"wl_products_status_created"}, rows: 30}},
			}).allocating(map[Kind]float64{Memory: 600, SQLite: 850, Postgres: 550}),
		wlListCase("list/name", "sort=name", byName,
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_name"}}},
				Postgres: {"page": {indexes: []string{"wl_products_name"}, rows: 30}},
			}).allocating(map[Kind]float64{Memory: 450, SQLite: 700, Postgres: 400}),
		// A string key's seek compares in code-point order, as its sort
		// does (a collation on PostgreSQL, a plain STRING on CockroachDB),
		// so the index that serves the sort serves the seek as a span.
		wlNextPageCase("list/name-next", "sort=name", byName,
			func(q wlSQL, last wlRow) (string, []any) {
				args := []any{wlReader, last.Name, last.ID}
				name := "name" + q.codePoints()
				s := "WHERE tenant_id = {1} AND (" + name + ", id) > ({2}, {3}) ORDER BY " + name + ", id"
				return s, args
			},
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_name"}}},
				Postgres: {"page": {indexes: []string{"wl_products_name"}, rows: 30}},
			}).allocating(map[Kind]float64{Memory: 500, SQLite: 750, Postgres: 500}),
		wlListCase("list/price-range", `filter={"price":{"$gte":10,"$lt":50}}&sort=price`,
			func(q wlSQL) (string, []any) {
				args := []any{wlReader, 10.0, 50.0}
				return "WHERE tenant_id = {1} AND price >= {2} AND price < {3} ORDER BY price, id", args
			},
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_price"}}},
				Postgres: {"page": {indexes: []string{"wl_products_price"}, rows: 30}},
				// The page reads the range's numbers and its NaNs as two
				// segments of a page each, the NaNs' empty: the filter holds
				// NaN above every number, past the range.
				Cockroach: {"page": {indexes: []string{"wl_products_price"}, rows: 52,
					sorted: "a float key sorts NaN after +Infinity by an expression no index orders (cockroachdb/cockroach#98681): a sort of the segments' rows"}},
			}).allocating(map[Kind]float64{Memory: 500, SQLite: 750, Postgres: 500, Cockroach: 550}),
		wlListCase("list/rating", "sort=rating",
			func(q wlSQL) (string, []any) {
				args := []any{wlReader}
				return "WHERE tenant_id = {1} ORDER BY rating NULLS LAST, id", args
			},
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_rating"}}},
				Postgres: {"page": {indexes: []string{"wl_products_rating"}, rows: 30}},
				// The numbers, the NaNs and the NULLs are three index spans of a
				// page each, whose keys the page then reads by the primary key.
				Cockroach: {"page": {indexes: []string{"wl_products_rating", "wl_products_pkey"}, rows: 156,
					sorted: "no CockroachDB index orders NULLS LAST, nor a float key's NaN expression: a top-k of the segments' rows"}},
			}).allocating(map[Kind]float64{Memory: 450, SQLite: 650, Postgres: 400, Cockroach: 500}),
		wlListCase("list/supplier-country", `filter={"supplier":{"$is":{"country":"DE"}}}&sort=-created_at`,
			func(q wlSQL) (string, []any) {
				args := []any{wlReader, "DE"}
				return "WHERE tenant_id = {1} AND EXISTS (SELECT 1 FROM wl_suppliers s WHERE s.id = p.supplier_id AND s.tenant_id = {1} AND s.country = {2}) ORDER BY created_at DESC, id DESC", args
			},
			map[Kind]map[string]wlBudget{
				SQLite:   {"page": {indexes: []string{"wl_products_created"}}},
				Postgres: {"page": {indexes: []string{"wl_products_created", "wl_suppliers_pkey"}, rows: 400}},
				Cockroach: {"page": {indexes: []string{"wl_suppliers_country", "wl_products_supplier"}, rows: 1500,
					sorted: "CockroachDB joins the country's suppliers to their products, then takes the newest"}},
			}).allocating(map[Kind]float64{Memory: 600, SQLite: 800, Postgres: 550, Cockroach: 500}),
		wlListCase("list/tag", `filter={"tags":{"$some":{"name":"tag-03"}}}&sort=-created_at`,
			func(q wlSQL) (string, []any) {
				args := []any{wlReader, "tag-03"}
				return "WHERE tenant_id = {1} AND EXISTS (SELECT 1 FROM wl_product_tags pt JOIN wl_tags t ON t.id = pt.tag_id WHERE pt.product_id = p.id AND pt.tenant_id = {1} AND t.tenant_id = {1} AND t.name = {2}) ORDER BY created_at DESC, id DESC", args
			},
			map[Kind]map[string]wlBudget{
				SQLite: {"page": {indexes: []string{"wl_products_created", "wl_product_tags_tenant"}}},
				Postgres: {"page": {indexes: []string{"wl_product_tags_tag"}, rows: 1000,
					sorted:    "the tag's products, a few hundred, are found through the pair table, then the newest taken",
					estimates: "a pair's and a product's tenant follow from its tag and its id, which PostgreSQL's per-column statistics take as independent of the tenant floor"}},
			}).allocating(map[Kind]float64{Memory: 950, SQLite: 850, Postgres: 550}),
		// A document's set matches a third of the rows (color) or nearly half
		// (labels), which the creation index walks for a page, or none, which
		// the document's index finds: each planner must tell them apart from
		// its statistics.
		wlDocCase("list/color", "color", false, []string{"red", "teal"}, map[Kind]map[string]wlBudget{
			SQLite:   {"page": {indexes: []string{"wl_products_created"}}},
			Postgres: {"page": {indexes: []string{"wl_products_created"}, rows: 150}},
		}).allocating(map[Kind]float64{Memory: 550, SQLite: 800, Postgres: 500}),
		wlDocCase("list/color-absent", "color", false, []string{"purple", "mauve"}, map[Kind]map[string]wlBudget{
			SQLite:   {"page": {indexes: []string{"wl_products_created"}}},
			Postgres: {"page": {indexes: []string{"wl_products_attrs"}, rows: 10, sorted: "the document's index finds no row, and the sort orders none"}},
		}).allocating(map[Kind]float64{Memory: 150, SQLite: 350, Postgres: 300}),
		wlDocCase("list/labels", "labels", true, []string{"eco", "promo"}, map[Kind]map[string]wlBudget{
			SQLite:   {"page": {indexes: []string{"wl_products_created"}}},
			Postgres: {"page": {indexes: []string{"wl_products_created"}, rows: 150}},
		}).allocating(map[Kind]float64{Memory: 550, SQLite: 850, Postgres: 550}),
		wlDocCase("list/labels-absent", "labels", true, []string{"vintage", "clearance"}, map[Kind]map[string]wlBudget{
			SQLite:   {"page": {indexes: []string{"wl_products_created"}}},
			Postgres: {"page": {indexes: []string{"wl_products_attrs"}, rows: 10, sorted: "the document's index finds no row, and the sort orders none"}},
		}).allocating(map[Kind]float64{Memory: 200, SQLite: 350, Postgres: 350}),
		wlTotalCase().allocating(map[Kind]float64{Memory: 350, SQLite: 700, Postgres: 450}),
		// The memory provider counts a relation facet's owners outside SQL,
		// pair by pair (filter.ResolveRelationFacet): its allocations grow
		// with the pairs of the rows the filter selects.
		wlFacetsCase().allocating(map[Kind]float64{Memory: 35050, SQLite: 1150, Postgres: 1150}),
		wlIncludeCase().allocating(map[Kind]float64{Memory: 1500, SQLite: 1500, Postgres: 1150}),
		wlUpdateCase("update/price", []int64{wlRepriced}, `{"price":12.5}`, `{"price":13.5}`,
			func(q wlSQL, alt bool) (string, []any) {
				price := 12.5
				if alt {
					price = 13.5
				}
				args := []any{price, wlWriter, wlRepriced}
				return "SET price = {1} WHERE tenant_id = {2} AND id = {3}", args
			},
			map[Kind]map[string]wlBudget{
				SQLite:    {"owner": {indexes: []string{"INTEGER PRIMARY KEY"}}},
				Postgres:  {"owner": {indexes: []string{"wl_products_tenant"}, rows: 2}},
				Cockroach: {"owner": {indexes: []string{"wl_products_pkey"}, rows: 2}},
			}).allocating(map[Kind]float64{Memory: 150, SQLite: 250, Postgres: 250}),
		wlUpdateCase("update/status-batch", wlBatch(), `{"status":"draft"}`, `{"status":"active"}`,
			func(q wlSQL, alt bool) (string, []any) {
				status := "draft"
				if alt {
					status = "active"
				}
				in, args := q.inList(3, wlBatch())
				s := "SET status = {1} WHERE tenant_id = {2} AND id " + in
				values := append([]any{status, wlWriter}, args...)
				return s, values
			},
			map[Kind]map[string]wlBudget{
				SQLite:    {"owner": {indexes: []string{"wl_products_tenant"}}},
				Postgres:  {"lock": {indexes: []string{"wl_products_pkey"}, rows: 25}, "owner": {indexes: []string{"wl_products_pkey"}, rows: 25}},
				Cockroach: {"lock": {indexes: []string{"wl_products_tenant"}, rows: 25}, "owner": {indexes: []string{"wl_products_pkey"}, rows: 25}},
			}).
			// PostgreSQL's Lock returns the 25 rows' keys, which Owner binds
			// (locked targets): each key scanned and normalized, and the key
			// set's condition compiled, about 130 allocations SQLite, which
			// takes no row locks, does not make.
			allocating(map[Kind]float64{Memory: 500, SQLite: 650, Postgres: 650}),
	}
	return cases
}

// wlListCase is a list of the reader's products: quarry's request is query,
// the hand-written statement selects the page by the WHERE … ORDER BY …
// that where writes for q's engine.
func wlListCase(name, query string, where func(q wlSQL) (string, []any), budgets map[Kind]map[string]wlBudget) wlCase {
	c := wlCase{
		name: name,
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			q := wlQuery(t, query)
			fn := func(ctx context.Context) (wlAnswer, error) {
				answer, err := wlList(ctx, c, q)
				return answer, err
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			clause, args := where(q)
			hand := func(ctx context.Context) (wlAnswer, error) {
				_, answer, err := q.page(ctx, clause, args...)
				return answer, err
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			statements := wlListStatements(t, c, wlQuery(t, query))
			return statements
		},
		budgets: budgets,
	}
	return c
}

// wlDocCase is the reader's newest products whose attributes' member, a
// string or, when element, an array of strings, is or holds one of values:
// quarry's `$in`, or `$some` of an element `$in`. The hand-written statement
// tests the member as each engine's documents are indexed: by containment
// on PostgreSQL and CockroachDB, by its JSON value on SQLite.
func wlDocCase(name, member string, element bool, values []string, budgets map[Kind]map[string]wlBudget) wlCase {
	set, err := json.Marshal(values)
	if err != nil {
		panic("corpus: a set of strings marshals: " + err.Error())
	}
	test := `{"attrs.` + member + `":{"$in":` + string(set) + `}}`
	if element {
		test = `{"attrs.` + member + `":{"$some":{"$in":` + string(set) + `}}}`
	}
	docCase := wlListCase(name, "filter="+test+"&sort=-created_at",
		func(q wlSQL) (string, []any) {
			test, args := q.docIn(2, member, element, values)
			s := "WHERE tenant_id = {1} AND " + test + " ORDER BY created_at DESC, id DESC"
			items := append([]any{wlReader}, args...)
			return s, items
		},
		budgets)
	return docCase
}

// wlNextPageCase is the second page of a list: quarry's request is query
// with the first page's end cursor, the hand-written statement seeks past
// the last row of the page first selects, by the WHERE … ORDER BY … that
// seek writes for q's engine.
func wlNextPageCase(name, query string, first func(q wlSQL) (string, []any), seek func(q wlSQL, last wlRow) (string, []any), budgets map[Kind]map[string]wlBudget) wlCase {
	next := func(t testing.TB, c wlCatalog) url.Values {
		t.Helper()
		q := wlQuery(t, query)
		req, err := c.products.ParseList(q)
		require.NoError(t, err)
		first, err := c.products.List(t.Context(), req, wlReadScope())
		require.NoError(t, err)
		require.True(t, first.PageInfo.HasNextPage)
		q.Set(filter.ParamCursor, string(first.PageInfo.EndCursor))
		return q
	}
	c := wlCase{
		name: name,
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			q := next(t, c)
			fn := func(ctx context.Context) (wlAnswer, error) {
				answer, err := wlList(ctx, c, q)
				return answer, err
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			clause, args := first(q)
			rows, _, err := q.page(t.Context(), clause, args...)
			require.NoError(t, err)
			require.Len(t, rows, wlPageLen, "%s's first page is full", name)
			clause, args = seek(q, rows[wlPageLen-1])
			hand := func(ctx context.Context) (wlAnswer, error) {
				_, answer, err := q.page(ctx, clause, args...)
				return answer, err
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			statements := wlListStatements(t, c, next(t, c))
			return statements
		},
		budgets: budgets,
	}
	return c
}

// wlTotalCase is a first page in key order with its total.
func wlTotalCase() wlCase {
	const query = "status=active&include_total=exact"
	c := wlCase{
		name: "list/total",
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			q := wlQuery(t, query)
			fn := func(ctx context.Context) (wlAnswer, error) {
				answer, err := wlList(ctx, c, q)
				return answer, err
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			hand := func(ctx context.Context) (wlAnswer, error) {
				_, answer, err := q.page(ctx, "WHERE tenant_id = {1} AND status = {2} ORDER BY id", wlReader, "active")
				if err != nil {
					return wlAnswer{}, err
				}
				var total int64
				err = q.db.QueryRowContext(ctx, q.rewrite("SELECT count(*) FROM wl_products WHERE tenant_id = {1} AND status = {2}"), wlReader, "active").Scan(&total)
				answer.Total = &total
				return answer, err
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			statements := wlListStatements(t, c, wlQuery(t, query))
			return statements
		},
		budgets: map[Kind]map[string]wlBudget{
			SQLite: {
				"page":  {indexes: []string{"wl_products_tenant"}},
				"count": {indexes: []string{"wl_products_status_created"}},
			},
			Postgres: {
				"page":  {rows: 400},
				"count": {indexes: []string{"wl_products_status_created"}, rows: 4000},
			},
			Cockroach: {
				"page": {rows: 1500, full: map[string]string{
					"wl_products": "CockroachDB walks the primary key in key order, filtering, rather than join the tenant index's rows to it, while one row in seven matches"}},
				"count": {indexes: []string{"wl_products_status_created"}, rows: 4000},
			},
		},
	}
	return c
}

// wlFacetsCase counts the reader's products under 100 by status, supplier
// and tag.
func wlFacetsCase() wlCase {
	const query = `filter={"price":{"$lt":100}}&facets=status,supplier_id,tags`
	c := wlCase{
		name: "facets/status-supplier-tags",
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			q := wlQuery(t, query)
			fn := func(ctx context.Context) (wlAnswer, error) {
				req, err := c.products.ParseFacets(q)
				if err != nil {
					return wlAnswer{}, err
				}
				facets, err := c.products.Facets(ctx, req, wlReadScope())
				answer := wlAnswer{Facets: facets}
				return answer, err
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			queries := map[string]string{
				"status":      "SELECT status, count(*) AS n FROM wl_products WHERE tenant_id = {1} AND price < {2} GROUP BY status ORDER BY n DESC, status" + q.codePoints(),
				"supplier_id": "SELECT supplier_id, count(*) AS n FROM wl_products WHERE tenant_id = {1} AND price < {2} GROUP BY supplier_id ORDER BY n DESC, supplier_id LIMIT 50",
				"tags": "SELECT pt.tag_id, count(DISTINCT p.id) AS n FROM wl_products p JOIN wl_product_tags pt ON pt.product_id = p.id AND pt.tenant_id = {1} JOIN wl_tags t ON t.id = pt.tag_id AND t.tenant_id = {1} " +
					"WHERE p.tenant_id = {1} AND p.price < {2} GROUP BY pt.tag_id ORDER BY n DESC, pt.tag_id LIMIT 50",
			}
			hand := func(ctx context.Context) (wlAnswer, error) {
				answer := wlAnswer{Facets: map[string][]filter.FacetBucket{}}
				for _, facet := range slices.Sorted(maps.Keys(queries)) {
					buckets, err := q.buckets(ctx, queries[facet], wlReader, 100.0)
					if err != nil {
						return wlAnswer{}, err
					}
					answer.Facets[facet] = buckets
				}
				return answer, nil
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			t.Helper()
			req, err := c.products.ParseFacets(wlQuery(t, query))
			require.NoError(t, err)
			fq, err := c.products.BuildFacets(req, wlReadScope())
			require.NoError(t, err)
			statements := map[string]quarry.Statement{"facets": {SQL: fq.SQL, Args: fq.Args}}
			return statements
		},
		budgets: map[Kind]map[string]wlBudget{
			SQLite: {"facets": {indexes: []string{"wl_products_price", "wl_product_tags_tenant"}, sorted: "each facet groups and orders its counts"}},
			Postgres: {"facets": {indexes: []string{"wl_products_price", "wl_product_tags_tenant"}, rows: 10000,
				sorted:    "each facet groups and orders its counts",
				estimates: "the tags facet joins the pairs to the materialized base, whose keys PostgreSQL has no statistics for"}},
		},
	}
	return c
}

// wlIncludeCase is list/recent-active with each product's tags.
func wlIncludeCase() wlCase {
	const query = "status=active&sort=-created_at&include=tags"
	c := wlCase{
		name: "include/tags",
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			q := wlQuery(t, query)
			fn := func(ctx context.Context) (wlAnswer, error) {
				answer, err := wlList(ctx, c, q)
				return answer, err
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			hand := func(ctx context.Context) (wlAnswer, error) {
				_, answer, err := q.page(ctx, "WHERE tenant_id = {1} AND status = {2} ORDER BY created_at DESC, id DESC", wlReader, "active")
				if err != nil {
					return wlAnswer{}, err
				}
				in, ids := q.inList(2, answer.IDs)
				rows, err := q.db.QueryContext(ctx, q.rewrite("SELECT pt.product_id, pt.tag_id FROM wl_product_tags pt JOIN wl_tags t ON t.id = pt.tag_id AND t.tenant_id = {1} "+
					"WHERE pt.tenant_id = {1} AND pt.product_id "+in+" ORDER BY pt.product_id, pt.tag_id"), append([]any{wlReader}, ids...)...)
				if err != nil {
					return wlAnswer{}, err
				}
				defer func() { _ = rows.Close() }()
				answer.Includes = map[string][]string{}
				for rows.Next() {
					var product, tag int64
					err = rows.Scan(&product, &tag)
					if err != nil {
						return wlAnswer{}, err
					}
					key := strconv.FormatInt(product, 10)
					answer.Includes[key] = append(answer.Includes[key], strconv.FormatInt(tag, 10))
				}
				err = rows.Err()
				return answer, err
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			t.Helper()
			q := wlQuery(t, query)
			statements := wlListStatements(t, c, q)
			req, err := c.products.ParseList(q)
			require.NoError(t, err)
			plan, err := c.products.BuildList(req, wlReadScope())
			require.NoError(t, err)
			page, err := c.products.List(t.Context(), req, wlReadScope())
			require.NoError(t, err)
			keys := make([]quarry.Key, len(page.Items))
			for i, p := range page.Items {
				keys[i] = quarry.Key{p.ID}
			}
			includes, err := c.products.IncludeQueries(plan, keys)
			require.NoError(t, err)
			require.Len(t, includes, 1)
			statements["include"] = quarry.Statement{SQL: includes[0].SQL, Args: includes[0].Args}
			return statements
		},
		budgets: map[Kind]map[string]wlBudget{
			SQLite: {
				"page":    {indexes: []string{"wl_products_status_created"}},
				"include": {indexes: []string{"wl_product_tags_tenant"}, sorted: "the pairs are ranked per product, at most the include limit each"},
			},
			Postgres: {
				"page":    {indexes: []string{"wl_products_status_created"}, rows: 30},
				"include": {indexes: []string{"wl_product_tags_tenant"}, rows: 150, sorted: "the pairs are ranked per product, at most the include limit each"},
			},
			// CockroachDB reads each product's pairs by a span of an index:
			// its custom plan the tenant's, (tenant_id, product_id, …), its
			// generic plan, which binds no tenant, the primary key's,
			// (product_id, tag_id).
			Cockroach: {
				"page":    {indexes: []string{"wl_products_status_created"}, rows: 30},
				"include": {rows: 150, sorted: "the pairs are ranked per product, at most the include limit each"},
			},
		},
	}
	return c
}

// wlUpdateCase is a merge patch of the writer's products with ids: body,
// then, when timed, alternately other and body, so every run writes. set is
// the hand-written UPDATE's SET … WHERE … for the same change, the other
// one when alt. The plans judged are those of a write whose first
// statement locked every one of ids, which the fixture holds.
func wlUpdateCase(name string, ids []int64, body, other string, set func(q wlSQL, alt bool) (string, []any), budgets map[Kind]map[string]wlBudget) wlCase {
	target := quarry.ByIDs(anys(ids)...)
	c := wlCase{
		name: name,
		quarry: func(t testing.TB, c wlCatalog) wlRun {
			bodies := [][]byte{[]byte(body), []byte(other)}
			n := 0
			fn := func(ctx context.Context) (wlAnswer, error) {
				p, err := c.products.ParseMergePatch(bodies[n%2])
				n++
				if err != nil {
					return wlAnswer{}, err
				}
				res, err := c.products.Update(ctx, p, target, wlWriteScope())
				if err != nil {
					return wlAnswer{}, err
				}
				updatedAnswer := wlUpdatedAnswer(slices.Concat(res.Changed, res.Unchanged))
				return updatedAnswer, nil
			}
			return fn
		},
		hand: func(t testing.TB, q wlSQL) wlRun {
			n := 0
			hand := func(ctx context.Context) (wlAnswer, error) {
				clause, args := set(q, n%2 == 1)
				n++
				rows, err := q.products(ctx, "UPDATE wl_products "+clause+" RETURNING "+wlColumns, args...)
				if err != nil {
					return wlAnswer{}, err
				}
				products := make([]wlProduct, len(rows))
				for i, r := range rows {
					products[i] = r.wlProduct
				}
				hand := wlUpdatedAnswer(products)
				return hand, nil
			}
			return hand
		},
		statements: func(t testing.TB, c wlCatalog) map[string]quarry.Statement {
			t.Helper()
			p, err := c.products.ParseMergePatch([]byte(body))
			require.NoError(t, err)
			plan, err := c.products.BuildUpdate(p, target, wlWriteScope())
			require.NoError(t, err)
			var locked []quarry.Key
			if plan.Current != nil || plan.Lock != nil {
				for _, id := range ids {
					locked = append(locked, quarry.Key{id})
				}
			}
			owner, err := plan.Owner(locked)
			require.NoError(t, err)
			require.NotNil(t, owner)
			statements := map[string]quarry.Statement{"owner": *owner}
			if plan.Lock != nil {
				statements["lock"] = *plan.Lock
			}
			if plan.Current != nil {
				statements["current"] = *plan.Current
			}
			return statements
		},
		budgets: budgets,
	}
	return c
}

func wlUpdatedAnswer(products []wlProduct) wlAnswer {
	answer := wlAnswer{Updated: make([]wlUpdated, len(products))}
	for i, p := range products {
		answer.Updated[i] = wlUpdated{ID: p.ID, Status: p.Status, Price: p.Price}
	}
	slices.SortFunc(answer.Updated, func(a, b wlUpdated) int {
		compare := cmp.Compare(a.ID, b.ID)
		return compare
	})
	return answer
}

func wlQuery(t testing.TB, query string) url.Values {
	t.Helper()
	q, err := url.ParseQuery(query)
	require.NoError(t, err)
	return q
}

// wlList answers q as a list handler does: parsed, then listed for the
// reader.
func wlList(ctx context.Context, c wlCatalog, q url.Values) (wlAnswer, error) {
	req, err := c.products.ParseList(q)
	if err != nil {
		return wlAnswer{}, err
	}
	page, err := c.products.List(ctx, req, wlReadScope())
	if err != nil {
		return wlAnswer{}, err
	}
	answer := wlAnswer{IDs: make([]int64, len(page.Items)), HasNext: page.PageInfo.HasNextPage, Total: page.PageInfo.TotalCount}
	for i, p := range page.Items {
		answer.IDs[i] = p.ID
	}
	tags, ok := page.Relations["tags"]
	if ok {
		answer.Includes = tags
	}
	return answer, nil
}

// wlListStatements are the statements BuildList compiles q to for the
// reader: the page, and the count and facets when q asks.
func wlListStatements(t testing.TB, c wlCatalog, q url.Values) map[string]quarry.Statement {
	t.Helper()
	req, err := c.products.ParseList(q)
	require.NoError(t, err)
	plan, err := c.products.BuildList(req, wlReadScope())
	require.NoError(t, err)
	statements := map[string]quarry.Statement{"page": plan.Page}
	if plan.Count != nil {
		statements["count"] = *plan.Count
	}
	if plan.Facets != nil {
		statements["facets"] = quarry.Statement{SQL: plan.Facets.SQL, Args: plan.Facets.Args}
	}
	return statements
}

// wlColumns are the columns the hand-written statements select, as the
// products resource reads them.
const wlColumns = "id, tenant_id, supplier_id, name, status, price, rating, created_at, attrs"

// wlSQL writes and runs the hand-written statements on one engine: as a
// developer writes them for that engine, scanning rows with database/sql.
type wlSQL struct {
	kind    Kind
	db      *sql.DB
	dialect sqlDialect
}

func (w wlWorld) sql(t testing.TB) wlSQL {
	t.Helper()
	q := wlSQL{kind: w.engine.Kind, db: w.db, dialect: sqlBackendOf(w.engine).dialect}
	return q
}

// rewrite replaces each {n} of query with the engine's nth placeholder.
func (q wlSQL) rewrite(query string) string {
	var out strings.Builder
	for {
		open := strings.IndexByte(query, '{')
		if open < 0 {
			out.WriteString(query)
			rewrite := out.String()
			return rewrite
		}
		end := strings.IndexByte(query[open:], '}')
		n, err := strconv.Atoi(query[open+1 : open+end])
		if err != nil {
			panic("corpus: a hand-written statement's placeholder is {n}: " + query)
		}
		out.WriteString(query[:open])
		out.WriteString(q.dialect.Placeholder(n))
		query = query[open+end+1:]
	}
}

// codePoints is the collation that orders text by code point on the
// engine: PostgreSQL's pg_c_utf8; SQLite's BINARY and CockroachDB's
// default order so already.
func (q wlSQL) codePoints() string {
	if q.kind == Postgres {
		return " COLLATE pg_c_utf8"
	}
	return ""
}

// docIn tests attrs' member, a string or, when element, an array of
// strings, for one of values, whose first placeholder is the nth: on
// SQLite by the member's JSON value, on PostgreSQL and CockroachDB by an
// OR of containments, which their document indexes serve.
func (q wlSQL) docIn(n int, member string, element bool, values []string) (string, []any) {
	tests := make([]string, len(values))
	args := make([]any, len(values))
	for i, v := range values {
		ph := "{" + strconv.Itoa(n+i) + "}"
		if q.kind == SQLite {
			tests[i], args[i] = ph, v
			continue
		}
		var fragment any = v
		if element {
			fragment = []string{v}
		}
		doc, err := json.Marshal(map[string]any{member: fragment})
		if err != nil {
			panic("corpus: a containment fragment marshals: " + err.Error())
		}
		tests[i], args[i] = "attrs @> "+ph+"::jsonb", string(doc)
	}
	if q.kind != SQLite {
		s := "(" + strings.Join(tests, " OR ") + ")"
		return s, args
	}
	if element {
		s := "EXISTS (SELECT 1 FROM json_each(attrs, '$." + member + "') AS e WHERE e.type = 'text' AND e.value IN (" + strings.Join(tests, ", ") + "))"
		return s, args
	}
	s := "(CASE WHEN json_type(attrs, '$." + member + "') = 'text' THEN json_extract(attrs, '$." + member + "') END) IN (" + strings.Join(tests, ", ") + ")"
	return s, args
}

// inList is a membership test of ids whose first placeholder is the nth:
// PostgreSQL's and CockroachDB's = ANY of one array, SQLite's IN of a
// placeholder each.
func (q wlSQL) inList(n int, ids []int64) (string, []any) {
	if q.kind != SQLite {
		args := []any{ids}
		s := "= ANY({" + strconv.Itoa(n) + "})"
		return s, args
	}
	phs := make([]string, len(ids))
	for i := range ids {
		phs[i] = "{" + strconv.Itoa(n+i) + "}"
	}
	s := "IN (" + strings.Join(phs, ", ") + ")"
	values := anys(ids)
	return s, values
}

// wlRow is a product as a hand-written statement scans it, with its
// creation time as the driver returned it, to seek past.
type wlRow struct {
	wlProduct
	created any
}

// products runs query, which selects wlColumns, and scans its rows.
func (q wlSQL) products(ctx context.Context, query string, args ...any) ([]wlRow, error) {
	rows, err := q.db.QueryContext(ctx, q.rewrite(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []wlRow
	for rows.Next() {
		var r wlRow
		var rating sql.NullFloat64
		var attrs []byte
		err = rows.Scan(&r.ID, &r.TenantID, &r.SupplierID, &r.Name, &r.Status, &r.Price, &rating, &r.created, &attrs)
		if err != nil {
			return nil, err
		}
		if rating.Valid {
			r.Rating = &rating.Float64
		}
		r.Attrs = json.RawMessage(attrs)
		switch created := r.created.(type) {
		case time.Time:
			r.CreatedAt = created
		case string:
			r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		default:
			err = fmt.Errorf("created_at scanned as %T", r.created)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	err = rows.Err()
	return out, err
}

// page is the page the reader's products under clause (WHERE … ORDER BY …)
// begin with: wlPageLen rows, and whether more follow.
func (q wlSQL) page(ctx context.Context, clause string, args ...any) ([]wlRow, wlAnswer, error) {
	rows, err := q.products(ctx, "SELECT "+wlColumns+" FROM wl_products p "+clause+" LIMIT "+strconv.Itoa(wlPageLen+1), args...)
	if err != nil {
		return nil, wlAnswer{}, err
	}
	answer := wlAnswer{HasNext: len(rows) > wlPageLen}
	rows = rows[:min(len(rows), wlPageLen)]
	answer.IDs = make([]int64, len(rows))
	for i, r := range rows {
		answer.IDs[i] = r.ID
	}
	return rows, answer, nil
}

// buckets are query's (key, count) rows as a facet's buckets.
func (q wlSQL) buckets(ctx context.Context, query string, args ...any) ([]filter.FacetBucket, error) {
	rows, err := q.db.QueryContext(ctx, q.rewrite(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []filter.FacetBucket
	for rows.Next() {
		var key any
		var b filter.FacetBucket
		err = rows.Scan(&key, &b.Count)
		if err != nil {
			return nil, err
		}
		switch k := key.(type) {
		case int64:
			b.Key = strconv.FormatInt(k, 10)
		case string:
			b.Key = k
		case []byte:
			b.Key = string(k)
		default:
			err = fmt.Errorf("a facet key scanned as %T", key)
			return nil, err
		}
		out = append(out, b)
	}
	err = rows.Err()
	return out, err
}

func anys[T any](vs []T) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}
