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

// gadgetScopes are the scopes the gadget fixture (loadGadgets) is read
// under: t1's live rows, t1's with its deleted g3, t1's under a policy that
// admits "two" alone, and a governance reaching t1 and t2.
func gadgetScopes() map[string]quarry.Scope {
	scopes := map[string]quarry.Scope{
		"tenant":          {Tenant: "t1"},
		"include deleted": {Tenant: "t1", IncludeDeleted: true},
		"policy": {Tenant: "t1", Policy: &filter.PolicyConstraints{
			Constraints: []*filter.PolicyConstraint{{Field: "name", Operator: filter.OpEq, Value: "two"}},
		}},
		"governed": {Governance: &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{quarrytest.GovEq("tenant_id", "t1"), quarrytest.GovEq("tenant_id", "t2")}}},
	}
	return scopes
}

// A count is a list's total alone: for every request and scope it equals
// the total a list of the same request carries (listPage holds every
// list's total to it), whatever cursor, sort, page size or include the
// request names, and a nil request counts every row the scope reaches.
func countIsTheListsTotal(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadGadgets(t, b)
		r := quarrytest.Gadgets(t, p)
		want := map[string]map[string]int64{
			"tenant":          {"": 2, `{"name":{"$in":["one","three"]}}`: 1, `{"tags":"red"}`: 1},
			"include deleted": {"": 3, `{"name":{"$in":["one","three"]}}`: 2, `{"tags":"red"}`: 1},
			"policy":          {"": 1, `{"name":{"$in":["one","three"]}}`: 0, `{"tags":"red"}`: 0},
			"governed":        {"": 3, `{"name":{"$in":["one","three"]}}`: 1, `{"tags":"red"}`: 2},
		}
		for name, scope := range gadgetScopes() {
			t.Run(name, func(t *testing.T) {
				all, err := r.Count(t.Context(), nil, scope)
				require.NoError(t, err)
				assert.Equal(t, quarry.RowCount{N: want[name][""]}, all, "a nil request")
				for filterJSON, n := range want[name] {
					q := url.Values{filter.ParamIncludeTotal: {"exact"}, filter.ParamSort: {"-name"}, filter.ParamPageSize: {"1"}}
					if filterJSON != "" {
						q.Set(filter.ParamFilter, filterJSON)
					}
					req, err := r.ParseList(q)
					require.NoError(t, err)
					first := listPage(t, r, req, scope)
					require.NotNil(t, first.PageInfo.TotalCount)
					assert.Equal(t, n, *first.PageInfo.TotalCount, "filter %s", filterJSON)
					if !first.PageInfo.HasNextPage {
						continue
					}
					q.Set(filter.ParamCursor, string(first.PageInfo.EndCursor))
					next, err := r.ParseList(q)
					require.NoError(t, err)
					count, err := r.Count(t.Context(), next, scope)
					require.NoError(t, err)
					assert.Equal(t, quarry.RowCount{N: n}, count, "a cursor counts no fewer rows, filter %s", filterJSON)
				}
			})
		}
		_, err := r.Count(t.Context(), nil, quarry.Scope{})
		require.ErrorIs(t, err, quarry.ErrTenantRequired)
	})
}

