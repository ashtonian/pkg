//go:build integration

package corpus

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

func typedQueryPages(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r := loadGoverned(t, b)
		ctx := t.Context()
		scope := quarry.Scope{Tenant: "A"}
		key := client.NewSortableText[quarrytest.GovDocument]("id")
		q := r.Query().Where(key.Like("a%")).OrderBy(key.Desc()).Take(1)
		first, ok, err := q.First(ctx, scope)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "a2", first.ID)
		type titleOnly struct {
			Title string `json:"title"`
		}
		projected, err := q.Into[titleOnly]().Page(ctx, scope)
		require.NoError(t, err)
		assert.Equal(t, []titleOnly{{"beta"}}, projected.Items)
		assert.True(t, projected.PageInfo.HasNextPage)
		total, err := q.Count(ctx, scope)
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: 2}, total)
		for _, tt := range []struct {
			name string
			size int
		}{{"negative", -1}, {"zero", 0}} {
			t.Run(tt.name, func(t *testing.T) {
				invalid := q.Take(tt.size)
				_, pageErr := invalid.Page(ctx, scope)
				require.Error(t, pageErr)
				_, found, firstErr := invalid.First(ctx, scope)
				require.EqualError(t, firstErr, pageErr.Error())
				assert.False(t, found)
			})
		}
		badOrder := client.NewSortKey[quarrytest.GovDocument]("unknown")
		_, err = q.OrderBy(badOrder.Asc()).Count(ctx, scope)
		require.Error(t, err)
		walk := q.All(ctx, scope)
		for range 2 {
			var ids []string
			for row, readErr := range walk {
				require.NoError(t, readErr)
				ids = append(ids, row.ID)
			}
			assert.Equal(t, []string{"a2", "a1"}, ids)
		}
		_, err = q.Page(ctx, quarry.Scope{})
		require.Error(t, err)
	})
}

func typedQueryRelations(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, _ := loadRelations(t, b)
		r := quarrytest.RelationResources(t, p)
		scope := quarrytest.RelationScopeT1()
		q := r.Devices.Query().Include(client.IncludeField[quarrytest.RelDevice]("tags")).Expand(client.ExpandField[quarrytest.RelDevice]("commands"))
		page, err := q.Page(t.Context(), scope)
		require.NoError(t, err)
		assert.Equal(t, []string{"red"}, page.Relations["tags"]["d1"])
		got := encodedExpansion(t, page)
		assertExpanded(t, map[string]string{"commands": expandCommands}, got)
		buckets, err := q.Facet(t.Context(), scope, client.FacetField[quarrytest.RelDevice, string]("tags"))
		require.NoError(t, err)
		assert.Equal(t, []quarry.Bucket[string]{{Key: "red", Count: 1}}, buckets)
		invalid := q.After("invalid-cursor")
		_, pageErr := invalid.Page(t.Context(), scope)
		require.Error(t, pageErr)
		_, countErr := invalid.Count(t.Context(), scope)
		require.EqualError(t, countErr, pageErr.Error())
		field := client.FacetField[quarrytest.RelDevice, string]("tags")
		_, facetErr := invalid.Facet(t.Context(), scope, field)
		require.EqualError(t, facetErr, pageErr.Error())
	})
}

func typedQueryMatching(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		r := f.items
		ctx := t.Context()
		scope := quarry.Scope{Tenant: "t1"}
		id := client.NewText[createdItem]("id")
		base := r.Query()
		q := base.Where(id.Eq("i0"))
		body := struct {
			Name client.Nullable[string] `json:"name,omitzero"`
		}{client.Set("changed")}
		result, err := r.Update(ctx, quarry.Merge(body), quarry.Matching(q), scope)
		require.NoError(t, err)
		require.Len(t, result.Changed, 1)
		assert.Equal(t, "changed", result.Changed[0].Name)
		_, err = r.Delete(ctx, quarry.Matching(q.Take(1)), scope)
		require.Error(t, err)
		_, err = r.Delete(ctx, quarry.Matching(base), scope)
		require.ErrorIs(t, err, quarry.ErrNoTarget)
		deleted, err := r.Delete(ctx, quarry.Matching(q), scope)
		require.NoError(t, err)
		require.Len(t, deleted.Deleted, 1)
		restored, err := r.Restore(ctx, quarry.Matching(q), scope)
		require.NoError(t, err)
		require.Len(t, restored.Changed, 1)
	})
}

type queryEvent struct {
	ID      string    `json:"id" db:"id" quarry:"filter,sort"`
	Created time.Time `json:"created" db:"created" quarry:"filter"`
	Expires time.Time `json:"expires" db:"expires" quarry:"filter"`
}

func typedQueryWalkClock(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		at := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
		created := at.Add(-30 * time.Minute)
		expires := at.Add(30 * time.Minute)
		table := sqlTable{name: "query_events", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id"), column[time.Time]("created"), column[time.Time]("expires"),
		}}
		b.load(t, db, table, [][]any{{"a", created, expires}, {"b", created, expires}, {"c", created, expires}})
		now := at
		def := quarry.MustDefine[queryEvent]("query_events")
		clock := quarry.WithClock(func() time.Time { return now })
		r, err := def.Bind(p, clock)
		require.NoError(t, err)
		field := client.NewTime[queryEvent]("created")
		q := r.Query().Where(field.Gte(client.Ago(time.Hour))).Take(1)
		policy := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: "expires", Operator: filter.OpGt, Value: "now"}}}
		for _, tt := range []struct {
			name  string
			scope quarry.Scope
			want  []string
		}{{"fixed operands", quarry.Scope{}, []string{"a", "b", "c"}}, {"expiring access", quarry.Scope{Policy: policy}, []string{"a"}}} {
			t.Run(tt.name, func(t *testing.T) {
				now = at
				walk := q.All(t.Context(), tt.scope)
				var got []string
				for row, readErr := range walk {
					require.NoError(t, readErr)
					got = append(got, row.ID)
					now = at.Add(time.Hour)
				}
				assert.Equal(t, tt.want, got)
				for _, readErr := range walk {
					require.NoError(t, readErr)
					t.Fatal("new iteration matched a row outside its time window")
				}
			})
		}
	})
}
