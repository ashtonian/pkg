//go:build integration

package corpus

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A resource's TotalsUpTo bounds the count behind every total a request
// asks for: an exact total, and the count an estimated one runs in the
// estimate's place, read at most n rows, in a list, a list for its total
// alone, Count of the request and Query's Count, and the count's statement
// carries the bound. A count that stops at the bound reports it as at
// least that many (page_info.total_count_at_least, RowCount.AtLeast); one
// that reads its whole population below the bound does not, and the list
// route sends the flag alike on a page, a masked page (ListPartial) and a
// total alone (page_size=0), leaving it out below the bound. Count of no
// request, and Count under UpTo, are the server's own and read past it.
// EstimatedTotalsOnly refuses an exact total with E2067 on include_total,
// Query's Count included, and answers an estimated one.
func totalsBoundedByTheResource(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadGadgets(t, b)
		// The scope reaches g1, g2 and the deleted g3.
		scope := quarry.Scope{Tenant: "t1", IncludeDeleted: true}
		// Every estimate is counted, so PostgreSQL counts an estimated
		// total as every other provider does.
		counted := quarry.ExactBelow(math.MaxInt64)
		gadgets := func(t *testing.T, opts ...quarry.Option) *quarry.Resource[quarrytest.Gadget] {
			t.Helper()
			declared := append([]quarry.Option{quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at")}, opts...)
			r, err := quarry.New[quarrytest.Gadget](p, "gadgets", declared...)
			require.NoError(t, err)
			return r
		}
		// totalOf is the total of a list of q, which Count of its request
		// is too.
		totalOf := func(t *testing.T, r *quarry.Resource[quarrytest.Gadget], q url.Values) quarry.RowCount {
			t.Helper()
			req, err := r.ParseList(q)
			require.NoError(t, err)
			page, err := r.List(t.Context(), req, scope, counted)
			require.NoError(t, err)
			require.NotNil(t, page.PageInfo.TotalCount)
			assert.False(t, page.PageInfo.TotalCountEstimated)
			total := quarry.RowCount{N: *page.PageInfo.TotalCount, AtLeast: page.PageInfo.TotalCountAtLeast}
			count, err := r.Count(t.Context(), req, scope, counted)
			require.NoError(t, err)
			assert.Equal(t, total, count, "Count of the list's request is its total")
			return total
		}

		for _, tc := range []struct{ upTo, want int64 }{{1, 1}, {2, 2}, {3, 3}, {5, 3}} {
			t.Run(fmt.Sprintf("up to %d", tc.upTo), func(t *testing.T) {
				r := gadgets(t, quarry.TotalsUpTo(tc.upTo))
				// Three rows read three under a bound of 3 or more, at least
				// as many as the bound under a smaller one.
				want := quarry.RowCount{N: tc.want, AtLeast: tc.want == tc.upTo}
				for _, total := range []filter.Total{filter.TotalExact, filter.TotalEstimated} {
					q := url.Values{filter.ParamIncludeTotal: {string(total)}}
					assert.Equal(t, want, totalOf(t, r, q), "a list's %s total", total)
					q.Set(filter.ParamPageSize, "0")
					assert.Equal(t, want, totalOf(t, r, q), "a list's %s total alone", total)
				}
				queried, err := r.Query().Count(t.Context(), scope)
				require.NoError(t, err)
				assert.Equal(t, want, queried, "Query's count is a request's")

				all, err := r.Count(t.Context(), nil, scope)
				require.NoError(t, err)
				assert.Equal(t, quarry.RowCount{N: 3}, all, "a count of no request is the server's own")
				req, err := r.ParseList(url.Values{filter.ParamIncludeTotal: {string(filter.TotalExact)}})
				require.NoError(t, err)
				own, err := r.Count(t.Context(), req, scope, quarry.UpTo(4))
				require.NoError(t, err)
				assert.Equal(t, quarry.RowCount{N: 3}, own, "UpTo replaces the resource's bound")
			})
		}

		t.Run("the list route", func(t *testing.T) {
			for _, tc := range []struct {
				upTo int64
				// want are the page_info members a total sends.
				want map[string]any
			}{
				{upTo: 2, want: map[string]any{"total_count": float64(2), "total_count_at_least": true}},
				{upTo: 5, want: map[string]any{"total_count": float64(3)}},
			} {
				r := gadgets(t, quarry.TotalsUpTo(tc.upTo))
				routes, err := exchange.Routes(r, func(context.Context, exchange.Request) (quarry.Scope, error) {
					return scope, nil
				})
				require.NoError(t, err)
				for _, sent := range []struct {
					name  string
					query url.Values
				}{
					{name: "a page", query: url.Values{filter.ParamPageSize: {"1"}}},
					{name: "a masked page", query: url.Values{filter.ParamPageSize: {"1"}, filter.ParamFields: {"name"}}},
					{name: "a total alone", query: url.Values{filter.ParamPageSize: {"0"}}},
				} {
					sent.query.Set(filter.ParamIncludeTotal, string(filter.TotalExact))
					res := serveRoute(t, routes, "", exchange.Request{Method: http.MethodGet, Query: sent.query})
					require.Equal(t, http.StatusOK, res.Status, "%s up to %d", sent.name, tc.upTo)
					body, err := json.Marshal(res.Body)
					require.NoError(t, err)
					var page struct {
						PageInfo map[string]any `json:"page_info"`
					}
					require.NoError(t, json.Unmarshal(body, &page))
					// Only the total's members: the cursors are the page's.
					maps.DeleteFunc(page.PageInfo, func(member string, _ any) bool {
						other := !strings.HasPrefix(member, "total_count")
						return other
					})
					assert.Equal(t, tc.want, page.PageInfo, "%s up to %d", sent.name, tc.upTo)
				}
			}
		})

		t.Run("the count's statement", func(t *testing.T) {
			r := gadgets(t, quarry.TotalsUpTo(2))
			for _, total := range []filter.Total{filter.TotalExact, filter.TotalEstimated} {
				req, err := r.ParseList(url.Values{filter.ParamIncludeTotal: {string(total)}})
				require.NoError(t, err)
				plan, err := r.BuildList(req, scope)
				require.NoError(t, err)
				require.NotNil(t, plan.Count)
				assert.Contains(t, plan.Count.SQL, "LIMIT 2", "a %s total's count", total)
				if plan.Estimate != nil {
					assert.NotContains(t, plan.Estimate.SQL, "LIMIT", "the estimate plans the whole population")
				}
			}
			whole, err := r.BuildCount(nil, scope)
			require.NoError(t, err)
			require.NotNil(t, whole.Count)
			assert.NotContains(t, whole.Count.SQL, "LIMIT", "a count of no request reads every row")
		})

		t.Run("estimated alone", func(t *testing.T) {
			r := gadgets(t, quarry.EstimatedTotalsOnly())
			refusals := map[string]error{}
			_, refusals["a list"] = r.ParseList(url.Values{filter.ParamIncludeTotal: {string(filter.TotalExact)}})
			_, refusals["a total alone"] = r.ParseList(url.Values{filter.ParamIncludeTotal: {string(filter.TotalExact)}, filter.ParamPageSize: {"0"}})
			_, refusals["Query's count"] = r.Query().Count(t.Context(), scope)
			for name, err := range refusals {
				var pe *core.Error
				require.ErrorAs(t, err, &pe, name)
				assert.Equal(t, filter.ECodeInvalidListParam.String(), pe.Code, name)
				assert.Equal(t, filter.ParamIncludeTotal, pe.Details[core.DetailParameter], name)
			}
			assert.Equal(t, quarry.RowCount{N: 3}, totalOf(t, r, url.Values{filter.ParamIncludeTotal: {string(filter.TotalEstimated)}}))
			all, err := r.Count(t.Context(), nil, scope)
			require.NoError(t, err)
			assert.Equal(t, quarry.RowCount{N: 3}, all, "a count of no request is the server's own")
		})
	})
}