// UpTo bounds a count: it reads at most n rows, so a population of n or
// more counts n and a smaller one counts itself, counted exactly whatever
// total the request asks for. Its statement carries the bound, and a bound
// below 1 is refused before anything runs.
func countUpToStopsAtItsBound(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadGadgets(t, b)
		r := quarrytest.Gadgets(t, p)
		scope := quarry.Scope{Tenant: "t1", IncludeDeleted: true}
		estimated, err := r.ParseListInput(quarry.ListInput{IncludeTotal: filter.TotalEstimated})
		require.NoError(t, err)
		for _, tc := range []struct {
			upTo, want int64
		}{{1, 1}, {2, 2}, {3, 3}, {5, 3}} {
			count, err := r.Count(t.Context(), nil, scope, quarry.UpTo(tc.upTo))
			require.NoError(t, err)
			assert.Equal(t, quarry.RowCount{N: tc.want}, count, "up to %d", tc.upTo)
			counted, err := r.Count(t.Context(), estimated, scope, quarry.UpTo(tc.upTo))
			require.NoError(t, err)
			assert.Equal(t, quarry.RowCount{N: tc.want}, counted, "an estimated total up to %d is counted", tc.upTo)
		}
		for _, n := range []int64{0, -1} {
			_, err = r.Count(t.Context(), nil, scope, quarry.UpTo(n))
			require.ErrorContains(t, err, "a count's bound is at least 1")
		}
		if b.engine == Memory {
			_, err = r.BuildCount(nil, scope)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			return
		}
		quarrytest.Checked(t, r.Provider())
		bounded, err := r.BuildCount(estimated, scope, quarry.UpTo(2))
		require.NoError(t, err)
		require.NotNil(t, bounded.Count)
		assert.Contains(t, bounded.Count.SQL, "LIMIT 2", "the bound is the statement's")
		assert.Nil(t, bounded.Estimate, "a bounded count estimates nothing")
		assert.Empty(t, bounded.Page.SQL, "a count reads no page")
		whole, err := r.BuildCount(nil, scope)
		require.NoError(t, err)
		require.NotNil(t, whole.Count)
		assert.NotContains(t, whole.Count.SQL, "LIMIT")
	})
}

// Exists agrees with Get: true exactly where Get finds the row, false
// where Get is ErrNotFound, whether no row has the key or the scope hides
// it, and the errors Get returns for a key its columns cannot hold and a
// scope without its tenant. In a transaction it sees the transaction's own
// writes.
func existsAgreesWithGet(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadGadgets(t, b)
		r := quarrytest.Gadgets(t, p)
		agree := func(t *testing.T, r *quarry.Resource[quarrytest.Gadget], key quarry.Key, s quarry.Scope) bool {
			t.Helper()
			_, getErr := r.Get(t.Context(), nil, key, s)
			if getErr != nil {
				require.ErrorIs(t, getErr, quarry.ErrNotFound)
			}
			found, err := r.Exists(t.Context(), key, s)
			require.NoError(t, err)
			assert.Equal(t, getErr == nil, found, "key %v", key)
			return found
		}
		want := map[string][]string{
			"tenant":          {"g1", "g2"},
			"include deleted": {"g1", "g2", "g3"},
			"policy":          {"g2"},
			"governed":        {"g1", "g2", "h1"},
		}
		for name, scope := range gadgetScopes() {
			t.Run(name, func(t *testing.T) {
				var found []string
				for _, id := range []string{"g1", "g2", "g3", "h1", "nope"} {
					if agree(t, r, quarry.Key{id}, scope) {
						found = append(found, id)
					}
				}
				assert.Equal(t, want[name], found)
			})
		}

		t.Run("refused as a get is", func(t *testing.T) {
			_, err := r.Exists(t.Context(), quarry.Key{"g1", "g2"}, quarry.Scope{Tenant: "t1"})
			require.ErrorIs(t, err, quarry.ErrKeyInvalid)
			_, err = r.Get(t.Context(), nil, quarry.Key{"g1", "g2"}, quarry.Scope{Tenant: "t1"})
			require.ErrorIs(t, err, quarry.ErrKeyInvalid)
			_, err = r.Exists(t.Context(), quarry.Key{"g1"}, quarry.Scope{})
			require.ErrorIs(t, err, quarry.ErrTenantRequired)
		})

		t.Run("in a transaction", func(t *testing.T) {
			tx, err := p.Begin(t.Context())
			require.NoError(t, err)
			defer func() { assert.NoError(t, tx.Rollback(t.Context())) }()
			scoped, err := r.In(tx)
			require.NoError(t, err)
			_, err = scoped.Delete(t.Context(), quarry.ByID("g1"), quarry.Scope{Tenant: "t1"})
			require.NoError(t, err)
			assert.False(t, agree(t, scoped, quarry.Key{"g1"}, quarry.Scope{Tenant: "t1"}), "the transaction's own delete")
			assert.True(t, agree(t, scoped, quarry.Key{"g2"}, quarry.Scope{Tenant: "t1"}))
		})
	})
}
