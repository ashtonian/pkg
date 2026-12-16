//go:build integration

package corpus

import (
	"database/sql"
	"errors"
	"net/url"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// sharedSite is keyed within its tenant, and its labels' pair table holds
// the tenant in the owner's key alone.
type sharedSite struct {
	TenantID string   `json:"tenant_id" db:"tenant_id"`
	ID       string   `json:"id"        db:"id"        quarry:"filter,sort"`
	Name     string   `json:"name"      db:"name"      quarry:"filter,sort,patch"`
	Labels   []string `json:"-"         db:"-"         quarry:"filter,include,patch" relation_name:"labels" relation:"shared_site_labels,tenant_id+site_id,label,tenant_id+id,tenant_id" indexed:"true"`
}

type sharedTag struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

// relationWritesATenantHeldInTheOwnersKey: a pair table that names its
// tenant column in the owner's key too takes each pair, written by a patch
// and by a create, through a target table and by key alone, and the pairs
// of another tenant's owner of the same id stay as they are.
func relationWritesATenantHeldInTheOwnersKey(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		dbtest.Exec(t, db,
			"CREATE TABLE shared_sites (tenant_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, PRIMARY KEY (tenant_id, id))",
			"CREATE TABLE shared_tags (id TEXT NOT NULL PRIMARY KEY, tenant_id TEXT NOT NULL)",
			"CREATE TABLE shared_site_tags (tenant_id TEXT NOT NULL, site_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (tenant_id, site_id, tag_id))",
			"CREATE TABLE shared_site_labels (tenant_id TEXT NOT NULL, site_id TEXT NOT NULL, label TEXT NOT NULL, PRIMARY KEY (tenant_id, site_id, label))",
			"INSERT INTO shared_sites VALUES ('t1', 's', 'one'), ('t2', 's', 'two')",
			"INSERT INTO shared_tags VALUES ('red', 't1'), ('blue', 't1'), ('green', 't2')",
			"INSERT INTO shared_site_tags VALUES ('t1', 's', 'red'), ('t2', 's', 'green')",
			"INSERT INTO shared_site_labels VALUES ('t1', 's', 'old'), ('t2', 's', 'old')",
		)
		sitesDef := quarry.MustDefine[sharedSite]("shared_sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"), quarry.ClientKeys())
		tagsDef := quarry.MustDefine[sharedTag]("shared_tags", quarry.TenantColumn("tenant_id"))
		junction := quarry.Junction{Table: "shared_site_tags", Source: []string{"tenant_id", "site_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}
		model := quarry.MustModel(quarry.Related(sitesDef, "tags", quarry.ManyToMany(tagsDef, junction, quarry.Writable(), quarry.Includable())))
		sites := quarry.Of(quarrytest.BindModel(t, model, p), sitesDef)
		t1 := quarry.Scope{Tenant: "t1"}

		patched, err := sites.ParsePatch([]byte(`[{"op":"replace","path":"/tags","value":["blue","green"]},{"op":"add","path":"/labels","value":["new"]}]`))
		require.NoError(t, err)
		_, err = sites.Update(t.Context(), patched, quarry.ByKey(quarry.Key{"t1", "s"}), t1)
		require.NoError(t, err)
		created, err := sites.ParseCreate([]byte(`{"id":"n","name":"new","tags":["red","green"],"labels":["first"]}`))
		require.NoError(t, err)
		_, err = sites.Create(t.Context(), []*quarry.CreateRequest{created}, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"t1/n/red", "t1/s/blue", "t2/s/green"}, sharedPairs(t, db, "shared_site_tags", "tag_id"))
		assert.Equal(t, []string{"t1/n/first", "t1/s/new", "t1/s/old", "t2/s/old"}, sharedPairs(t, db, "shared_site_labels", "label"))

		included, err := sites.ParseGet(url.Values{filter.ParamInclude: {"tags,labels"}})
		require.NoError(t, err)
		row, err := sites.Get(t.Context(), included, quarry.Key{"t1", "s"}, t1)
		require.NoError(t, err)
		assert.Equal(t, map[string][]string{"tags": {"blue"}, "labels": {"new", "old"}}, row.Relations)

		// Rendered for owners of two tenants, the labels are the bound
		// tenant's owner's alone.
		op := patch.RelationPatchOp{Field: "labels", Schema: sites.FilterSchema().Fields["labels"].Relation, Verb: patch.RelationVerbAdd, Values: []any{"both"}}
		stmts, err := patch.RenderRelationOp(op, b.typed(t, db).dialect, []core.Key{{"t1", "s"}, {"t2", "s"}},
			patch.RenderRelationOpOptions{TenantValue: "t1", Owner: patch.RelationOwner{Tenant: "tenant_id"}})
		require.NoError(t, err)
		require.Len(t, stmts, 1)
		_, err = db.ExecContext(t.Context(), stmts[0].SQL, stmts[0].Args...)
		require.NoError(t, err, stmts[0].SQL)
		assert.Equal(t, []string{"t1/n/first", "t1/s/both", "t1/s/new", "t1/s/old", "t2/s/old"}, sharedPairs(t, db, "shared_site_labels", "label"))
	})
}

