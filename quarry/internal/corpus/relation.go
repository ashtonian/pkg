//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"iter"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// relWidget has a tenant-scoped M2M relation. Owner ids are tenant-local:
// "shared" exists in tenants A and B, and only B's carries tag secret-B.
type relWidget struct {
	ID       string   `json:"id"        db:"id"        quarry:"filter"`
	TenantID string   `json:"tenant_id" db:"tenant_id" quarry:"filter"`
	Status   string   `json:"status"    db:"status"    quarry:"filter,facet"`
	Tags     []string `json:"-"         db:"-"         quarry:"filter,facet,include" filter_ops:"eq,ne,in,nin,null,not_null" relation:"widget_tags,widget_id,tag_id,id,tenant_id"`
}

type relSeed struct {
	tenant, id, status string
	tags               []string
}

func relSeeds() []relSeed {
	seeds := []relSeed{
		{"A", "w1", "active", []string{"red", "blue"}},
		{"A", "w2", "active", []string{"blue"}},
		{"A", "w3", "inactive", nil},
		{"A", "w4", "inactive", []string{"red"}},
		{"A", "shared", "active", nil},
		{"B", "shared", "active", []string{"secret-B"}},
	}
	return seeds
}

type relCase struct {
	filter string
	want   []string
}

// relCases are evaluated for tenant A against a reference row set.
func relCases() map[string]relCase {
	cases := map[string]relCase{
		"eq":                 {`{"tags":"red"}`, []string{"w1", "w4"}},
		"in":                 {`{"tags":{"$in":["red"]}}`, []string{"w1", "w4"}},
		"in empty":           {`{"tags":{"$in":[]}}`, nil},
		"nin":                {`{"tags":{"$nin":["red"]}}`, []string{"shared", "w2", "w3"}},
		"nin empty":          {`{"tags":{"$nin":[]}}`, []string{"shared", "w1", "w2", "w3", "w4"}},
		"ne":                 {`{"tags":{"$ne":"red"}}`, []string{"shared", "w2", "w3"}},
		"null":               {`{"tags":{"$null":true}}`, []string{"shared", "w3"}},
		"not null":           {`{"tags":{"$null":false}}`, []string{"w1", "w2", "w4"}},
		"or with scalar":     {`{"$or":[{"tags":"red"},{"status":"inactive"}]}`, []string{"w1", "w3", "w4"}},
		"two relations":      {`{"$and":[{"tags":"red"},{"tags":"blue"}]}`, []string{"w1"}},
		"not in":             {`{"$not":{"tags":{"$in":["blue"]}}}`, []string{"shared", "w3", "w4"}},
		"other tenant's tag": {`{"tags":{"$in":["secret-B"]}}`, nil},
	}
	return cases
}

// Relation predicates keep set semantics inside AND / OR / NOT, stay inside
// the tenant, and never multiply owners in counts or facets, on each
// backend.
func relationAlgebra(t *testing.T, engine Engine) {
	runOn(t, engine, runRelationAlgebra)
}

func relWidgets() sqlTable {
	table := sqlTable{name: "widgets", key: []string{"tenant_id", "id"}, columns: []sqlColumn{
		column[string]("tenant_id").required(), column[string]("id").required(), column[string]("status").required(),
	}}
	return table
}

func relWidgetTags() sqlTable {
	table := sqlTable{name: "widget_tags", key: []string{"tenant_id", "widget_id", "tag_id"}, columns: []sqlColumn{
		column[string]("tenant_id").required(), column[string]("widget_id").required(), column[string]("tag_id").required(),
	}}
	return table
}

// relParser builds the widgets resource on p.
func relParser(t *testing.T, p *quarry.Provider) *quarry.Resource[relWidget] {
	t.Helper()
	// Unindexed relation predicates exceed the default cost ceiling; the
	// cost gate is orthogonal to the semantics under test. The policy
	// (tenantA), not a tenant column, holds the widgets to tenant A, so the
	// resource is global: the scope's tenant binds the tag pairs alone.
	r, err := quarry.New[relWidget](p, "widgets", quarry.Global(), quarry.ParserOptions(core.WithMaxCost(1000)))
	require.NoError(t, err)
	return r
}

func seedRelDB(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	widgets, tags := relWidgets(), relWidgetTags()
	b.create(t, db, widgets, tags)
	for _, s := range relSeeds() {
		// The Memory engine keys widgets by the resource's key, the id
		// alone, so it holds tenant A's "shared" only; tenant B's pair
		// still names it.
		if b.engine != Memory || s.tenant == "A" {
			b.insert(t, db, widgets, []any{s.tenant, s.id, s.status})
		}
		for _, tag := range s.tags {
			b.insert(t, db, tags, []any{s.tenant, s.id, tag})
		}
	}
}

func tenantA() *filter.PolicyConstraints {
	a := filter.BuildBaseConstraints("tenant_id", "A", "", false)
	return a
}

func runRelationAlgebra(t *testing.T, b sqlBackend) {
	t.Helper()
	provider, db := b.open(t)
	p := relParser(t, provider)
	seedRelDB(t, b, db)

	var lq *filter.ListQuery
	if b.engine != Memory {
		quarrytest.Checked(t, provider)
		var err error
		lq, err = p.ListQuery()
		require.NoError(t, err)
	}
	scope := quarry.Scope{Tenant: "A", Policy: tenantA()}
	// list lists tenant A's widgets doc admits, with their count and
	// facets: through the resource's lists on the Memory engine, through
	// the list query's statements on a SQL engine.
	list := func(t *testing.T, doc string, facets ...string) ([]string, int64, map[string]map[string]int64) {
		t.Helper()
		if b.engine == Memory {
			req, err := p.ParseListInput(quarry.ListInput{Filter: doc, PageSize: 50, IncludeTotal: filter.TotalExact, Facets: facets})
			require.NoError(t, err)
			page := listPage(t, p, req, scope)
			require.NotNil(t, page.PageInfo.TotalCount)
			itemIDs := quarrytest.ItemIDs(page.Items, func(w relWidget) string { return w.ID })
			counts := pageCounts(page.Facets)
			return itemIDs, *page.PageInfo.TotalCount, counts
		}
		res, err := lq.Build(
			filter.ListFilter(doc), filter.ListPolicy(tenantA()), filter.ListRelationScope(filter.RelationScope{Tenant: "A"}),
			filter.ListLimit(100), filter.ListWithTotal(filter.TotalExact), filter.ListFacets(facets...))
		require.NoError(t, err)
		got := dbtest.QueryRows[string](t, db, "SELECT widgets.id FROM widgets "+res.Fragment, res.Args...)
		var count int64
		require.NoError(t, db.QueryRowContext(t.Context(), res.CountSQL, res.CountArgs...).Scan(&count))
		var counts map[string]map[string]int64
		if res.Facets != nil {
			counts = bucketCounts(queryFacets(t, db, res.Facets.SQL, res.Facets.Args...))
		}
		return got, count, counts
	}
	for name, tc := range relCases() {
		t.Run(name, func(t *testing.T) {
			got, count, _ := list(t, tc.filter)
			slices.Sort(got)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, int64(len(tc.want)), count, "count")
		})
	}

	t.Run("missing tenant fails closed", func(t *testing.T) {
		if b.engine == Memory {
			req, err := p.ParseListInput(quarry.ListInput{Filter: `{"tags":"red"}`})
			require.NoError(t, err)
			_, err = p.List(t.Context(), req, quarry.Scope{Policy: tenantA()})
			require.ErrorIs(t, err, filter.ErrRelationTenantRequired)
			return
		}
		_, err := lq.Build(filter.ListFilter(`{"tags":"red"}`), filter.ListPolicy(tenantA()))
		require.Error(t, err)
	})

	t.Run("facets count owners once", func(t *testing.T) {
		// w1 matches through two junction rows; it must count once.
		_, _, got := list(t, `{"tags":{"$in":["red","blue"]}}`, "status", "tags")
		assert.Equal(t, map[string]int64{"active": 2, "inactive": 1}, got["status"])
		assert.Equal(t, map[string]int64{"red": 2, "blue": 2}, got["tags"], "relation facet stays tenant-scoped")
	})

	t.Run("includes stay tenant-scoped and capped per owner", func(t *testing.T) {
		field := p.FilterSchema().Fields["tags"]
		read := func(opts ...filter.IncludeQueryOption) map[string][]string {
			iDs := b.includeOf(t, db, field, []core.Key{{"w1"}, {"w2"}, {"shared"}}, append(opts, filter.WithIncludeRelationScope(filter.RelationScope{Tenant: "A"}))...).IDs
			return iDs
		}
		assert.Equal(t, map[string][]string{"w1": {"blue", "red"}, "w2": {"blue"}}, read(), "B's tag on 'shared' is not A's")
		assert.Equal(t, map[string][]string{"w1": {"blue"}, "w2": {"blue"}}, read(filter.WithMaxIncludePerRelation(1)))
	})
}

