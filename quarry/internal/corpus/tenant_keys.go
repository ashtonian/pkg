//go:build integration

package corpus

import (
	"database/sql"
	"net/url"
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