// sharedPairs are the rows of a pair table of sites as
// "<tenant>/<site>/<target>", in order.
func sharedPairs(t *testing.T, db *sql.DB, table, target string) []string {
	t.Helper()
	pairs := dbtest.QueryRows[string](t, db, "SELECT tenant_id || '/' || site_id || '/' || "+target+" FROM "+table+" ORDER BY 1")
	return pairs
}

// tkSite, tkDevice and tkTag are keyed within their tenant, so two tenants'
// rows may share an id: a device belongs to a site and has tags.
type tkSite struct {
	TenantID string `json:"tenant_id" db:"tenant_id"`
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	Name     string `json:"name"      db:"name"      quarry:"filter,patch"`
}

type tkDevice struct {
	TenantID string  `json:"tenant_id" db:"tenant_id"`
	ID       int64   `json:"id"        db:"id"        quarry:"filter,sort"`
	SiteID   *string `json:"site_id"   db:"site_id"   quarry:"filter,patch"`
	Name     string  `json:"name"      db:"name"      quarry:"filter,patch"`
}

type tkTag struct {
	TenantID string `json:"tenant_id" db:"tenant_id"`
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	Label    string `json:"label"     db:"label"     quarry:"filter,patch"`
}

// tkRelations is how a model spells the keys its relations pair: the
// foreign key of a device's site and the pair table of its tags.
type tkRelations struct {
	foreignKey []string
	pairs      quarry.Junction
	onDelete   quarry.DeleteRule
}

type tkGraph struct {
	sites   *quarry.Resource[tkSite]
	devices *quarry.Resource[tkDevice]
	tags    *quarry.Resource[tkTag]
}