type crxBin struct {
	ID   int64  `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

// crxPairTag is a tag whose stock is a pair table compared by key: the
// relation tag names the target key's columns, and crxStockRef, the struct
// the field holds, types them.
type crxPairTag struct {
	ID    string        `json:"id"    db:"id"    quarry:"filter,sort"`
	Stock []crxStockRef `json:"stock" db:"-"     relation:"crx_stock_tags,tag_id,warehouse_id+sku" quarry:"filter,include,facet,patch" indexed:"true"`
}

type crxStockRef struct {
	WarehouseID int64  `db:"warehouse_id"`
	SKU         string `db:"sku"`
}

// crxGraph relates stock, keyed by (warehouse_id, sku), as the owner and as
// the target of a has-many, a belongs-to and a many-to-many each.
type crxGraph struct {
	bins  *quarry.Resource[crxBin]
	stock *quarry.Resource[quarrytest.CrStock]
	moves *quarry.Resource[quarrytest.CrMove]
	tags  *quarry.Resource[quarrytest.CrTag]
}

// crxResources binds the graph on p.
func crxResources(t *testing.T, p *quarry.Provider) crxGraph {
	t.Helper()
	bins := quarry.MustDefine[crxBin]("crx_bins")
	stock := quarry.MustDefine[quarrytest.CrStock]("crx_stock", quarry.PrimaryKey("warehouse_id", "sku"))
	moves := quarry.MustDefine[quarrytest.CrMove]("crx_moves")
	tags := quarry.MustDefine[quarrytest.CrTag]("crx_tags")
	key := []string{"warehouse_id", "sku"}
	all := []quarry.RelationOption{quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable()}
	orphans := slices.Concat(all, []quarry.RelationOption{quarry.OnDelete(quarry.Orphan)})
	writable := slices.Concat(all, []quarry.RelationOption{quarry.Writable()})
	model, err := quarry.NewModel(
		quarry.Related(bins, "stock", quarry.HasMany(stock, "warehouse_id", orphans...)),
		quarry.Related(stock, "bin", quarry.BelongsTo(bins, "warehouse_id", quarry.Expandable(), quarry.Unenforced())),
		quarry.Related(stock, "moves", quarry.HasMany(moves, key, orphans...)),
		quarry.Related(stock, "tags", quarry.ManyToMany(tags, quarry.Through("crx_stock_tags", key, "tag_id"), writable...)),
		quarry.Related(moves, "stock", quarry.BelongsTo(stock, key, quarry.Expandable(), quarry.Unenforced())),
		quarry.Related(tags, "stock", quarry.ManyToMany(stock, quarry.Through("crx_stock_tags", "tag_id", key), writable...)),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	g := crxGraph{
		bins:  quarry.Of(bound, bins),
		stock: quarry.Of(bound, stock),
		moves: quarry.Of(bound, moves),
		tags:  quarry.Of(bound, tags),
	}
	return g
}

// loadCrx loads the fixture into db: each key column alone ties across
// stock rows — warehouse 1 holds SKUs a and b, SKU a is in warehouses 1
// and 2 — so only the whole key relates a row. Move 13 names stock that
// does not exist.
func loadCrx(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	id := func(name string) sqlColumn {
		id := column[int64](name).required()
		return id
	}
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	b.load(t, db, sqlTable{name: "crx_bins", key: []string{"id"}, columns: []sqlColumn{id("id"), text("name")}},
		[][]any{{1, "north"}, {2, "south"}, {3, "empty"}})
	b.load(t, db, sqlTable{name: "crx_stock", key: []string{"warehouse_id", "sku"}, columns: []sqlColumn{id("warehouse_id"), text("sku"), text("name")}},
		[][]any{{1, "a", "bolt"}, {1, "b", "nut"}, {2, "a", "washer"}, {2, "b", "bolt"}})
	b.load(t, db, sqlTable{name: "crx_moves", key: []string{"id"}, columns: []sqlColumn{id("id"), id("warehouse_id"), text("sku"), text("code")}},
		[][]any{{10, 1, "a", "in"}, {11, 1, "a", "out"}, {12, 2, "b", "in"}, {13, 2, "c", "in"}})
	b.load(t, db, sqlTable{name: "crx_tags", key: []string{"id"}, columns: []sqlColumn{text("id"), text("label")}},
		[][]any{{"red", "Red"}, {"blue", "Blue"}, {"green", "Green"}})
	b.load(t, db, sqlTable{name: "crx_stock_tags", key: []string{"warehouse_id", "sku", "tag_id"}, columns: []sqlColumn{id("warehouse_id"), text("sku"), text("tag_id")}},
		[][]any{{1, "a", "red"}, {1, "a", "blue"}, {2, "a", "red"}, {2, "b", "blue"}})
}

func compositeKeyRelations(t *testing.T, engine Engine) {
	runOn(t, engine, runCompositeKeyRelations)
}

func runCompositeKeyRelations(t *testing.T, b sqlBackend) {
	// setup opens a fresh database holding the fixture, with its provider.
	setup := func(t *testing.T) (*quarry.Provider, *sql.DB) {
		t.Helper()
		p, db := b.open(t)
		loadCrx(t, b, db)
		return p, db
	}
	p, db := setup(t)
	g := crxResources(t, p)

	t.Run("filters", func(t *testing.T) {
		for _, tt := range []struct {
			name, filter string
			list         func(t *testing.T, doc string) []string
			want         []string
		}{
			{name: "has-many owner $some", filter: `{"moves":{"$some":{"code":"in"}}}`, list: crxList(g.stock, crxStockKey), want: []string{"1/a", "2/b"}},
			{name: "has-many owner $none", filter: `{"moves":{"$none":{}}}`, list: crxList(g.stock, crxStockKey), want: []string{"1/b", "2/a"}},
			{name: "many-to-many owner $some", filter: `{"tags":{"$some":{"label":"Blue"}}}`, list: crxList(g.stock, crxStockKey), want: []string{"1/a", "2/b"}},
			{name: "many-to-many owner $none", filter: `{"tags":{"$none":{"id":"red"}}}`, list: crxList(g.stock, crxStockKey), want: []string{"1/b", "2/b"}},
			{name: "many-to-many owner by key", filter: `{"tags":"red"}`, list: crxList(g.stock, crxStockKey), want: []string{"1/a", "2/a"}},
			{name: "belongs-to owner $is", filter: `{"bin":{"$is":{"name":"north"}}}`, list: crxList(g.stock, crxStockKey), want: []string{"1/a", "1/b"}},
			{name: "belongs-to target $is", filter: `{"stock":{"$is":{"name":"bolt"}}}`, list: crxList(g.moves, crxMoveKey), want: []string{"10", "11", "12"}},
			{name: "belongs-to target $is_not", filter: `{"stock":{"$is_not":{"name":"bolt"}}}`, list: crxList(g.moves, crxMoveKey), want: []string{"13"}},
			{name: "belongs-to target $null", filter: `{"stock":{"$null":true}}`, list: crxList(g.moves, crxMoveKey), want: []string{"13"}},
			{name: "has-many target $some", filter: `{"stock":{"$some":{"name":"nut"}}}`, list: crxList(g.bins, crxBinKey), want: []string{"1"}},
			{name: "has-many target $none", filter: `{"stock":{"$none":{}}}`, list: crxList(g.bins, crxBinKey), want: []string{"3"}},
			{name: "many-to-many target $some", filter: `{"stock":{"$some":{"warehouse_id":2}}}`, list: crxList(g.tags, crxTagKey), want: []string{"blue", "red"}},
			{name: "many-to-many target $some, none match", filter: `{"stock":{"$some":{"name":"nut"}}}`, list: crxList(g.tags, crxTagKey), want: nil},
			{name: "many-to-many target $none", filter: `{"stock":{"$none":{"sku":"a"}}}`, list: crxList(g.tags, crxTagKey), want: []string{"green"}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, tt.list(t, tt.filter))
			})
		}
	})

	t.Run("resolved outside SQL", func(t *testing.T) {
		b.sqlOnly(t, "holds lookups answered in memory to the SQL each lookup renders (sqlMembershipLookup)")
		store, lookups := resolvedStores(t, db, b, "crx_bins", "crx_stock", "crx_moves", "crx_tags", "crx_stock_tags")
		assertResolvedFilters(t, store, lookups, g.stock,
			`{"moves":{"$some":{"code":"in"}}}`, `{"moves":{"$none":{}}}`, `{"tags":{"$some":{"label":"Blue"}}}`,
			`{"tags":{"$none":{"id":"red"}}}`, `{"tags":"red"}`, `{"tags":{"$nin":["red"]}}`, `{"tags":{"$null":true}}`,
			`{"bin":{"$is":{"name":"north"}}}`)
		assertResolvedFilters(t, store, lookups, g.moves,
			`{"stock":{"$is":{"name":"bolt"}}}`, `{"stock":{"$is_not":{"name":"bolt"}}}`, `{"stock":{"$null":true}}`, `{"stock":{"$null":false}}`)
		assertResolvedFilters(t, store, lookups, g.bins, `{"stock":{"$some":{"name":"nut"}}}`, `{"stock":{"$none":{}}}`, `{"stock":{"$some":{"moves":{"$none":{}}}}}`)
		assertResolvedFilters(t, store, lookups, g.tags,
			`{"stock":{"$some":{"warehouse_id":2}}}`, `{"stock":{"$some":{"name":"nut"}}}`, `{"stock":{"$none":{"sku":"a"}}}`)
		assertResolvedIncludes(t, lookups, g.stock, "moves", "tags")
		assertResolvedIncludes(t, lookups, g.bins, "stock")
		assertResolvedIncludes(t, lookups, g.tags, "stock")
	})

	t.Run("includes and facets", func(t *testing.T) {
		stock := crxPage(t, g.stock, url.Values{filter.ParamInclude: {"moves,tags"}, filter.ParamFacets: {"tags,moves"}})
		assert.Equal(t, map[string][]string{`["1","a"]`: {"10", "11"}, `["2","b"]`: {"12"}}, stock.Relations["moves"])
		assert.Equal(t, map[string][]string{`["1","a"]`: {"blue", "red"}, `["2","a"]`: {"red"}, `["2","b"]`: {"blue"}}, stock.Relations["tags"])
		assert.ElementsMatch(t, []filter.FacetBucket{{Key: "blue", Count: 2}, {Key: "red", Count: 2}}, stock.Facets["tags"])
		assert.ElementsMatch(t, []filter.FacetBucket{{Key: "10", Count: 1}, {Key: "11", Count: 1}, {Key: "12", Count: 1}}, stock.Facets["moves"])

		bins := crxPage(t, g.bins, url.Values{filter.ParamInclude: {"stock"}, filter.ParamFacets: {"stock"}})
		assert.Equal(t, map[string][]string{"1": {`["1","a"]`, `["1","b"]`}, "2": {`["2","a"]`, `["2","b"]`}}, bins.Relations["stock"])
		assert.ElementsMatch(t, []filter.FacetBucket{
			{Key: `["1","a"]`, Count: 1}, {Key: `["1","b"]`, Count: 1}, {Key: `["2","a"]`, Count: 1}, {Key: `["2","b"]`, Count: 1},
		}, bins.Facets["stock"])

		tags := crxPage(t, g.tags, url.Values{filter.ParamInclude: {"stock"}, filter.ParamFacets: {"stock"}})
		assert.Equal(t, map[string][]string{"blue": {`["1","a"]`, `["2","b"]`}, "red": {`["1","a"]`, `["2","a"]`}}, tags.Relations["stock"])
		assert.ElementsMatch(t, []filter.FacetBucket{{Key: `["1","a"]`, Count: 2}, {Key: `["2","a"]`, Count: 1}, {Key: `["2","b"]`, Count: 1}}, tags.Facets["stock"])

		// The include names each owner as core.KeyText names its key.
		for _, item := range stock.Items {
			key, err := g.stock.Key(&item)
			require.NoError(t, err)
			ids, ok := stock.Relations["tags"][core.KeyText(key)]
			if ok {
				assert.NotEmpty(t, ids)
			}
		}
	})

	// Each relation's rows are named as its keys are, a key of several
	// columns by its text, whichever side of the relation holds it.
	t.Run("expansions", func(t *testing.T) {
		expanded := func(t *testing.T, page any) map[string]json.RawMessage {
			t.Helper()
			data, err := json.Marshal(page)
			require.NoError(t, err)
			var wire struct {
				Expanded map[string]json.RawMessage `json:"_expanded"`
			}
			require.NoError(t, json.Unmarshal(data, &wire))
			return wire.Expanded
		}
		stock := crxPage(t, g.stock, url.Values{filter.ParamExpand: {"moves,tags,bin"}})
		assert.Equal(t, map[string][]string{`["1","a"]`: {"10", "11"}, `["2","b"]`: {"12"}}, stock.Relations["moves"])
		assert.Equal(t, map[string][]string{`["1","a"]`: {"1"}, `["1","b"]`: {"1"}, `["2","a"]`: {"2"}, `["2","b"]`: {"2"}}, stock.Relations["bin"])
		rows := expanded(t, stock)
		assert.JSONEq(t, `{"10":{"id":10,"warehouse_id":1,"sku":"a","code":"in"},"11":{"id":11,"warehouse_id":1,"sku":"a","code":"out"},"12":{"id":12,"warehouse_id":2,"sku":"b","code":"in"}}`, string(rows["moves"]))
		assert.JSONEq(t, `{"blue":{"id":"blue","label":"Blue"},"red":{"id":"red","label":"Red"}}`, string(rows["tags"]))
		assert.JSONEq(t, `{"1":{"id":1,"name":"north"},"2":{"id":2,"name":"south"}}`, string(rows["bin"]))

		// Move 13's stock does not exist, so it names none.
		moves := crxPage(t, g.moves, url.Values{filter.ParamExpand: {"stock"}, filter.ExpandFieldsParam("stock"): {"name"}})
		assert.Equal(t, map[string][]string{"10": {`["1","a"]`}, "11": {`["1","a"]`}, "12": {`["2","b"]`}}, moves.Relations["stock"])
		assert.JSONEq(t, `{"[\"1\",\"a\"]":{"name":"bolt"},"[\"2\",\"b\"]":{"name":"bolt"}}`, string(expanded(t, moves)["stock"]))
		typed, err := quarry.ExpandedRows[quarrytest.CrStock](moves, "stock")
		require.NoError(t, err)
		assert.Equal(t, quarrytest.CrStock{WarehouseID: 1, SKU: "a", Name: "bolt"}, typed[`["1","a"]`].Item, "the row holds its key whatever its mask")

		bins := crxPage(t, g.bins, url.Values{filter.ParamExpand: {"stock"}, filter.ExpandFieldsParam("stock"): {"sku"}})
		assert.Equal(t, map[string][]string{"1": {`["1","a"]`, `["1","b"]`}, "2": {`["2","a"]`, `["2","b"]`}}, bins.Relations["stock"])
		assert.JSONEq(t, `{"[\"1\",\"a\"]":{"sku":"a"},"[\"1\",\"b\"]":{"sku":"b"},"[\"2\",\"a\"]":{"sku":"a"},"[\"2\",\"b\"]":{"sku":"b"}}`, string(expanded(t, bins)["stock"]))

		tags := crxPage(t, g.tags, url.Values{filter.ParamExpand: {"stock"}})
		assert.Equal(t, map[string][]string{"blue": {`["1","a"]`, `["2","b"]`}, "red": {`["1","a"]`, `["2","a"]`}}, tags.Relations["stock"])
		assert.JSONEq(t, `{"[\"1\",\"a\"]":{"warehouse_id":1,"sku":"a","name":"bolt"},"[\"2\",\"a\"]":{"warehouse_id":2,"sku":"a","name":"washer"},"[\"2\",\"b\"]":{"warehouse_id":2,"sku":"b","name":"bolt"}}`, string(expanded(t, tags)["stock"]))
	})

	// The pair rows are the relation: a pair whose target key names no
	// stock row still pairs, as no target table is read.
	t.Run("pair table tagged by key", func(t *testing.T) {
		pairTags := func(p *quarry.Provider) *quarry.Resource[crxPairTag] {
			pairTags := quarry.MustNew[crxPairTag](p, "crx_tags")
			return pairTags
		}
		tags := pairTags(p)
		pairTagKey := func(p crxPairTag) string { return p.ID }
		list := crxList(tags, pairTagKey)
		assert.Equal(t, []string{"blue", "red"}, list(t, `{"stock":{"$null":false}}`))
		assert.Equal(t, []string{"green"}, list(t, `{"stock":{"$null":true}}`))
		for _, doc := range []string{`{"stock":"x"}`, `{"stock":{"$in":[[1,"a"]]}}`, `{"stock":{"$some":{}}}`} {
			_, err := tags.ParseList(url.Values{filter.ParamFilter: {doc}})
			require.Error(t, err, doc)
		}

		page := crxPage(t, tags, url.Values{filter.ParamInclude: {"stock"}, filter.ParamFacets: {"stock"}})
		assert.Equal(t, map[string][]string{"blue": {`["1","a"]`, `["2","b"]`}, "red": {`["1","a"]`, `["2","a"]`}}, page.Relations["stock"])
		assert.ElementsMatch(t, []filter.FacetBucket{{Key: `["1","a"]`, Count: 2}, {Key: `["2","a"]`, Count: 1}, {Key: `["2","b"]`, Count: 1}}, page.Facets["stock"])

		t.Run("resolved outside SQL", func(t *testing.T) {
			b.sqlOnly(t, "holds lookups answered in memory to the SQL each lookup renders (sqlMembershipLookup)")
			store, lookups := resolvedStores(t, db, b, "crx_tags", "crx_stock_tags")
			assertResolvedFilters(t, store, lookups, tags, `{"stock":{"$null":false}}`, `{"stock":{"$null":true}}`)
			assertResolvedIncludes(t, lookups, tags, "stock")
		})

		for _, tt := range []struct {
			name   string
			update func(t *testing.T, tags *quarry.Resource[crxPairTag])
			want   []string
		}{
			{
				name: "replace",
				update: func(t *testing.T, tags *quarry.Resource[crxPairTag]) {
					crxUpdate(t, tags, `{"stock":[[1,"b"],[9,"z"],[1,"b"]]}`, quarry.ByID("red"))
				},
				want: []string{"1/a/blue", "1/b/red", "2/b/blue", "9/z/red"},
			},
			{
				name: "add and remove",
				update: func(t *testing.T, tags *quarry.Resource[crxPairTag]) {
					crxUpdatePatch(t, tags, `[{"op":"add","path":"/stock","value":[[1,"b"],[2,"a"]]}]`, quarry.ByID("green"))
					crxUpdatePatch(t, tags, `[{"op":"remove","path":"/stock","value":[[1,"a"],[2,"b"]]}]`, quarry.ByID("blue"))
				},
				want: []string{"1/a/red", "1/b/green", "2/a/green", "2/a/red"},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p, db := setup(t)
				tt.update(t, pairTags(p))
				assert.Equal(t, tt.want, crxPairs(t, b, db))
			})
		}
		_, err := tags.ParseMergePatch([]byte(`{"stock":["1/a"]}`))
		assert.Error(t, err, "a key of several columns is an array of a value per column")
	})

	t.Run("writes", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			update func(t *testing.T, g crxGraph)
			want   []string
		}{
			{
				name: "owner key replaces its targets",
				update: func(t *testing.T, g crxGraph) {
					crxUpdate(t, g.stock, `{"tags":["green","red"]}`, quarry.ByKey(quarry.Key{int64(1), "b"}))
				},
				want: []string{"1/a/blue", "1/a/red", "1/b/green", "1/b/red", "2/a/red", "2/b/blue"},
			},
			{
				name: "owner keys add a target",
				update: func(t *testing.T, g crxGraph) {
					crxUpdatePatch(t, g.stock, `[{"op":"add","path":"/tags","value":["green"]}]`, quarry.ByKeys(quarry.Key{int64(1), "a"}, quarry.Key{int64(2), "a"}))
				},
				want: []string{"1/a/blue", "1/a/green", "1/a/red", "2/a/green", "2/a/red", "2/b/blue"},
			},
			{
				name: "target keys replace",
				update: func(t *testing.T, g crxGraph) {
					crxUpdate(t, g.tags, `{"stock":[[1,"b"],[2,"b"],[2,"b"]]}`, quarry.ByID("red"))
				},
				want: []string{"1/a/blue", "1/b/red", "2/b/blue", "2/b/red"},
			},
			{
				name: "target keys add and remove",
				update: func(t *testing.T, g crxGraph) {
					crxUpdatePatch(t, g.tags, `[{"op":"add","path":"/stock","value":[[1,"b"],[2,"a"]]}]`, quarry.ByID("blue"))
					crxUpdatePatch(t, g.tags, `[{"op":"remove","path":"/stock","value":[[1,"a"],[2,"a"]]}]`, quarry.ByID("red"))
				},
				want: []string{"1/a/blue", "1/b/blue", "2/a/blue", "2/b/blue"},
			},
			{
				name: "a target key that names no row pairs nothing",
				update: func(t *testing.T, g crxGraph) {
					crxUpdatePatch(t, g.tags, `[{"op":"add","path":"/stock","value":[[1,"c"],[3,"a"]]}]`, quarry.ByID("green"))
				},
				want: []string{"1/a/blue", "1/a/red", "2/a/red", "2/b/blue"},
			},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p, db := setup(t)
				tt.update(t, crxResources(t, p))
				assert.Equal(t, tt.want, crxPairs(t, b, db))
			})
		}
	})
}

// crxPairs are the stock-tag pairs, each warehouse/sku/tag, in that order:
// every warehouse id is one digit, so text order is the key's.
func crxPairs(t *testing.T, b sqlBackend, db *sql.DB) []string {
	t.Helper()
	var pairs []string
	for _, row := range b.tableRows(t, db, "crx_stock_tags", "warehouse_id", "sku", "tag_id") {
		pairs = append(pairs, fmt.Sprintf("%v/%v/%v", row[0], row[1], row[2]))
	}
	slices.Sort(pairs)
	return pairs
}

func crxStockKey(s quarrytest.CrStock) string {
	stockKey := fmt.Sprintf("%d/%s", s.WarehouseID, s.SKU)
	return stockKey
}

func crxMoveKey(m quarrytest.CrMove) string {
	moveKey := fmt.Sprint(m.ID)
	return moveKey
}

func crxBinKey(b crxBin) string {
	binKey := fmt.Sprint(b.ID)
	return binKey
}

func crxTagKey(t quarrytest.CrTag) string { return t.ID }

// crxList lists r's rows a filter document admits, each as key names it,
// in key order.
func crxList[T any](r *quarry.Resource[T], key func(T) string) func(t *testing.T, doc string) []string {
	fn := func(t *testing.T, doc string) []string {
		t.Helper()
		var out []string
		for _, item := range crxPage(t, r, url.Values{filter.ParamFilter: {doc}}).Items {
			out = append(out, key(item))
		}
		return out
	}
	return fn
}

func crxPage[T any](t *testing.T, r *quarry.Resource[T], q url.Values) *filter.Page[T] {
	t.Helper()
	req, err := r.ParseList(q)
	require.NoError(t, err)
	page := listPage(t, r, req, quarry.Scope{})
	return page
}

// crxUpdate applies a merge patch to the target's rows.
func crxUpdate[T any](t *testing.T, r *quarry.Resource[T], body string, target quarry.Target) {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(body))
	require.NoError(t, err)
	crxApply(t, r, p, target)
}

// crxUpdatePatch applies a JSON Patch to the target's rows.
func crxUpdatePatch[T any](t *testing.T, r *quarry.Resource[T], body string, target quarry.Target) {
	t.Helper()
	p, err := r.ParsePatch([]byte(body))
	require.NoError(t, err)
	crxApply(t, r, p, target)
}

func crxApply[T any](t *testing.T, r *quarry.Resource[T], p *patch.ParsedPatch, target quarry.Target) {
	t.Helper()
	_, err := r.Update(t.Context(), p, target, quarry.Scope{})
	require.NoError(t, err)
}

// Declared relations over one fixture on each backend.
func declaredRelations(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		runRelationCases(t, b, quarrytest.RelationResources(t, p), db)
	})
}

func declaredRelationsMemberships(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		typed := b.typed(t, db)
		runRelationMemberships(t, quarrytest.RelationResources(t, p), typed.dialect, db)
	})
}

func declaredRelationsIncludes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		runRelationIncludes(t, b, quarrytest.RelationResources(t, p), db)
	})
}

func declaredRelationsFacets(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		runRelationFacets(t, b, quarrytest.RelationResources(t, p), db)
	})
}

func declaredRelationsUnknownPolicy(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		runRelationUnknownPolicy(t, b, quarrytest.RelationResources(t, p), db)
	})
}

func declaredRelationsWrites(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := loadRelations(t, b)
		runRelationWrites(t, b, quarrytest.RelationResources(t, p), db)
	})
}

// loadRelations seeds a fresh database of b with the fixture, and returns
// its provider and the database.
func loadRelations(t *testing.T, b sqlBackend) (*quarry.Provider, *sql.DB) {
	t.Helper()
	p, db := b.open(t)
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	nullable := column[string]
	deletedAt := column[time.Time]("deleted_at")
	deleted := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.load(t, db, sqlTable{name: "device_shared_types", key: []string{"device_id", "type_id"}, columns: []sqlColumn{text("device_id"), text("type_id")}},
		[][]any{{"d1", "pt"}, {"d1", "t2x"}, {"d2", "t1x"}})
	b.load(t, db, sqlTable{name: "device_zones", columns: []sqlColumn{text("device_id"), text("zone_id"), text("tenant_id")}},
		[][]any{{"d1", "z1", "t1"}, {"d2", "z2", "t1"}, {"d3", "z1", "t2"}})
	b.load(t, db, sqlTable{name: "devices", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("name"), nullable("type_id"), deletedAt}},
		[][]any{{"d1", "t1", "pump", "pt", nil}, {"d2", "t1", "fan", "t1x", nil}, {"d3", "t1", "valve", "t2x", nil}, {"d4", "t1", "spare", nil, nil}, {"e1", "t2", "other", "pt", nil}})
	// t1: d1 pending/1 exiting 0 + failed/5 without an exit code; d2
	// pending/3 exiting 0; d3 only a deleted pending/9 exiting 9; d4
	// nothing. t2's c9 names t1's d4.
	b.load(t, db, sqlTable{name: "commands", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), nullable("device_id"), text("status"), column[int64]("attempts").required(), column[int64]("exit_code"), deletedAt}},
		[][]any{{"c1", "t1", "d1", "pending", 1, 0, nil}, {"c2", "t1", "d1", "failed", 5, nil, nil}, {"c3", "t1", "d2", "pending", 3, 0, nil}, {"c4", "t1", "d3", "pending", 9, 9, deleted}, {"c9", "t2", "d4", "pending", 7, 7, nil}})
	b.load(t, db, sqlTable{name: "receipts", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("command_id"), column[bool]("ok").required()}},
		[][]any{{"r1", "t1", "c1", true}, {"r2", "t1", "c3", false}})
	// pt is a platform type, t1x t1's own, t2x t2's.
	b.load(t, db, sqlTable{name: "device_types", key: []string{"id"}, columns: []sqlColumn{text("id"), nullable("tenant_id"), text("name")}},
		[][]any{{"pt", nil, "pump-type"}, {"t1x", "t1", "fan-type"}, {"t2x", "t2", "valve-type"}})
	b.load(t, db, sqlTable{name: "tags", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("label"), deletedAt}},
		[][]any{{"red", "t1", "red", nil}, {"old", "t1", "old", deleted}, {"t2red", "t2", "red", nil}})
	b.load(t, db, sqlTable{name: "device_tags", key: []string{"device_id", "tag_id", "tenant_id"}, columns: []sqlColumn{text("device_id"), text("tag_id"), text("tenant_id")}},
		[][]any{{"d1", "red", "t1"}, {"d2", "old", "t1"}, {"d3", "t2red", "t1"}, {"d4", "red", "t2"}})
	b.load(t, db, sqlTable{name: "assets", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("name"), nullable("parent_id")}},
		[][]any{{"a1", "t1", "root", nil}, {"a2", "t1", "leaf", "a1"}, {"a3", "t1", "orphan", nil}})
	return p, db
}

type relationCase struct {
	name   string
	assets bool // the query is the assets resource's
	filter string
	want   []string
}

func relationCases() []relationCase {
	cases := []relationCase{
		{name: "some: every predicate on one command", filter: `{"commands":{"$some":{"status":"pending","attempts":{"$gt":2}}}}`, want: []string{"d2"}},
		{name: "some: any visible command", filter: `{"commands":{"$some":{}}}`, want: []string{"d1", "d2"}},
		{name: "none: no failed command, devices without commands included", filter: `{"commands":{"$none":{"status":"failed"}}}`, want: []string{"d2", "d3", "d4"}},
		{name: "a deleted command is not related", filter: `{"commands":{"$some":{"attempts":{"$gte":9}}}}`, want: nil},
		{name: "null: no visible command", filter: `{"commands":{"$null":true}}`, want: []string{"d3", "d4"}},
		{name: "another tenant's command is not related", filter: `{"commands":"c9"}`, want: nil},
		{name: "id shorthand", filter: `{"commands":"c1"}`, want: []string{"d1"}},
		{name: "id list shorthand", filter: `{"commands":{"$in":["c1","c3"]}}`, want: []string{"d1", "d2"}},
		{name: "ne shorthand is none", filter: `{"commands":{"$ne":"c1"}}`, want: []string{"d2", "d3", "d4"}},
		{name: "depth two", filter: `{"commands":{"$some":{"receipts":{"$some":{"ok":false}}}}}`, want: []string{"d2"}},
		// d1's c2 has no exit code, so its filter is unknown there: a
		// counterexample to $every, and no row $none counts.
		{name: "every: a command the filter is unknown on fails it", filter: `{"commands":{"$every":{"exit_code":0}}}`, want: []string{"d2", "d3", "d4"}},
		{name: "none of a negation does not count a command it is unknown on", filter: `{"commands":{"$none":{"$not":{"exit_code":0}}}}`, want: []string{"d1", "d2", "d3", "d4"}},
		// d3's deleted c4 and t2's c9 for d4 would fail it.
		{name: "every: deleted and other tenants' commands are no counterexample", filter: `{"commands":{"$every":{"attempts":{"$lt":5}}}}`, want: []string{"d2", "d3", "d4"}},
		{name: "every and a visible command", filter: `{"$and":[{"commands":{"$null":false}},{"commands":{"$every":{"exit_code":0}}}]}`, want: []string{"d2"}},
		{name: "every inside some: c2 has no receipt to fail it", filter: `{"commands":{"$some":{"receipts":{"$every":{"ok":true}}}}}`, want: []string{"d1"}},
		{name: "some inside every: c2 has no receipt to satisfy it", filter: `{"commands":{"$every":{"receipts":{"$some":{"ok":true}}}}}`, want: []string{"d3", "d4"}},
		{name: "many-to-many every: deleted and other tenants' tags are no counterexample", filter: `{"tags":{"$every":{"label":"blue"}}}`, want: []string{"d2", "d3", "d4"}},
		// t2x, a type t1's policy hides, would fail it on d1.
		{name: "every through the target's policy", filter: `{"shared_types":{"$every":{"name":"pump-type"}}}`, want: []string{"d1", "d3", "d4"}},
		{name: "belongs-to is, through the target's policy", filter: `{"type":{"$is":{"name":{"$like":"%-type"}}}}`, want: []string{"d1", "d2"}},
		{name: "belongs-to is_not includes devices without a visible type", filter: `{"type":{"$is_not":{"name":"pump-type"}}}`, want: []string{"d2", "d3", "d4"}},
		{name: "belongs-to null: no visible type", filter: `{"type":{"$null":true}}`, want: []string{"d3", "d4"}},
		{name: "many-to-many through the pair table, target scoped", filter: `{"tags":{"$some":{"label":"red"}}}`, want: []string{"d1"}},
		{name: "many-to-many id shorthand skips deleted targets", filter: `{"tags":"old"}`, want: nil},
		{name: "combined with column filters", filter: `{"$or":[{"name":"spare"},{"commands":{"$some":{"status":"failed"}}}]}`, want: []string{"d1", "d4"}},
		{name: "pair table by key", filter: `{"zones":"z1"}`, want: []string{"d1"}},
		{name: "pair table by key, negated", filter: `{"zones":{"$nin":["z1"]}}`, want: []string{"d2", "d3", "d4"}},
		{name: "pair table without pairs", filter: `{"zones":{"$null":true}}`, want: []string{"d3", "d4"}},
		{name: "relation back to its own table", assets: true, filter: `{"parent":{"$is":{"name":"root"}}}`, want: []string{"a2"}},
		{name: "children of its own table", assets: true, filter: `{"children":{"$some":{"name":"leaf"}}}`, want: []string{"a1"}},
	}
	return cases
}

// runRelationCases lists each case: through the resource's lists on the
// Memory engine, through BuildList's statement on a SQL engine.
func runRelationCases(t *testing.T, b sqlBackend, r quarrytest.RelResources, db *sql.DB) {
	t.Helper()
	for _, tc := range relationCases() {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{filter.ParamFilter: {tc.filter}, filter.ParamPageSize: {"50"}}
			var got []string
			if tc.assets {
				got = relationList(t, b, r.Assets, db, q, quarry.Scope{Tenant: "t1"}, func(a quarrytest.RelAsset) string { return a.ID })
			} else {
				got = relationList(t, b, r.Devices, db, q, quarrytest.RelationScopeT1(), func(d quarrytest.RelDevice) string { return d.ID })
			}
			slices.Sort(got)
			assert.Equal(t, tc.want, got)
		})
	}
}

// relationList is the ids of the rows r lists for q under s: on the Memory
// engine, its page's items; on a SQL engine, the rows of BuildList's page
// statement.
func relationList[T any](t *testing.T, b sqlBackend, r *quarry.Resource[T], db *sql.DB, q url.Values, s quarry.Scope, id func(T) string) []string {
	t.Helper()
	req, err := r.ParseList(q)
	require.NoError(t, err)
	if b.engine == Memory {
		itemIDs := quarrytest.ItemIDs(listPage(t, r, req, s).Items, id)
		return itemIDs
	}
	quarrytest.Checked(t, r.Provider())
	plan, err := r.BuildList(req, s)
	require.NoError(t, err)
	iDs := rowIDs(t, dbtest.QueryRows[[]any](t, db, plan.Page.SQL, plan.Page.Args...))
	return iDs
}

// runRelationMemberships answers each case the way a memory backend does:
// filter.ResolveMemberships turns its relation predicates into memberships of
// the owner's correlation field, here answered by the database itself, and
// the resolved filter — comparisons on the owner's columns only — must select
// the rows the EXISTS predicates select.
func runRelationMemberships(t *testing.T, r quarrytest.RelResources, d filter.Dialect, db *sql.DB) {
	t.Helper()
	lookup := sqlMembershipLookup{t: t, d: d, db: db}
	for _, tc := range relationCases() {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{filter.ParamFilter: {tc.filter}, filter.ParamPageSize: {"50"}}
			scope := quarrytest.RelationScopeT1()
			quarrytest.Checked(t, r.Devices.Provider())
			var plan *quarry.ListPlan
			if tc.assets {
				scope = quarry.Scope{Tenant: "t1"}
				req, err := r.Assets.ParseList(q)
				require.NoError(t, err)
				resolved, err := filter.ResolveMemberships(t.Context(), req.Filter(), lookup,
					filter.ResolveRelationScope(filter.RelationScope{Tenant: scope.Tenant, Related: scope.Related}))
				require.NoError(t, err)
				req, err = req.WithFilter(resolved)
				require.NoError(t, err)
				plan, err = r.Assets.BuildList(req, scope)
				require.NoError(t, err)
			} else {
				req, err := r.Devices.ParseList(q)
				require.NoError(t, err)
				resolved, err := filter.ResolveMemberships(t.Context(), req.Filter(), lookup,
					filter.ResolveRelationScope(filter.RelationScope{Tenant: scope.Tenant, Related: scope.Related}))
				require.NoError(t, err)
				req, err = req.WithFilter(resolved)
				require.NoError(t, err)
				plan, err = r.Devices.BuildList(req, scope)
				require.NoError(t, err)
			}
			assert.NotContains(t, plan.Page.SQL, "EXISTS", "every relation predicate is resolved")
			got := rowIDs(t, dbtest.QueryRows[[]any](t, db, plan.Page.SQL, plan.Page.Args...))
			slices.Sort(got)
			assert.Equal(t, tc.want, got, plan.Page.SQL)
		})
	}

	_, err := filter.ResolveMemberships(t.Context(), relationFilter(t, r, `{"commands":"c1"}`), keysOnlyLookup{lookup}, filter.ResolveRelationScope(filter.RelationScope{Tenant: "t1"}))
	require.ErrorIs(t, err, filter.ErrRelationUnresolvable, "a store without filter evaluation refuses rather than over-matches")
	_, err = filter.ResolveMemberships(t.Context(), relationFilter(t, r, `{"commands":"c1"}`), nil)
	require.ErrorIs(t, err, filter.ErrRelationUnresolvable, "a backend without a lookup refuses a relation predicate as its own fault")
	_, err = filter.ResolveMemberships(t.Context(), relationFilter(t, r, `{"commands":"c1"}`), lookup)
	require.ErrorIs(t, err, filter.ErrRelationTenantRequired, "a tenant-scoped relation needs the tenant")
	_, err = filter.ResolveMemberships(t.Context(), relationFilter(t, r, `{"type":{"$is":{}}}`), lookup, filter.ResolveRelationScope(filter.RelationScope{Tenant: "t1"}))
	assert.ErrorIs(t, err, filter.ErrRelatedPolicyRequired)
}

func relationFilter(t *testing.T, r quarrytest.RelResources, f string) *filter.ParsedFilter {
	t.Helper()
	req, err := r.Devices.ParseList(url.Values{filter.ParamFilter: {f}})
	require.NoError(t, err)
	parsedFilter := req.Filter()
	return parsedFilter
}

// sqlMembershipLookup answers a lookup with the subquery SQL renders for
// it, run on db.
type sqlMembershipLookup struct {
	t  *testing.T
	d  filter.Dialect
	db dbtest.Queryer
}

func (l sqlMembershipLookup) LookupFilteredValues(ctx context.Context, lk *filter.Lookup) ([]any, error) {
	filteredValues, err := l.LookupValues(ctx, lk)
	return filteredValues, err
}

// LookupValues runs the subquery a membership renders for lk; a lookup
// projecting a key renders as the inner lookup of a probe's WhereKeyMember,
// and answers a core.Key per row.
func (l sqlMembershipLookup) LookupValues(ctx context.Context, lk *filter.Lookup) ([]any, error) {
	probe := &filter.FieldSchema{ExternalName: "probe", Column: "probe", DataType: core.FieldTypeString}
	member, prefix, suffix := lk, `"probe" IN (`, ")"
	if lk.ProjectKey != nil {
		// The wrapper is stripped before execution, but its columns still
		// need their real catalog types while compiling the comparison.
		member = &filter.Lookup{Table: lk.Table, Project: lk.ProjectKey[0], Where: filter.WhereKeyMember(lk.ProjectKey, lk)}
		parts := strings.Split(lk.Table, ".")
		for i, part := range parts {
			parts[i] = l.d.QuoteIdent(part)
		}
		table := strings.Join(parts, ".")
		columns := make([]string, len(lk.ProjectKey))
		for i, c := range lk.ProjectKey {
			columns[i] = table + "." + l.d.QuoteIdent(c)
		}
		operand := columns[0]
		if len(columns) > 1 {
			operand = "(" + strings.Join(columns, ", ") + ")"
		}
		prefix = `"probe" IN (SELECT ` + columns[0] + " FROM " + table + " WHERE " + operand + ` IN (`
		suffix = "))"
	}
	res, err := filter.NewSQLBuilder(&filter.ResourceSchema{Name: "probe"}, l.d).
		Build(&filter.FilterAST{Root: &filter.FilterNode{Field: probe, Op: filter.OpMember, Member: member}})
	if err != nil {
		return nil, err
	}
	sub, ok := strings.CutPrefix(res.Where, prefix)
	require.True(l.t, ok, res.Where)
	sub, ok = strings.CutSuffix(sub, suffix)
	require.True(l.t, ok, res.Where)
	var out []any
	for _, row := range dbtest.QueryRowsContext[[]any](ctx, l.t, l.db, sub, res.Args...) {
		if lk.ProjectKey == nil {
			out = append(out, row[0])
		} else {
			out = append(out, core.Key(row))
		}
	}
	return out, nil
}

// LookupPairs runs lk projecting the owner's columns and lk's own as one
// key, and splits each row into its pair.
func (l sqlMembershipLookup) LookupPairs(ctx context.Context, lk *filter.Lookup, owner []string) (iter.Seq2[filter.IncludePair, error], error) {
	// Owner and target may share columns (a has-many whose foreign key is
	// part of the target's key), so the lookup projects each column once.
	var columns []string
	for _, c := range slices.Concat(owner, lookupColumns(lk)) {
		if !slices.Contains(columns, c) {
			columns = append(columns, c)
		}
	}
	pairs := *lk
	pairs.Project, pairs.ProjectKey = "", columns
	if len(columns) == 1 {
		pairs.Project, pairs.ProjectKey = columns[0], nil
	}
	rows, err := l.LookupValues(ctx, &pairs)
	if err != nil {
		return nil, err
	}
	part := func(row core.Key, names []string) any {
		if len(names) == 1 {
			part := row[slices.Index(columns, names[0])]
			return part
		}
		k := make(core.Key, len(names))
		for i, c := range names {
			k[i] = row[slices.Index(columns, c)]
		}
		return k
	}
	seq := func(yield func(filter.IncludePair, error) bool) {
		for _, v := range rows {
			row, ok := v.(core.Key)
			if len(columns) == 1 {
				row, ok = core.Key{v}, true
			}
			if !ok {
				yield(filter.IncludePair{}, fmt.Errorf("pair row %T", v))
				return
			}
			value := part(row, owner)
			target := part(row, lookupColumns(lk))
			pair := filter.IncludePair{Owner: value, Target: target}
			if !yield(pair, nil) {
				return
			}
		}
	}
	return seq, nil
}

// keysOnlyLookup answers unfiltered lookups only, as a store that predates
// relation filters does.
type keysOnlyLookup struct{ l sqlMembershipLookup }

func (k keysOnlyLookup) LookupValues(ctx context.Context, lk *filter.Lookup) ([]any, error) {
	values, err := k.l.LookupValues(ctx, lk)
	return values, err
}

// runRelationIncludes lists t1's devices including their commands, tags and
// shared types: only related rows the request may see, and none for an
// owner without them.
func runRelationIncludes(t *testing.T, b sqlBackend, r quarrytest.RelResources, db *sql.DB) {
	t.Helper()
	req, err := r.Devices.ParseList(url.Values{filter.ParamInclude: {"commands,tags,shared_types"}, filter.ParamPageSize: {"50"}})
	require.NoError(t, err)
	want := map[string]map[string][]string{
		"commands":     {"d1": {"c1", "c2"}, "d2": {"c3"}}, // d3's is deleted, d4's another tenant's
		"tags":         {"d1": {"red"}},                    // d2's tag is deleted, d3's another tenant's
		"shared_types": {"d1": {"pt"}, "d2": {"t1x"}},      // t2x is t2's own type
	}
	_, err = r.Devices.ParseList(url.Values{filter.ParamInclude: {"type"}})
	require.Error(t, err, "a belongs-to is not includable")

	if b.engine == Memory {
		page := listPage(t, r.Devices, req, quarrytest.RelationScopeT1())
		assert.Equal(t, want, page.Relations)
		_, err = r.Devices.List(t.Context(), req, quarry.Scope{Tenant: "t1"})
		assert.ErrorIs(t, err, filter.ErrRelatedPolicyRequired, "a policy-scoped include needs the target's policy")
		return
	}
	quarrytest.Checked(t, r.Devices.Provider())
	plan, err := r.Devices.BuildList(req, quarrytest.RelationScopeT1())
	require.NoError(t, err)
	queries, err := r.Devices.IncludeQueries(plan, []quarry.Key{{"d1"}, {"d2"}, {"d3"}, {"d4"}})
	require.NoError(t, err)
	require.Len(t, queries, 3)
	got := map[string]map[string][]string{}
	for _, q := range queries {
		ids := map[string][]string{}
		for _, row := range dbtest.QueryRows[[]any](t, db, q.SQL, q.Args...) {
			owner, ownerOK := row[0].(string)
			target, targetOK := row[1].(string)
			require.True(t, ownerOK)
			require.True(t, targetOK)
			ids[owner] = append(ids[owner], target)
		}
		got[q.Field] = ids
	}
	assert.Equal(t, want, got)

	plan, err = r.Devices.BuildList(req, quarry.Scope{Tenant: "t1"})
	require.NoError(t, err)
	_, err = r.Devices.IncludeQueries(plan, []quarry.Key{{"d1"}})
	assert.ErrorIs(t, err, filter.ErrRelatedPolicyRequired, "a policy-scoped include needs the target's policy")
}

// runRelationFacets counts t1's devices per visible related key.
func runRelationFacets(t *testing.T, b sqlBackend, r quarrytest.RelResources, db *sql.DB) {
	t.Helper()
	req, err := r.Devices.ParseList(url.Values{filter.ParamFacets: {"commands,tags,shared_types"}})
	require.NoError(t, err)
	want := map[string]map[string]int64{
		"commands":     {"c1": 1, "c2": 1, "c3": 1},
		"tags":         {"red": 1},
		"shared_types": {"pt": 1, "t1x": 1},
	}
	if b.engine == Memory {
		assert.Equal(t, want, pageCounts(listPage(t, r.Devices, req, quarrytest.RelationScopeT1()).Facets))
		return
	}
	quarrytest.Checked(t, r.Devices.Provider())
	plan, err := r.Devices.BuildList(req, quarrytest.RelationScopeT1())
	require.NoError(t, err)
	require.NotNil(t, plan.Facets)
	got := map[string]map[string]int64{}
	for _, row := range dbtest.QueryRows[[]any](t, db, plan.Facets.SQL, plan.Facets.Args...) {
		field, fieldOK := row[0].(string)
		key, keyOK := row[1].(string)
		require.True(t, fieldOK)
		require.True(t, keyOK)
		if got[field] == nil {
			got[field] = map[string]int64{}
		}
		switch n := row[2].(type) {
		case int64:
			got[field][key] = n
		case int32:
			got[field][key] = int64(n)
		}
	}
	assert.Equal(t, want, got)
}

// pageCounts are a page's facets as bucketCounts reads a facet query's.
func pageCounts(facets map[string][]filter.FacetBucket) map[string]map[string]int64 {
	got := map[string]map[string]int64{}
	for field, buckets := range facets {
		got[field] = map[string]int64{}
		for _, b := range buckets {
			got[field][b.Key] = b.Count
		}
	}
	return got
}

// runRelationUnknownPolicy lists t1's devices under a related policy that
// is SQL's unknown, as BuildBaseConstraints writes one without a tenant: no
// related row is visible, so a relation filter matches no owner and an
// include or facet holds no related row. That holds where the target is
// aliased too: in an include and a facet, and in a relation back to the
// owner's own table. Raw policy SQL is still refused under an alias.
func runRelationUnknownPolicy(t *testing.T, b sqlBackend, r quarrytest.RelResources, db *sql.DB) {
	t.Helper()
	unknown := func(table string) quarry.Scope {
		scope := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
			table: {Constraints: []*filter.PolicyConstraint{filter.UnknownConstraint()}},
		}}
		return scope
	}
	list := func(t *testing.T, owner interface {
		Provider() *quarry.Provider
		ParseList(url.Values) (*quarry.ListRequest, error)
		BuildList(*quarry.ListRequest, quarry.Scope) (*quarry.ListPlan, error)
	}, q url.Values, s quarry.Scope) *quarry.ListPlan {
		t.Helper()
		req, err := owner.ParseList(q)
		require.NoError(t, err)
		quarrytest.Checked(t, owner.Provider())
		plan, err := owner.BuildList(req, s)
		require.NoError(t, err)
		return plan
	}
	ids := func(t *testing.T, sql string, args []any) []string {
		ids := rowIDs(t, dbtest.QueryRows[[]any](t, db, sql, args...))
		return ids
	}

	t.Run("relation filter", func(t *testing.T) {
		if b.engine == Memory {
			assert.Empty(t, relationList(t, b, r.Devices, db, url.Values{filter.ParamFilter: {`{"type":{"$is":{}}}`}}, unknown("device_types"), func(d quarrytest.RelDevice) string { return d.ID }))
			return
		}
		plan := list(t, r.Devices, url.Values{filter.ParamFilter: {`{"type":{"$is":{}}}`}}, unknown("device_types"))
		assert.Empty(t, ids(t, plan.Page.SQL, plan.Page.Args), plan.Page.SQL)
	})
	// page is the Memory engine's page of t1's devices for q.
	page := func(t *testing.T, q url.Values) *filter.Page[quarrytest.RelDevice] {
		t.Helper()
		req, err := r.Devices.ParseList(q)
		require.NoError(t, err)
		page := listPage(t, r.Devices, req, unknown("device_types"))
		return page
	}
	t.Run("include", func(t *testing.T) {
		if b.engine == Memory {
			assert.Empty(t, page(t, url.Values{filter.ParamInclude: {"shared_types"}}).Relations["shared_types"])
			return
		}
		plan := list(t, r.Devices, url.Values{filter.ParamInclude: {"shared_types"}}, unknown("device_types"))
		queries, err := r.Devices.IncludeQueries(plan, []quarry.Key{{"d1"}, {"d2"}, {"d3"}, {"d4"}})
		require.NoError(t, err)
		require.Len(t, queries, 1)
		assert.Empty(t, dbtest.QueryRows[[]any](t, db, queries[0].SQL, queries[0].Args...), queries[0].SQL)
	})
	t.Run("facet", func(t *testing.T) {
		if b.engine == Memory {
			assert.Empty(t, page(t, url.Values{filter.ParamFacets: {"shared_types"}}).Facets["shared_types"])
			return
		}
		plan := list(t, r.Devices, url.Values{filter.ParamFacets: {"shared_types"}}, unknown("device_types"))
		require.NotNil(t, plan.Facets)
		assert.Empty(t, dbtest.QueryRows[[]any](t, db, plan.Facets.SQL, plan.Facets.Args...), plan.Facets.SQL)
	})

	// A second resource over the assets table relates each asset to its
	// parent through the policy, so the target is the owner's own table.
	assetsDef := quarry.MustDefine[quarrytest.RelAsset]("assets", quarry.TenantColumn("tenant_id"))
	assetsModel := quarry.MustModel(quarry.Related(assetsDef, "parent", quarry.BelongsTo(assetsDef, "parent_id", quarry.PolicyScoped(), quarry.Unenforced())))
	boundAssets := quarrytest.BindModel(t, assetsModel, r.Assets.Provider())
	assets := quarry.Of(boundAssets, assetsDef)
	t.Run("aliased relation filter", func(t *testing.T) {
		if b.engine == Memory {
			assetIDs := func(t *testing.T, s quarry.Scope) []string {
				assetIDs := relationList(t, b, assets, db, url.Values{filter.ParamFilter: {`{"parent":{"$is":{}}}`}}, s, func(a quarrytest.RelAsset) string { return a.ID })
				return assetIDs
			}
			assert.Equal(t, []string{"a2"}, assetIDs(t, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"assets": {}}}), "an empty policy admits every parent")
			assert.Empty(t, assetIDs(t, unknown("assets")))
			return
		}
		all := list(t, assets, url.Values{filter.ParamFilter: {`{"parent":{"$is":{}}}`}}, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"assets": {}}})
		assert.Equal(t, []string{"a2"}, ids(t, all.Page.SQL, all.Page.Args), "an empty policy admits every parent")
		plan := list(t, assets, url.Values{filter.ParamFilter: {`{"parent":{"$is":{}}}`}}, unknown("assets"))
		assert.Empty(t, ids(t, plan.Page.SQL, plan.Page.Args), plan.Page.SQL)
	})
	t.Run("raw SQL under an alias", func(t *testing.T) {
		req, err := assets.ParseList(url.Values{filter.ParamFilter: {`{"parent":{"$is":{}}}`}})
		require.NoError(t, err)
		raw := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
			"assets": {Constraints: []*filter.PolicyConstraint{{RawSQL: "assets.name = $1", RawArgs: []any{"root"}}}},
		}}
		if !b.supports(RawPolicies) {
			_, err = assets.List(t.Context(), req, raw)
			assert.ErrorIs(t, err, quarry.ErrUnsupported, "raw policy SQL runs on no table of a provider that runs no SQL")
			return
		}
		quarrytest.Checked(t, assets.Provider())
		_, err = assets.BuildList(req, raw)
		assert.ErrorContains(t, err, "raw SQL cannot be applied to the aliased relation table")
	})
}

// runRelationWrites patches t1's devices' memberships: pairs are made only
// with targets the request may relate (live, in the tenant, or admitted by
// the target's policy), and a replace or remove reaches only pairs to such
// targets, so pairs the request cannot see stay.
func runRelationWrites(t *testing.T, b sqlBackend, r quarrytest.RelResources, db *sql.DB) {
	t.Helper()
	apply := func(id, body string, merge bool) {
		t.Helper()
		var p *patch.ParsedPatch
		var err error
		if merge {
			p, err = r.Devices.ParseMergePatch([]byte(body))
		} else {
			p, err = r.Devices.ParsePatch([]byte(body))
		}
		require.NoError(t, err, body)
		_, err = r.Devices.Update(t.Context(), p, quarry.ByID(id), quarrytest.RelationScopeT1())
		require.NoError(t, err, body)
	}
	pairs := func(table, column, device string) []string {
		t.Helper()
		var targets []string
		for _, row := range b.tableRows(t, db, table, "device_id", column) {
			if row[0] == device {
				targets = append(targets, fmt.Sprint(row[1]))
			}
		}
		slices.Sort(targets)
		return targets
	}

	apply("d2", `{"tags":["red","old","t2red","missing"]}`, true)
	assert.Equal(t, []string{"old", "red"}, pairs("device_tags", "tag_id", "d2"), "only red is visible; the pair to the deleted tag stays")

	apply("d3", `[{"op":"add","path":"/tags","value":["red","t2red"]}]`, false)
	assert.Equal(t, []string{"red", "t2red"}, pairs("device_tags", "tag_id", "d3"), "t2's tag is not paired; its old pair stays")

	apply("d1", `[{"op":"remove","path":"/tags","value":["red"]}]`, false)
	assert.Empty(t, pairs("device_tags", "tag_id", "d1"))

	apply("d1", `{"shared_types":["t1x","t2x"]}`, true)
	assert.Equal(t, []string{"t1x", "t2x"}, pairs("device_shared_types", "type_id", "d1"), "pt is replaced, t2x is t2's own: kept, never added")

	apply("d4", `{"tags":[]}`, true)
	assert.Equal(t, []string{"red"}, pairs("device_tags", "tag_id", "d4"), "clearing reaches t1's pairs only; d4's pair is t2's")
}

// Relations resolved outside SQL, held to what SQL answers: a backend that
// holds rows in memory resolves a filter's relation predicates
// (filter.ResolveMemberships) and includes (filter.ResolveInclude) through
// lookups, then evaluates the filter on each row. Each case runs through
// two lookups over one database: its tables loaded into memory, answered
// by filter.MatchLookupRow and filter.Evaluate (governedMemory), and the
// database running the SQL each lookup renders (sqlMembershipLookup).

// resolvedLookup is a store that answers every lookup a relation resolves
// through.
type resolvedLookup interface {
	filter.RelationLookup
	filter.IncludeLookup
}

// resolvedStores loads tables into memory and names each lookup: the SQL
// lookup's compiled for b's dialect typed by their catalog.
func resolvedStores(t *testing.T, db *sql.DB, b sqlBackend, tables ...string) (governedMemory, map[string]resolvedLookup) {
	t.Helper()
	store := governedMemory{}
	for _, table := range tables {
		store[table] = append(store[table], dbtest.QueryRows[map[string]any](t, db, "SELECT * FROM "+b.dialect.QuoteIdent(table))...)
	}
	typed := b.typed(t, db)
	lookups := map[string]resolvedLookup{
		"memory": store,
		"sql":    sqlMembershipLookup{t: t, d: typed.dialect, db: db},
	}
	return store, lookups
}

// assertResolvedFilters requires each filter document to select the rows
// of r outside SQL that it selects in SQL on r's provider, through every
// lookup.
func assertResolvedFilters[T any](t *testing.T, store governedMemory, lookups map[string]resolvedLookup, r *quarry.Resource[T], docs ...string) {
	t.Helper()
	types := resourceKeyTypes(t, r)
	for _, doc := range docs {
		var want []string
		for _, item := range crxPage(t, r, url.Values{filter.ParamFilter: {doc}}).Items {
			key, err := r.Key(&item)
			require.NoError(t, err)
			want = append(want, keyText(t, types, key))
		}
		slices.Sort(want)
		for name, lookup := range lookups {
			t.Run(r.Table()+" "+doc+" "+name, func(t *testing.T) {
				req, err := r.ParseList(url.Values{filter.ParamFilter: {doc}})
				require.NoError(t, err)
				resolved, err := filter.ResolveMemberships(t.Context(), req.Filter(), lookup)
				require.NoError(t, err)
				var got []string
				for _, row := range store[r.Table()] {
					truth, err := filter.Evaluate(resolved.AST().Root, governedRow(r.Table(), row))
					require.NoError(t, err)
					if truth == filter.True {
						got = append(got, keyText(t, types, rowKey(r, row)))
					}
				}
				slices.Sort(got)
				assert.Equal(t, want, got)
			})
		}
	}
}

// assertResolvedIncludes requires each include of every row of r outside
// SQL to name the owners and targets SQL on r's provider names, through
// every lookup.
func assertResolvedIncludes[T any](t *testing.T, lookups map[string]resolvedLookup, r *quarry.Resource[T], fields ...string) {
	t.Helper()
	page := crxPage(t, r, url.Values{filter.ParamInclude: {strings.Join(fields, ",")}})
	owners := make([]core.Key, len(page.Items))
	for i := range page.Items {
		key, err := r.Key(&page.Items[i])
		require.NoError(t, err)
		owners[i] = key
	}
	schema := r.FilterSchema()
	for _, field := range fields {
		for name, lookup := range lookups {
			t.Run(r.Table()+" includes "+field+" "+name, func(t *testing.T) {
				rows, err := filter.ResolveInclude(t.Context(), schema.Fields[field], owners, lookup)
				require.NoError(t, err)
				assert.Empty(t, rows.Truncated)
				want := page.Relations[field]
				if want == nil {
					want = map[string][]string{}
				}
				assert.Equal(t, want, rows.IDs)
			})
		}
	}
}

// resourceKeyTypes are the types of r's key columns, as its filter schema
// declares them.
func resourceKeyTypes[T any](t *testing.T, r *quarry.Resource[T]) []core.TypeInfo {
	t.Helper()
	schema := r.FilterSchema()
	var types []core.TypeInfo
	for _, column := range r.PrimaryKeyColumns() {
		var field *filter.FieldSchema
		for _, f := range schema.Fields {
			if f.Column == column && f.Relation == nil && f.Path == nil {
				field = f
			}
		}
		require.NotNil(t, field, "key column %s has no filter field", column)
		types = append(types, core.TypeInfo{Type: field.DataType, NumberKind: field.NumberKind})
	}
	return types
}

// rowKey is a stored row's key, a value per key column of r.
func rowKey[T any](r *quarry.Resource[T], row map[string]any) core.Key {
	columns := r.PrimaryKeyColumns()
	key := make(core.Key, len(columns))
	for i, c := range columns {
		key[i] = row[c]
	}
	return key
}

func keyText(t *testing.T, types []core.TypeInfo, key core.Key) string {
	t.Helper()
	text, err := core.KeyTextOf(types, key)
	require.NoError(t, err)
	return text
}
