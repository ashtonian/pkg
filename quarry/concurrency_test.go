//go:build unit || concurrency

package quarry_test

import (
	"fmt"
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

type registrySnapshotEntity struct {
	ID   string `json:"id"   db:"id"`
	Name string `json:"name" db:"name" quarry:"filter,sort,patch,search" filter_ops:"eq" patch_ops:"replace" enum:"a,b"`
}

type filterBudgetDocument struct {
	ID      string         `json:"id" db:"id" quarry:"filter"`
	Enabled bool           `json:"enabled" db:"enabled" quarry:"filter"`
	Labels  map[string]any `json:"labels" db:"labels" quarry:"filter"`
}

// Registrations under new names run beside snapshots of a registered one,
// and what a snapshot's reader changes stays in the snapshot.
func TestSchemaRegistryConcurrentSnapshots(t *testing.T) {
	r := quarry.NewSchemaRegistry(core.WithSQLTableName("items"))
	quarry.MustRegister[registrySnapshotEntity](r)
	var workers sync.WaitGroup
	for w := range 8 {
		workers.Go(func() {
			for i := range 50 {
				res, err := quarry.New[registrySnapshotEntity](onPostgres, fmt.Sprintf("items_%d_%d", w, i))
				if err == nil {
					err = quarry.RegisterResource(r, res)
				}
				if err != nil {
					t.Error(err)
					return
				}
				response := r.SchemaFor("items")
				response.Filter.Fields["name"].EnumValues[0] = "local"
				response.Filter.Fields["name"].Operators[0] = filter.OpNe
				response.Patch.Paths["/name"].AllowedOps[0] = patch.PatchOpRemove
			}
		})
	}
	workers.Wait()
	got := r.SchemaFor("items")
	if got.Filter.Fields["name"].EnumValues[0] != "a" {
		t.Fatal("request-local metadata escaped into the registry")
	}
}

func TestParseFilterWithCostIsolatesResourceBudget(t *testing.T) {
	resource, err := quarry.New[filterBudgetDocument](onPostgres, "budget_documents")
	require.NoError(t, err)
	const query = `{"enabled":true,"labels":{"$contains":{"role":"worker"}}}`
	_, err = resource.ParseFilter(query)
	require.Error(t, err)
	_, err = resource.ParseFilterWithCost(query, 60)
	require.NoError(t, err)
	_, err = resource.ParseFilter(query)
	require.Error(t, err, "a per-call allowance cannot change public request policy")

	t.Run("public", func(t *testing.T) {
		t.Parallel()
		for range 16 {
			_, err := resource.ParseFilter(query)
			require.Error(t, err)
		}
	})
	t.Run("internal", func(t *testing.T) {
		t.Parallel()
		for range 16 {
			_, err := resource.ParseFilterWithCost(query, 60)
			require.NoError(t, err)
		}
	})
}

// Concurrent builds on two providers, of a target and of an owner whose
// relation filter compiles it, each read their own provider's dialect's
// expressions.
func TestReadExpr_ConcurrentBuilds(t *testing.T) {
	type computedSet struct {
		accounts      *quarry.Resource[quarrytest.ComputedAccount]
		tenants       *quarry.Resource[quarrytest.AccountTenant]
		req, ownerReq *quarry.ListRequest
	}
	sets := make([]computedSet, len(computedDialects()))
	for i, tt := range computedDialects() {
		_, accounts, tenants, _ := quarrytest.NewComputedResources(t, providertest.Compile(tt.dialect))
		req, err := accounts.ParseList(url.Values{
			filter.ParamFilter: {`{"email":{"$ne":""}}`},
			filter.ParamSort:   {"-member_count"},
			filter.ParamFacets: {"member_count"},
		})
		require.NoError(t, err)
		ownerReq, err := tenants.ParseList(url.Values{filter.ParamFilter: {`{"accounts":{"$some":{"email":{"$ne":""},"groups":{"$some":{"size":2}}}}}`}})
		require.NoError(t, err)
		sets[i] = computedSet{accounts: accounts, tenants: tenants, req: req, ownerReq: ownerReq}
	}
	plans := make([]*quarry.ListPlan, 64)
	errs := make([]error, len(plans))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range plans {
		wg.Go(func() {
			<-start
			set := sets[i%2]
			if i%4 < 2 {
				plans[i], errs[i] = set.accounts.BuildList(set.req, quarry.Scope{Tenant: "t1"})
			} else {
				plans[i], errs[i] = set.tenants.BuildList(set.ownerReq, quarry.Scope{Tenant: "t1"})
			}
		})
	}
	close(start)
	wg.Wait()
	for i, plan := range plans {
		require.NoError(t, errs[i])
		tt := computedDialects()[i%2]
		assert.Contains(t, plan.Page.SQL, "("+tt.email+") <> ")
		if i%4 < 2 {
			assert.Contains(t, plan.Page.SQL, "("+tt.groupIDs+`) AS "group_ids"`)
		} else {
			assert.Contains(t, plan.Page.SQL, "("+quarrytest.GroupSizeExpr+") = ")
		}
	}
}

// A model is safe for concurrent use: one model binds, and serves its
// documents, from several goroutines at once.
func TestModel_BindsConcurrently(t *testing.T) {
	tickets := modelTickets()
	parts := modelParts("model_parts")
	model := quarry.MustModel(
		quarry.Related(tickets, "parts", quarry.HasMany(parts, "ticket_id", quarry.Includable())),
		quarry.Related(parts, "ticket", quarry.BelongsTo(tickets, "ticket_id")),
	)
	errs := make([]error, 4)
	docs := make([]*quarry.SchemaResponse, len(errs))
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			docs[i] = model.Schema(parts)
			bound, err := model.Bind(onPostgres)
			if err != nil {
				errs[i] = err
				return
			}
			_, errs[i] = quarry.Of(bound, tickets).ParseList(url.Values{filter.ParamInclude: {"parts"}})
		})
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err)
		assert.Equal(t, docs[0], docs[i])
	}
}