func tkResources(t *testing.T, p *quarry.Provider, rels tkRelations) tkGraph {
	t.Helper()
	keyed := []quarry.ResourceOption{quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"), quarry.ClientKeys()}
	sites := quarry.MustDefine[tkSite]("tk_sites", keyed...)
	devices := quarry.MustDefine[tkDevice]("tk_devices", keyed...)
	tags := quarry.MustDefine[tkTag]("tk_tags", keyed...)
	whole := rels.pairs
	whole.Source, whole.Target = []string{"tenant_id", "device_id"}, []string{"tenant_id", "tag_id"}
	model, err := quarry.NewModel(
		quarry.Related(sites, "devices", quarry.HasMany(devices, rels.foreignKey, quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable(), quarry.OnDelete(rels.onDelete))),
		quarry.Related(devices, "site", quarry.BelongsTo(sites, rels.foreignKey, quarry.Expandable())),
		quarry.Related(devices, "tags", quarry.ManyToMany(tags, rels.pairs, quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable(), quarry.Writable())),
		quarry.Related(devices, "any_tags", quarry.ManyToMany(tags, whole, quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable(), quarry.PolicyScoped())),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	g := tkGraph{sites: quarry.Of(bound, sites), devices: quarry.Of(bound, devices), tags: quarry.Of(bound, tags)}
	return g
}

// loadTk loads two tenants whose rows share every id but the tags blue, t1's,
// and green, t2's. onDelete is what deleting a site does to its devices.
func loadTk(t *testing.T, db *sql.DB, onDelete string) {
	t.Helper()
	dbtest.Exec(t, db,
		"CREATE TABLE tk_sites (tenant_id TEXT NOT NULL, id TEXT NOT NULL, name TEXT NOT NULL, PRIMARY KEY (tenant_id, id))",
		"CREATE TABLE tk_devices (tenant_id TEXT NOT NULL, id BIGINT NOT NULL, site_id TEXT, name TEXT NOT NULL, PRIMARY KEY (tenant_id, id), "+
			"FOREIGN KEY (tenant_id, site_id) REFERENCES tk_sites (tenant_id, id) ON DELETE "+onDelete+")",
		"CREATE TABLE tk_tags (tenant_id TEXT NOT NULL, id TEXT NOT NULL, label TEXT NOT NULL, PRIMARY KEY (tenant_id, id))",
		"CREATE TABLE tk_device_tags (tenant_id TEXT NOT NULL, device_id BIGINT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (tenant_id, device_id, tag_id))",
		"INSERT INTO tk_sites VALUES ('t1', 's1', 'north'), ('t1', 's2', 'empty'), ('t2', 's1', 'south')",
		"INSERT INTO tk_devices VALUES ('t1', 2, 's1', 'one-2'), ('t1', 10, 's1', 'one-10'), ('t1', 3, NULL, 'one-3'), ('t2', 2, 's1', 'two-2')",
		"INSERT INTO tk_tags VALUES ('t1', 'red', 'Red 1'), ('t1', 'blue', 'Blue 1'), ('t2', 'red', 'Red 2'), ('t2', 'green', 'Green 2')",
		"INSERT INTO tk_device_tags VALUES ('t1', 2, 'red'), ('t1', 2, 'blue'), ('t1', 10, 'red'), ('t2', 2, 'red'), ('t2', 2, 'green')",
	)
}

// pageKeys are the keys of page's items, in order.
func pageKeys[T any](page *filter.Page[T], key func(T) string) []string {
	var keys []string
	for _, item := range page.Items {
		keys = append(keys, key(item))
	}
	return keys
}

// tkPairs and tkSiteIDs are the pairs and the devices' sites of both
// tenants, in order.
func tkPairs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	pairs := dbtest.QueryRows[string](t, db, "SELECT tenant_id || '/' || CAST(device_id AS TEXT) || '/' || tag_id FROM tk_device_tags ORDER BY 1")
	return pairs
}

func tkSiteIDs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	sites := dbtest.QueryRows[string](t, db, "SELECT tenant_id || '/' || CAST(id AS TEXT) || '/' || COALESCE(site_id, '-') FROM tk_devices ORDER BY 1")
	return sites
}

func tkPage[T any](t *testing.T, r *quarry.Resource[T], q url.Values, scope quarry.Scope) *filter.Page[T] {
	t.Helper()
	req, err := r.ParseList(q)
	require.NoError(t, err)
	page := listPage(t, r, req, scope)
	return page
}

// relationKeysWithinATenant: related rows keyed within their tenant are
// named without it wherever the relation reads the scope's tenant, however
// the model spells the keys it pairs, and named whole where a request reads
// rows of several tenants or the target's policy decides them.
func relationKeysWithinATenant(t *testing.T, engine Engine) {
	whole := []string{"tenant_id", "device_id"}
	for _, spelling := range []struct {
		name string
		tkRelations
	}{
		{"keys that leave the tenant out", tkRelations{
			foreignKey: []string{"site_id"},
			pairs:      quarry.Junction{Table: "tk_device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"},
		}},
		{"keys that name the tenant", tkRelations{
			foreignKey: []string{"tenant_id", "site_id"},
			pairs:      quarry.Junction{Table: "tk_device_tags", Source: whole, Target: []string{"tenant_id", "tag_id"}, Tenant: "tenant_id"},
		}},
		{"a pair table whose owner key alone names it", tkRelations{
			foreignKey: []string{"site_id"},
			pairs:      quarry.Junction{Table: "tk_device_tags", Source: whole, Target: []string{"tag_id"}},
		}},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			rels := spelling.tkRelations
			rels.onDelete = quarry.Cascade
			runOn(t, engine, func(t *testing.T, b sqlBackend) {
				p, db := b.open(t)
				loadTk(t, db, "CASCADE")
				runRelationKeysWithinATenant(t, tkResources(t, p, rels), db)
			})
		})
	}
}

