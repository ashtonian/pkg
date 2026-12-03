//go:build integration

package corpus

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// tenantOwner and tenantItem are the rows of relations whose tables the
// case names: an item is both a child of the owner its owner_id names and
// a target its owner pairs to. Shout reads the item's name through the
// item table's own name where the engine computes columns.
type tenantOwner struct {
	ID       string `json:"id" db:"id" quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
}

type tenantItem struct {
	ID       string `json:"id" db:"id" quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	OwnerID  string `json:"owner_id" db:"owner_id"`
	Name     string `json:"name" db:"name"`
	Shout    string `json:"shout" db:"shout"`
}

// A relation's tables may take any name, one an include's or an
// expansion's statement names its own rows by among them: a target table
// named j stood beside the pairs' subquery aliased j, and SQLite's owners
// CTE named owners__ hid a table of that name. Each table of a has-many
// and a many-to-many — the owners, the related items, the pair table —
// takes each such name in turn, and the list names each owner's related
// items, and expands them, exactly as it does for tables of names no
// statement uses: under a tenant, and across tenants, where each owner's
// items are its own tenant's (filter.RelationScope.RowTenant), the owner p
// of t1 never reaching its t2 child y or its t2 target m. The expanded
// rows read a column the item table computes through its own name.
func expandTablesNamedAsAliases(t *testing.T, engine Engine) {
	// The names include and expansion statements give the rows they
	// compute, on some engine, and SQLite's CTE's in another case, which
	// SQLite takes as the same name.
	aliases := []string{
		"j", "target__", "owner__", "owners__", "quarry__owners", "keys__", "spelling__", "pair__",
		"listed__", "each__", "pairs__", "include__", "quarry__first", "quarry__kept", "Quarry__Owners",
	}
	type tableNames struct{ name, owners, items, pairs string }
	cases := []tableNames{{name: "names no statement uses", owners: "owners", items: "items", pairs: "owner_items"}}
	for _, alias := range aliases {
		cases = append(cases,
			tableNames{name: "items named " + alias, owners: "owners", items: alias, pairs: "owner_items"},
			tableNames{name: "pairs named " + alias, owners: "owners", items: "items", pairs: alias},
			tableNames{name: "owners named " + alias, owners: alias, items: "items", pairs: "owner_items"},
		)
	}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				p, db := b.open(t)
				text := func(name string) sqlColumn {
					c := column[string](name).required()
					return c
				}
				b.load(t, db, sqlTable{name: tt.owners, key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id")}},
					[][]any{{"p", "t1"}, {"q", "t2"}})
				itemColumns := []sqlColumn{text("id"), text("tenant_id"), text("owner_id"), text("name")}
				items := [][]any{{"k", "t1", "p", "kay"}, {"y", "t2", "p", "why"}, {"m", "t2", "q", "em"}}
				var itemOpts []quarry.ResourceOption
				itemOpts = append(itemOpts, quarry.TenantColumn("tenant_id"))
				if b.supports(ComputedColumns) {
					itemOpts = append(itemOpts, quarry.ReadExpr("shout", quarry.SQL("upper("+b.dialect.QuoteIdent(tt.items)+".name)")))
				} else {
					itemColumns = append(itemColumns, text("shout"))
					for i, row := range items {
						items[i] = append(row, map[string]string{"k": "KAY", "y": "WHY", "m": "EM"}[row[0].(string)])
					}
				}
				b.load(t, db, sqlTable{name: tt.items, key: []string{"id"}, columns: itemColumns}, items)
				b.load(t, db, sqlTable{name: tt.pairs, key: []string{"owner_id", "item_id"}, columns: []sqlColumn{text("owner_id"), text("item_id")}},
					[][]any{{"p", "k"}, {"p", "m"}, {"q", "m"}, {"q", "k"}})
				ownersDef := quarry.MustDefine[tenantOwner](tt.owners, quarry.TenantColumn("tenant_id"))
				itemsDef := quarry.MustDefine[tenantItem](tt.items, itemOpts...)
				model := quarry.MustModel(
					quarry.Related(ownersDef, "children", quarry.HasMany(itemsDef, "owner_id", quarry.OnDelete(quarry.Orphan), quarry.Includable(), quarry.Expandable())),
					quarry.Related(ownersDef, "targets", quarry.ManyToMany(itemsDef, quarry.Through(tt.pairs, "owner_id", "item_id"), quarry.Includable(), quarry.Expandable())),
				)
				owners := quarry.Of(quarrytest.BindModel(t, model, p), ownersDef)
				const (
					kay = `"k":{"id":"k","tenant_id":"t1","owner_id":"p","name":"kay","shout":"KAY"}`
					em  = `"m":{"id":"m","tenant_id":"t2","owner_id":"q","name":"em","shout":"EM"}`
				)
				for _, sc := range []struct {
					name  string
					scope quarry.Scope
					keys  map[string][]string
					rows  string
				}{
					{name: "tenant", scope: quarry.Scope{Tenant: "t1"}, keys: map[string][]string{"p": {"k"}}, rows: "{" + kay + "}"},
					{
						name:  "across tenants",
						scope: quarry.Scope{Governance: &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{quarrytest.GovEq("tenant_id", "t1"), quarrytest.GovEq("tenant_id", "t2")}}},
						keys:  map[string][]string{"p": {"k"}, "q": {"m"}},
						rows:  "{" + kay + "," + em + "}",
					},
				} {
					t.Run(sc.name, func(t *testing.T) {
						want := map[string]map[string][]string{"children": sc.keys, "targets": sc.keys}
						included, err := owners.ParseList(url.Values{filter.ParamInclude: {"children,targets"}})
						require.NoError(t, err)
						got := encodedExpansion(t, listPage(t, owners, included, sc.scope))
						assert.Equal(t, want, got.Relations, "included")
						assert.Empty(t, got.Truncated)

						expanded, err := owners.ParseList(url.Values{filter.ParamExpand: {"children,targets"}})
						require.NoError(t, err)
						got = encodedExpansion(t, listPage(t, owners, expanded, sc.scope))
						assert.Equal(t, want, got.Relations, "expanded")
						assert.Empty(t, got.Truncated)
						assertExpanded(t, map[string]string{"children": sc.rows, "targets": sc.rows}, got)
					})
				}
			})
		}
	})
}

