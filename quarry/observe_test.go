//go:build unit

package quarry_test

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// TestDescribe holds each plan's description to its stages, in the order
// the providers run them, each with one parameter type for each value its
// statement binds and never the value: the description's JSON carries
// none of the request's values, the tenant's included.
func TestDescribe(t *testing.T) {
	const tenant, name = "tenant-4219", "needle-7731"
	secrets := []string{tenant, name, "8812", "5531", "77001", "77002"}
	scope := quarry.Scope{Tenant: tenant}
	redacted := func(t *testing.T, d quarry.PlanDescription) {
		t.Helper()
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		for _, secret := range secrets {
			assert.NotContains(t, string(raw), secret)
		}
	}
	type stage struct {
		name string
		args []any
	}
	// stages holds d's stages to want's names, as their failures name them,
	// each with a parameter type for each of its arguments.
	stages := func(t *testing.T, d quarry.PlanDescription, want []stage) {
		t.Helper()
		require.Len(t, d.Stages, len(want))
		for i, w := range want {
			assert.Equal(t, w.name, d.Stages[i].Statement())
			assert.Len(t, d.Stages[i].Params, len(w.args), "stage %q", w.name)
		}
	}
	for _, tt := range computedDialects() {
		t.Run(tt.dialect.Name(), func(t *testing.T) {
			_, accounts, _, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))

			t.Run("list", func(t *testing.T) {
				req, err := accounts.ParseList(url.Values{
					filter.ParamFilter:       {`{"name":{"$eq":"` + name + `"}}`},
					filter.ParamSort:         {"-member_count"},
					filter.ParamFacets:       {"member_count"},
					filter.ParamIncludeTotal: {"exact"},
					filter.ParamInclude:      {"groups"},
				})
				require.NoError(t, err)
				plan, err := accounts.BuildList(req, scope)
				require.NoError(t, err)
				d := plan.Describe()
				assert.Equal(t, quarry.OperationList, d.Operation)
				assert.Equal(t, "accounts", d.Table)
				stages(t, d, []stage{{"page", plan.Page.Args}, {"count", plan.Count.Args}, {"facets", plan.Facets.Args}, {"include groups", nil}})
				assert.Equal(t, quarry.StageDescription{Name: quarry.StageInclude, Relation: "groups"}, d.Stages[3], "an include's relation is its own field")
				assert.Contains(t, d.Stages[0].Params, "string", "the tenant and the name bind as strings")
				redacted(t, d)
			})

			// PostgreSQL estimates, ahead of the count it runs below the
			// threshold; SQLite counts an estimated total.
			t.Run("estimated list", func(t *testing.T) {
				req, err := accounts.ParseList(url.Values{
					filter.ParamFilter:       {`{"name":{"$eq":"` + name + `"}}`},
					filter.ParamIncludeTotal: {"estimated"},
				})
				require.NoError(t, err)
				plan, err := accounts.BuildList(req, scope)
				require.NoError(t, err)
				assert.Equal(t, int64(quarry.DefaultEstimateThreshold), plan.EstimateThreshold)
				d := plan.Describe()
				dialect := tt.dialect.Name()
				if dialect != "postgres" {
					assert.Nil(t, plan.Estimate)
					stages(t, d, []stage{{"page", plan.Page.Args}, {"count", plan.Count.Args}})
					return
				}
				require.NotNil(t, plan.Estimate)
				assert.Equal(t, plan.Count.Args, plan.Estimate.Args, "the estimate plans the count's rows")
				stages(t, d, []stage{{"page", plan.Page.Args}, {"estimate", plan.Estimate.Args}, {"count", plan.Count.Args}})
				redacted(t, d)
			})

			t.Run("update", func(t *testing.T) {
				p, err := accounts.ParseMergePatch([]byte(`{"name":"` + name + `","groups":[8812,5531]}`))
				require.NoError(t, err)
				// A guarded update reads its targets first, which locks them;
				// an unguarded one of several rows locks them in key order on
				// PostgreSQL, and SQLite's write transaction holds them all.
				guarded, err := accounts.BuildUpdate(p, quarry.ByIDs(77001, 77002), scope, quarry.SkipUnchanged())
				require.NoError(t, err)
				require.NotNil(t, guarded.Current)
				unguarded, err := accounts.BuildUpdate(p, quarry.ByIDs(77001, 77002), scope)
				require.NoError(t, err)
				// The owner is compiled once the rows the first statement
				// locked are known, and relations and reread once the
				// owner's are; a plan without a first statement compiles
				// its owner as built.
				rest := func(plan *quarry.UpdatePlan) []stage {
					var params []any
					if plan.Current == nil && plan.Lock == nil {
						params = ownerOf(t, plan).Args
					}
					want := []stage{{"owner", params}, {"relations", nil}, {"reread", nil}}
					return want
				}
				var lock []stage
				dialect := tt.dialect.Name()
				if dialect == "postgres" {
					require.NotNil(t, unguarded.Lock)
					lock = []stage{{"lock", unguarded.Lock.Args}}
				} else {
					assert.Nil(t, unguarded.Lock)
				}
				for _, tc := range []struct {
					plan *quarry.UpdatePlan
					want []stage
				}{
					{guarded, append([]stage{{"current", guarded.Current.Args}}, rest(guarded)...)},
					{unguarded, append(lock, rest(unguarded)...)},
				} {
					d := tc.plan.Describe()
					assert.Equal(t, quarry.OperationUpdate, d.Operation)
					assert.Equal(t, "accounts", d.Table)
					stages(t, d, tc.want)
					redacted(t, d)
				}
			})

			t.Run("create", func(t *testing.T) {
				rows, err := accounts.ParseCreateBatch([]byte(`[{"id":77003,"name":"` + name + `","groups":[8812,5531]},{"id":77004,"name":"` + name + `"}]`))
				require.NoError(t, err)
				plan, err := accounts.BuildCreate(t.Context(), rows, scope)
				require.NoError(t, err)
				require.Len(t, plan.Inserts, 1)
				assert.Equal(t, 2, plan.Inserts[0].Rows)
				d := plan.Describe()
				assert.Equal(t, quarry.OperationCreate, d.Operation)
				assert.Equal(t, "accounts", d.Table)
				// The pairs and the reread are compiled once the inserted
				// rows' keys are known.
				stages(t, d, []stage{{"insert", plan.Inserts[0].Args}, {"relations", nil}, {"reread", nil}})
				redacted(t, d)

				owners := []quarry.Key{{77003}, {77004}}
				relations, err := plan.Relations(owners)
				require.NoError(t, err)
				assert.Len(t, relations, 1, "one statement of every row's pairs")
				reread, err := plan.Reread(owners)
				require.NoError(t, err)
				assert.NotNil(t, reread, "the computed columns read the pairs")

				plain, err := accounts.ParseCreate([]byte(`{"id":77005,"name":"` + name + `"}`))
				require.NoError(t, err)
				unpaired, err := accounts.BuildCreate(t.Context(), []*quarry.CreateRequest{plain}, scope)
				require.NoError(t, err)
				stages(t, unpaired.Describe(), []stage{{"insert", unpaired.Inserts[0].Args}})
			})

			t.Run("update batch", func(t *testing.T) {
				p, err := accounts.ParseMergePatch([]byte(`{"name":"` + name + `"}`))
				require.NoError(t, err)
				rows := []quarry.RowUpdate{{Key: quarry.Key{77001}, Patch: p}, {Key: quarry.Key{77002}, Patch: p}}
				plan, err := accounts.BuildUpdateBatch(rows, scope)
				require.NoError(t, err)
				d := plan.Describe()
				assert.Equal(t, quarry.OperationUpdateBatch, d.Operation)
				assert.Equal(t, "accounts", d.Table)
				require.Len(t, plan.Chunks, 1)
				require.NotNil(t, plan.Chunks[0].Owner)
				stages(t, d, []stage{{"current", plan.Chunks[0].Current.Args}, {"owner", plan.Chunks[0].Owner.Args}})
				redacted(t, d)
			})
		})
	}
}