func runRelationKeysWithinATenant(t *testing.T, g tkGraph, db *sql.DB) {
	t1 := quarry.Scope{Tenant: "t1"}
	t2 := quarry.Scope{Tenant: "t2"}
	both := quarry.Scope{Governance: &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{quarrytest.GovEq("tenant_id", "t1"), quarrytest.GovEq("tenant_id", "t2")}}}
	deviceKey := func(d tkDevice) string {
		key := d.TenantID + "/" + strconv.FormatInt(d.ID, 10)
		return key
	}
	siteKey := func(s tkSite) string {
		key := s.TenantID + "/" + s.ID
		return key
	}

	t.Run("filters", func(t *testing.T) {
		devices := func(t *testing.T, doc string, scope quarry.Scope) []string {
			page := tkPage(t, g.devices, url.Values{filter.ParamFilter: {doc}, filter.ParamSort: {"id"}}, scope)
			keys := pageKeys(page, deviceKey)
			return keys
		}
		sites := func(t *testing.T, doc string, scope quarry.Scope) []string {
			page := tkPage(t, g.sites, url.Values{filter.ParamFilter: {doc}, filter.ParamSort: {"id"}}, scope)
			keys := pageKeys(page, siteKey)
			return keys
		}
		for _, tt := range []struct {
			name, filter  string
			list          func(*testing.T, string, quarry.Scope) []string
			one, two, all []string
		}{
			{"many-to-many, a key", `{"tags":"red"}`, devices, []string{"t1/2", "t1/10"}, []string{"t2/2"}, []string{"t1/2", "t2/2", "t1/10"}},
			{"many-to-many, $in", `{"tags":{"$in":["red","blue"]}}`, devices, []string{"t1/2", "t1/10"}, []string{"t2/2"}, []string{"t1/2", "t2/2", "t1/10"}},
			{"many-to-many, another tenant's key", `{"tags":"green"}`, devices, nil, []string{"t2/2"}, []string{"t2/2"}},
			{"many-to-many, $nin", `{"tags":{"$nin":["blue","green"]}}`, devices, []string{"t1/3", "t1/10"}, nil, []string{"t1/3", "t1/10"}},
			{"many-to-many, $null", `{"tags":{"$null":true}}`, devices, []string{"t1/3"}, nil, []string{"t1/3"}},
			{"belongs-to, a key", `{"site":"s1"}`, devices, []string{"t1/2", "t1/10"}, []string{"t2/2"}, []string{"t1/2", "t2/2", "t1/10"}},
			{"belongs-to, the row", `{"site":{"$is":{"name":"south"}}}`, devices, nil, []string{"t2/2"}, []string{"t2/2"}},
			{"has-many, a key", `{"devices":{"$in":[10]}}`, sites, []string{"t1/s1"}, nil, []string{"t1/s1"}},
			{"has-many, $ne", `{"devices":{"$ne":10}}`, sites, []string{"t1/s2"}, []string{"t2/s1"}, []string{"t2/s1", "t1/s2"}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.one, tt.list(t, tt.filter, t1))
				assert.Equal(t, tt.two, tt.list(t, tt.filter, t2))
				assert.Equal(t, tt.all, tt.list(t, tt.filter, both))
			})
		}
		flat := tkPage(t, g.devices, url.Values{"tags_in": {"red,blue"}, filter.ParamSort: {"id"}}, t1)
		assert.Equal(t, []string{"t1/2", "t1/10"}, pageKeys(flat, deviceKey), "a flat parameter names the key alike")
	})

	includes := url.Values{filter.ParamInclude: {"tags"}, filter.ParamFacets: {"tags"}}
	expansions := url.Values{filter.ParamExpand: {"tags,site"}}
	siteReads := url.Values{filter.ParamInclude: {"devices"}, filter.ParamFacets: {"devices"}}

	t.Run("one tenant", func(t *testing.T) {
		page := tkPage(t, g.devices, includes, t1)
		assert.Equal(t, map[string][]string{`["t1","2"]`: {"blue", "red"}, `["t1","10"]`: {"red"}}, page.Relations["tags"])
		assert.Equal(t, []filter.FacetBucket{{Key: "red", Count: 2}, {Key: "blue", Count: 1}}, page.Facets["tags"])

		page = tkPage(t, g.devices, expansions, t2)
		assert.Equal(t, map[string][]string{`["t2","2"]`: {"green", "red"}}, page.Relations["tags"])
		assert.Equal(t, map[string][]string{`["t2","2"]`: {"s1"}}, page.Relations["site"])
		tags, err := quarry.ExpandedRows[tkTag](page, "tags")
		require.NoError(t, err)
		assert.Equal(t, "Red 2", tags["red"].Item.Label)
		assert.Len(t, tags, 2)
		sites, err := quarry.ExpandedRows[tkSite](page, "site")
		require.NoError(t, err)
		assert.Equal(t, "south", sites["s1"].Item.Name)

		read := tkPage(t, g.sites, siteReads, t1)
		assert.Equal(t, map[string][]string{`["t1","s1"]`: {"2", "10"}}, read.Relations["devices"])
		assert.Equal(t, []filter.FacetBucket{{Key: "2", Count: 1}, {Key: "10", Count: 1}}, read.Facets["devices"], "ties order as the key's type does")

		req, err := g.sites.ParseGet(url.Values{filter.ParamInclude: {"devices"}})
		require.NoError(t, err)
		site, err := g.sites.Get(t.Context(), req, quarry.Key{"t2", "s1"}, t2)
		require.NoError(t, err)
		assert.Equal(t, map[string][]string{"devices": {"2"}}, site.Relations)
	})

	// The rows of two tenants that share an id are two keys, two buckets and
	// two rows.
	t.Run("both tenants", func(t *testing.T) {
		page := tkPage(t, g.devices, includes, both)
		assert.Equal(t, map[string][]string{
			`["t1","2"]`: {`["t1","blue"]`, `["t1","red"]`}, `["t1","10"]`: {`["t1","red"]`}, `["t2","2"]`: {`["t2","green"]`, `["t2","red"]`},
		}, page.Relations["tags"])
		assert.ElementsMatch(t, []filter.FacetBucket{
			{Key: `["t1","red"]`, Count: 2}, {Key: `["t1","blue"]`, Count: 1}, {Key: `["t2","green"]`, Count: 1}, {Key: `["t2","red"]`, Count: 1},
		}, page.Facets["tags"])

		page = tkPage(t, g.devices, expansions, both)
		assert.Equal(t, map[string][]string{`["t1","2"]`: {`["t1","s1"]`}, `["t1","10"]`: {`["t1","s1"]`}, `["t2","2"]`: {`["t2","s1"]`}}, page.Relations["site"])
		tags, err := quarry.ExpandedRows[tkTag](page, "tags")
		require.NoError(t, err)
		assert.Len(t, tags, 4)
		assert.Equal(t, "Red 1", tags[`["t1","red"]`].Item.Label)
		assert.Equal(t, "Red 2", tags[`["t2","red"]`].Item.Label)
		sites, err := quarry.ExpandedRows[tkSite](page, "site")
		require.NoError(t, err)
		assert.Equal(t, "north", sites[`["t1","s1"]`].Item.Name)
		assert.Equal(t, "south", sites[`["t2","s1"]`].Item.Name)

		read := tkPage(t, g.sites, siteReads, both)
		assert.Equal(t, map[string][]string{`["t1","s1"]`: {`["t1","2"]`, `["t1","10"]`}, `["t2","s1"]`: {`["t2","2"]`}}, read.Relations["devices"])
		assert.ElementsMatch(t, []filter.FacetBucket{{Key: `["t1","2"]`, Count: 1}, {Key: `["t1","10"]`, Count: 1}, {Key: `["t2","2"]`, Count: 1}}, read.Facets["devices"])
	})

	t.Run("a policy-scoped target", func(t *testing.T) {
		related := map[string]*filter.PolicyConstraints{"tk_tags": {Or: both.Governance.Or}}
		for name, scope := range map[string]quarry.Scope{"one tenant": {Tenant: "t1", Related: related}, "both": {Governance: both.Governance, Related: related}} {
			t.Run(name, func(t *testing.T) {
				page := tkPage(t, g.devices, url.Values{filter.ParamInclude: {"any_tags"}, filter.ParamFacets: {"any_tags"}, filter.ParamExpand: {"any_tags"}}, scope)
				assert.Equal(t, []string{`["t1","blue"]`, `["t1","red"]`}, page.Relations["any_tags"][`["t1","2"]`])
				assert.Contains(t, page.Facets["any_tags"], filter.FacetBucket{Key: `["t1","red"]`, Count: 2})
				tags, err := quarry.ExpandedRows[tkTag](page, "any_tags")
				require.NoError(t, err)
				assert.Equal(t, "Red 1", tags[`["t1","red"]`].Item.Label)
			})
		}
		_, err := g.devices.ParseList(url.Values{filter.ParamFilter: {`{"any_tags":{"$in":["red"]}}`}})
		requireParseCode(t, err, filter.ECodeInvalidOperator)
	})

	// The scope names the tenant, so the key's tenant column is no request
	// field; a keyset, a policy and a read by key still resolve it.
	t.Run("the tenant column", func(t *testing.T) {
		for _, tt := range []struct {
			query url.Values
			code  core.Code
		}{
			{url.Values{filter.ParamFilter: {`{"tenant_id":"t2"}`}}, filter.ECodeUnknownField},
			{url.Values{"tenant_id": {"t2"}}, filter.ECodeUnknownField},
			{url.Values{filter.ParamFilter: {`{"tags":{"$some":{"tenant_id":"t2"}}}`}}, filter.ECodeUnknownField},
			{url.Values{filter.ParamSort: {"tenant_id"}}, core.CodeSortFieldNotAllowed},
		} {
			_, err := g.devices.ParseList(tt.query)
			requireParseCode(t, err, tt.code)
		}
		keys := tkWalk(t, g.devices, "id", both, deviceKey)
		assert.Equal(t, []string{"t1/2", "t2/2", "t1/3", "t1/10"}, keys)
		policed := quarry.Scope{Tenant: "t1", Policy: quarrytest.GovEq("tenant_id", "t1")}
		page := tkPage(t, g.devices, url.Values{filter.ParamSort: {"id"}}, policed)
		assert.Equal(t, []string{"t1/2", "t1/3", "t1/10"}, pageKeys(page, deviceKey))
	})

	t.Run("writes", func(t *testing.T) {
		patched, err := g.devices.ParseMergePatch([]byte(`{"tags":["blue","green"]}`))
		require.NoError(t, err)
		_, err = g.devices.Update(t.Context(), patched, quarry.ByKey(quarry.Key{"t1", int64(2)}), t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"t1/10/red", "t1/2/blue", "t2/2/green", "t2/2/red"}, tkPairs(t, db), "green is t2's tag")
		removed, err := g.devices.ParsePatch([]byte(`[{"op":"remove","path":"/tags","value":["red"]},{"op":"replace","path":"/site_id","value":"s2"}]`))
		require.NoError(t, err)
		_, err = g.devices.Update(t.Context(), removed, quarry.ByKey(quarry.Key{"t1", int64(10)}), t1)
		require.NoError(t, err)
		created, err := g.devices.ParseCreate([]byte(`{"id":4,"name":"two-4","site_id":"s1","tags":["red","blue"]}`))
		require.NoError(t, err)
		_, err = g.devices.Create(t.Context(), []*quarry.CreateRequest{created}, t2)
		require.NoError(t, err)
		assert.Equal(t, []string{"t1/2/blue", "t2/2/green", "t2/2/red", "t2/4/red"}, tkPairs(t, db))

		_, err = g.sites.Delete(t.Context(), quarry.ByKey(quarry.Key{"t1", "s1"}), t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"t1/10/s2", "t1/3/-", "t2/2/s1", "t2/4/s1"}, tkSiteIDs(t, db))
	})
}

