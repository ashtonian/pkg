//go:build integration

package corpus

import (
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// citextOwner and citextLabel are the rows a relation whose target key is
// citext relates through a junction whose column is plain text.
type citextOwner struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type citextLabel struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

// A citext target key over a junction column of plain text compares as
// PostgreSQL resolves citext = text: as text, byte for byte. The
// junction's "DEF" pairs no row of def, and a write's "ABC" names no row
// of abc where it meets the junction, while a filter on the target's own
// key still compares case-insensitively. CockroachDB compares no CITEXT
// with a STRING (22023), so its dialect reads the CITEXT side as a STRING
// wherever the two meet, and every read and write answers as PostgreSQL's
// does on the same rows.
func relationCitextTargetOverATextJunction(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		if b.engine == Postgres {
			dbtest.Exec(t, db, `CREATE EXTENSION IF NOT EXISTS citext SCHEMA public`)
		}
		text := func(name string) sqlColumn {
			required := column[string](name).required()
			return required
		}
		key := text("id").holding(Postgres, "citext").holding(Cockroach, "CITEXT")
		b.load(t, db, sqlTable{name: "ci_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"o1"}, {"o2"}, {"o3"}})
		b.load(t, db, sqlTable{name: "ci_labels", key: []string{"id"}, columns: []sqlColumn{key}}, [][]any{{"abc"}, {"def"}, {"ghi"}})
		b.load(t, db, sqlTable{name: "ci_owner_labels", key: []string{"owner_id", "label_id"}, columns: []sqlColumn{text("owner_id"), text("label_id")}},
			[][]any{{"o1", "abc"}, {"o1", "DEF"}, {"o2", "ABC"}, {"o2", "ghi"}, {"o3", "xyz"}})
		ownersDef := quarry.MustDefine[citextOwner]("ci_owners")
		labels := quarry.MustDefine[citextLabel]("ci_labels")
		model := quarry.MustModel(quarry.Related(ownersDef, "labels", quarry.ManyToMany(labels, quarry.Through("ci_owner_labels", "owner_id", "label_id"),
			quarry.Indexed(), quarry.Includable(), quarry.Facetable(), quarry.Expandable(), quarry.Writable())))
		bound := quarrytest.BindModel(t, model, p)
		owners := quarry.Of(bound, ownersDef)

		list := func(t *testing.T, values url.Values) *filter.Page[citextOwner] {
			t.Helper()
			values.Set(filter.ParamSort, "id")
			req, err := owners.ParseList(values)
			require.NoError(t, err)
			page := listPage(t, owners, req, quarry.Scope{})
			return page
		}
		selected := func(t *testing.T, doc string) []string {
			t.Helper()
			page := list(t, url.Values{filter.ParamFilter: {doc}})
			ids := quarrytest.ItemIDs(page.Items, func(o citextOwner) string { return o.ID })
			return ids
		}
		pairs := func(t *testing.T) []string {
			t.Helper()
			var out []string
			for _, row := range b.tableRows(t, db, "ci_owner_labels", "owner_id", "label_id") {
				out = append(out, fmt.Sprintf("%v:%v", row[0], row[1]))
			}
			slices.Sort(out)
			return out
		}

		t.Run("filters", func(t *testing.T) {
			assert.Equal(t, []string{"o1"}, selected(t, `{"labels":{"$some":{"id":"ABC"}}}`),
				"the target's key compares case-insensitively, the junction's with it byte for byte")
			assert.Empty(t, selected(t, `{"labels":{"$some":{"id":"def"}}}`), "o1's DEF pairs no row of def")
			assert.Equal(t, []string{"o3"}, selected(t, `{"labels":{"$none":{}}}`))
			assert.Equal(t, []string{"o1"}, selected(t, `{"labels":{"$in":["ABC"]}}`), "a set names abc, which o1's pair alone names")
		})

		// The rows each owner's pairs name where the junction meets the
		// target as text: o1's DEF and o2's ABC name none, nor o3's xyz.
		named := map[string][]string{"o1": {"abc"}, "o2": {"ghi"}}
		t.Run("includes, expansions and facets", func(t *testing.T) {
			got := encodedExpansion(t, list(t, url.Values{filter.ParamInclude: {"labels"}}))
			assert.Equal(t, named, got.Relations["labels"], "the include")
			got = encodedExpansion(t, list(t, url.Values{filter.ParamExpand: {"labels"}}))
			assert.Equal(t, named, got.Relations["labels"], "the expansion")
			assertExpanded(t, map[string]string{"labels": `{"abc":{"id":"abc"},"ghi":{"id":"ghi"}}`}, got)
			field := owners.FilterSchema().Fields["labels"]
			require.NotNil(t, field)
			include := b.includeOf(t, db, field, []core.Key{{"o1"}, {"o2"}, {"o3"}})
			assert.Equal(t, filter.IncludeRows{IDs: named}, include, "the include statement")
			counts := map[string]int64{}
			for _, bucket := range list(t, url.Values{filter.ParamFacets: {"labels"}}).Facets["labels"] {
				counts[bucket.Key] = bucket.Count
			}
			assert.Equal(t, map[string]int64{"abc": 1, "ghi": 1}, counts, "the facet")
		})

		t.Run("membership changes", func(t *testing.T) {
			apply := func(t *testing.T, id, body string) {
				t.Helper()
				parsed, err := owners.ParsePatch([]byte(body))
				require.NoError(t, err, body)
				_, err = owners.Update(t.Context(), parsed, quarry.ByID(id), quarry.Scope{})
				require.NoError(t, err, body)
			}
			// An add finds the row its value names as the target's key
			// compares, case-insensitively, and pairs the row's own key.
			apply(t, "o3", `[{"op":"add","path":"/labels","value":["ABC"]}]`)
			assert.Equal(t, []string{"o1:DEF", "o1:abc", "o2:ABC", "o2:ghi", "o3:abc", "o3:xyz"}, pairs(t), "after the add")
			// A remove deletes the pairs that name a row as text: o2's ABC
			// names none, so it stays.
			apply(t, "o2", `[{"op":"remove","path":"/labels","value":["ABC","ghi"]}]`)
			assert.Equal(t, []string{"o1:DEF", "o1:abc", "o2:ABC", "o3:abc", "o3:xyz"}, pairs(t), "after the remove")
			// A replace removes the pairs naming a row it does not keep, and
			// leaves o1's DEF, which names none.
			apply(t, "o1", `[{"op":"replace","path":"/labels","value":["ghi"]}]`)
			assert.Equal(t, []string{"o1:DEF", "o1:ghi", "o2:ABC", "o3:abc", "o3:xyz"}, pairs(t), "after the replace")
		})
	})
}