// itemMark is a row an item is marked with.
type itemMark struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

// A policy on a relation's target reads the target's own relations within
// an include's or an expansion's statement, so their tables, too, may take
// any name the statement gives its own rows, a CTE's among them. The
// targets' policy admits the items marked x, through a pair table taking
// each such name in turn, and the list includes and expands exactly those
// targets, as it does through a pair table of a name no statement uses.
func expandPolicyTablesNamedAsAliases(t *testing.T, engine Engine) {
	names := []string{
		"item_marks", "j", "target__", "owner__", "quarry__owners", "Quarry__Owners", "keys__", "pair__",
		"listed__", "each__", "pairs__", "include__", "quarry__first", "quarry__kept",
	}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, marked := range names {
			t.Run("marks named "+marked, func(t *testing.T) {
				p, db := b.open(t)
				text := func(name string) sqlColumn {
					c := column[string](name).required()
					return c
				}
				b.load(t, db, sqlTable{name: "owners", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id")}},
					[][]any{{"p", "t1"}})
				b.load(t, db, sqlTable{name: "items", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("owner_id"), text("name"), text("shout")}},
					[][]any{{"k", "t1", "p", "kay", "KAY"}, {"m", "t1", "p", "em", "EM"}})
				b.load(t, db, sqlTable{name: "marks", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"x"}, {"z"}})
				b.load(t, db, sqlTable{name: marked, key: []string{"item_id", "mark_id"}, columns: []sqlColumn{text("item_id"), text("mark_id")}},
					[][]any{{"k", "x"}, {"m", "z"}})
				b.load(t, db, sqlTable{name: "owner_items", key: []string{"owner_id", "item_id"}, columns: []sqlColumn{text("owner_id"), text("item_id")}},
					[][]any{{"p", "k"}, {"p", "m"}})
				ownersDef := quarry.MustDefine[tenantOwner]("owners")
				itemsDef := quarry.MustDefine[tenantItem]("items")
				marksDef := quarry.MustDefine[itemMark]("marks")
				model := quarry.MustModel(
					quarry.Related(ownersDef, "targets", quarry.ManyToMany(itemsDef, quarry.Through("owner_items", "owner_id", "item_id"), quarry.PolicyScoped(), quarry.Includable(), quarry.Expandable())),
					quarry.Related(itemsDef, "marks", quarry.ManyToMany(marksDef, quarry.Through(marked, "item_id", "mark_id"), quarry.Indexed())),
				)
				owners := quarry.Of(quarrytest.BindModel(t, model, p), ownersDef)
				// The policy reads marks' key, which CockroachDB types from its
				// catalog.
				quarrytest.Checked(t, p)
				scope := quarry.Scope{Related: map[string]*filter.PolicyConstraints{
					"items": {Constraints: []*filter.PolicyConstraint{{Field: "marks", Operator: filter.OpEq, Value: "x"}}},
				}}
				want := map[string]map[string][]string{"targets": {"p": {"k"}}}

				included, err := owners.ParseList(url.Values{filter.ParamInclude: {"targets"}})
				require.NoError(t, err)
				got := encodedExpansion(t, listPage(t, owners, included, scope))
				assert.Equal(t, want, got.Relations, "included")

				expanded, err := owners.ParseList(url.Values{filter.ParamExpand: {"targets"}})
				require.NoError(t, err)
				got = encodedExpansion(t, listPage(t, owners, expanded, scope))
				assert.Equal(t, want, got.Relations, "expanded")
				assertExpanded(t, map[string]string{"targets": `{"k":{"id":"k","tenant_id":"t1","owner_id":"p","name":"kay","shout":"KAY"}}`}, got)
			})
		}
	})
}