// restrictHoldsWhereATriggerClears: a NO ACTION foreign key whose column a
// trigger clears before the delete carries out Restrict, so a delete of an
// owner with related rows clears theirs, and SetNull, which the check cannot
// see a trigger carry out, is refused.
func restrictHoldsWhereATriggerClears(t *testing.T, engine Engine) {
	t1 := quarry.Scope{Tenant: "t1"}
	byKey := quarry.ByKey(quarry.Key{"t1", "s1"})
	rels := tkRelations{foreignKey: []string{"site_id"}, pairs: quarry.Junction{Table: "tk_device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}}
	open := func(t *testing.T, b sqlBackend, rule quarry.DeleteRule) (tkGraph, *sql.DB) {
		p, db := b.open(t)
		loadTk(t, db, "NO ACTION")
		dbtest.Exec(t, db, "CREATE TRIGGER tk_clear_site BEFORE DELETE ON tk_sites BEGIN "+
			"UPDATE tk_devices SET site_id = NULL WHERE tenant_id = OLD.tenant_id AND site_id = OLD.id; END")
		rels.onDelete = rule
		g := tkResources(t, p, rels)
		return g, db
	}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		g, db := open(t, b, quarry.Restrict)
		require.Equal(t, []string{"t1/10/s1", "t1/2/s1", "t1/3/-", "t2/2/s1"}, tkSiteIDs(t, db))
		_, err := g.sites.Delete(t.Context(), byKey, t1)
		require.NoError(t, err)
		assert.Equal(t, []string{"t1/10/-", "t1/2/-", "t1/3/-", "t2/2/s1"}, tkSiteIDs(t, db))

		g, db = open(t, b, quarry.SetNull)
		_, err = g.sites.Delete(t.Context(), byKey, t1)
		declaration, ok := errors.AsType[*quarry.DeclarationError](err)
		require.True(t, ok, "%v", err)
		assert.Contains(t, declaration.Database, "ON DELETE NO ACTION")
		assert.Equal(t, []string{"t1/10/s1", "t1/2/s1", "t1/3/-", "t2/2/s1"}, tkSiteIDs(t, db))
	})
}

// tenantPlan is a table's one row per tenant, keyed by the tenant alone.
type tenantPlan struct {
	TenantID string `json:"tenant_id" db:"tenant_id" quarry:"sort"`
	Plan     string `json:"plan"      db:"plan"      quarry:"filter,sort"`
}

// tenantIsTheWholeKey: a tenant column that is the whole key names the rows,
// so requests filter by it without a tag, sort by it where it is tagged, and
// page on it, and the schema document says so.
func tenantIsTheWholeKey(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		dbtest.Exec(t, db,
			"CREATE TABLE tenant_plans (tenant_id TEXT NOT NULL PRIMARY KEY, plan TEXT NOT NULL)",
			"INSERT INTO tenant_plans VALUES ('t1', 'free'), ('t2', 'paid'), ('t3', 'free'), ('t4', 'free')",
		)
		def := quarry.MustDefine[tenantPlan]("tenant_plans", quarry.PrimaryKey("tenant_id"), quarry.TenantColumn("tenant_id"))
		plans, err := def.Bind(p)
		require.NoError(t, err)
		require.NoError(t, p.Check(t.Context()))
		var tree []*filter.PolicyConstraints
		for _, tenant := range []string{"t1", "t2", "t3"} {
			tree = append(tree, quarrytest.GovEq("tenant_id", tenant))
		}
		three := quarry.Scope{Governance: &filter.PolicyConstraints{Or: tree}}
		tenantOf := func(row tenantPlan) string { return row.TenantID }

		for _, tt := range []struct {
			name  string
			query url.Values
			scope quarry.Scope
			want  []string
		}{
			{"a filter", url.Values{filter.ParamFilter: {`{"tenant_id":{"$in":["t1","t3","t4"]}}`}}, three, []string{"t1", "t3"}},
			{"a range", url.Values{filter.ParamFilter: {`{"tenant_id":{"$gt":"t1"}}`}}, three, []string{"t2", "t3"}},
			{"a flat parameter", url.Values{"tenant_id": {"t2"}}, three, []string{"t2"}},
			{"a sort", url.Values{filter.ParamSort: {"-tenant_id"}}, three, []string{"t3", "t2", "t1"}},
			{"the scope's tenant", url.Values{filter.ParamFilter: {`{"tenant_id":"t1"}`}}, quarry.Scope{Tenant: "t1"}, []string{"t1"}},
			{"another tenant", url.Values{filter.ParamFilter: {`{"tenant_id":"t2"}`}}, quarry.Scope{Tenant: "t1"}, nil},
		} {
			t.Run(tt.name, func(t *testing.T) {
				page := tkPage(t, plans, tt.query, tt.scope)
				assert.Equal(t, tt.want, pageKeys(page, tenantOf))
			})
		}
		// The plan repeats, so each page but the first starts from the key.
		for sort, want := range map[string][]string{"plan": {"t1", "t3", "t2"}, "-tenant_id": {"t3", "t2", "t1"}} {
			t.Run("pages by "+sort, func(t *testing.T) {
				keys := tkWalk(t, plans, sort, three, tenantOf)
				assert.Equal(t, want, keys)
			})
		}

		doc := def.Schema()
		assert.Equal(t, []string{"tenant_id"}, doc.Key)
		assert.ElementsMatch(t, []string{"eq", "gt", "gte", "lt", "lte", "in"}, doc.Filter.Fields["tenant_id"].Operators)
		assert.Contains(t, doc.Sort.Fields, "tenant_id")
	})
}

// tkWalk is the key of each row of r's list under scope, read a row at a
// time in sort's order.
func tkWalk[T any](t *testing.T, r *quarry.Resource[T], sort string, scope quarry.Scope, key func(T) string) []string {
	t.Helper()
	var keys []string
	cursor := ""
	for {
		q := url.Values{filter.ParamPageSize: {"1"}, filter.ParamSort: {sort}}
		if cursor != "" {
			q.Set(filter.ParamCursor, cursor)
		}
		page := tkPage(t, r, q, scope)
		keys = append(keys, pageKeys(page, key)...)
		if !page.PageInfo.HasNextPage {
			return keys
		}
		cursor = string(page.PageInfo.EndCursor)
	}
}

// tkVisit is a row whose tenant may be NULL, as an ON DELETE SET NULL that
// clears it needs on CockroachDB, which takes none over a NOT NULL column.
type tkVisit struct {
	ID       int64   `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID *string `json:"tenant_id" db:"tenant_id"`
	SiteID   *string `json:"site_id"   db:"site_id"   quarry:"filter"`
}

// setNullKeepsTheTenant: a SetNull rule on a foreign key that holds the
// tenant clears the rest of it. PostgreSQL names the columns it clears; a
// key that clears every one of them is refused before any request.
func setNullKeepsTheTenant(t *testing.T, engine Engine) {
	rels := tkRelations{
		foreignKey: []string{"tenant_id", "site_id"},
		pairs:      quarry.Junction{Table: "tk_device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"},
		onDelete:   quarry.SetNull,
	}
	t1 := quarry.Scope{Tenant: "t1"}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		if b.engine == Postgres {
			p, db := b.open(t)
			loadTk(t, db, "SET NULL (site_id)")
			g := tkResources(t, p, rels)
			_, err := g.sites.Delete(t.Context(), quarry.ByKey(quarry.Key{"t1", "s1"}), t1)
			require.NoError(t, err)
			assert.Equal(t, []string{"t1/10/-", "t1/2/-", "t1/3/-", "t2/2/s1"}, tkSiteIDs(t, db))
		}
		const clearsTheTenant = "SetNull clears (site_id) alone, and the key clears (tenant_id) too"
		if b.engine != Cockroach {
			p, db := b.open(t)
			loadTk(t, db, "SET NULL")
			g := tkResources(t, p, rels)
			_, err := g.sites.Delete(t.Context(), quarry.ByKey(quarry.Key{"t1", "s1"}), t1)
			declaration, ok := errors.AsType[*quarry.DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Contains(t, declaration.Database, clearsTheTenant)
		}
		p, db := b.open(t)
		loadTk(t, db, "CASCADE")
		dbtest.Exec(t, db, "CREATE TABLE tk_visits (id BIGINT NOT NULL PRIMARY KEY, tenant_id TEXT, site_id TEXT, "+
			"FOREIGN KEY (tenant_id, site_id) REFERENCES tk_sites (tenant_id, id) ON DELETE SET NULL)")
		sites := quarry.MustDefine[tkSite]("tk_sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"), quarry.ClientKeys())
		visits := quarry.MustDefine[tkVisit]("tk_visits", quarry.TenantColumn("tenant_id"))
		model, err := quarry.NewModel(quarry.Related(sites, "visits", quarry.HasMany(visits, "site_id", quarry.OnDelete(quarry.SetNull))))
		require.NoError(t, err)
		quarrytest.BindModel(t, model, p)
		err = p.Check(t.Context())
		declaration, ok := errors.AsType[*quarry.DeclarationError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, "tk_visits", declaration.Table)
		assert.Contains(t, declaration.Database, clearsTheTenant)
	})
}
