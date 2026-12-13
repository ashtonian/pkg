//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

func readExpr(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		if !b.supports(ComputedColumns) {
			requireComputedRefused(t, b)
			return
		}
		runReadExpr(t, b)
	})
}

// requireComputedRefused holds the Memory engine to its refusal of
// computed columns: it evaluates no SQL expression, so each resource that
// reads one (ReadExpr) is refused as it is built, with the typed
// capability error.
func requireComputedRefused(t *testing.T, b sqlBackend) {
	t.Helper()
	p, _ := b.open(t)
	_, groups := quarry.New[quarrytest.AccessGroup](p, "access_groups", quarry.TenantColumn("tenant_id"), quarry.ReadExpr("size", quarry.SQL(quarrytest.GroupSizeExpr)))
	_, accounts := quarry.New[quarrytest.ComputedAccount](p, "accounts", quarry.TenantColumn("tenant_id"), quarry.ReadExpr("member_count", quarry.SQL(quarrytest.MemberCountExpr)))
	for _, err := range []error{groups, accounts} {
		require.ErrorIs(t, err, quarry.ErrUnsupported)
		unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, "computed columns", unsupported.Capability)
	}
}

// runReadExpr serves the computed resources on b: SQLite and PostgreSQL
// read them through their own expressions.
func runReadExpr(t *testing.T, b sqlBackend) {
	provider, db := b.open(t)
	accessGroups, computedAccounts, accountTenants, accountMemberships := quarrytest.NewComputedResources(t, provider)
	page := func(t *testing.T, req *quarry.ListRequest) *filter.Page[quarrytest.ComputedAccount] {
		page := listPage(t, computedAccounts, req, quarry.Scope{Tenant: "t1"})
		return page
	}
	dbtest.Exec(t, db, quarrytest.ComputedAccountFixture()...)
	list := func(t *testing.T, q url.Values) []int {
		t.Helper()
		req, err := computedAccounts.ParseList(q)
		require.NoError(t, err)
		itemIDs := quarrytest.ItemIDs(page(t, req).Items, computedAccountID)
		return itemIDs
	}

	t.Run("a page scans every computed column", func(t *testing.T) {
		req, err := computedAccounts.ParseList(url.Values{filter.ParamFilter: {`{"id":{"$in":[1,2]}}`}})
		require.NoError(t, err)
		items := page(t, req).Items
		require.Len(t, items, 2)
		assert.Equal(t, quarrytest.ComputedAccount{ID: 1, TenantID: "t1", Name: "a", Email: "a@example.com", MemberCount: 2, GroupIDs: []int64{10, 20}, Contact: "a@example.com"}, items[0])
		assert.Equal(t, quarrytest.ComputedAccount{ID: 2, TenantID: "t1", Name: "b", Email: "", MemberCount: 1, GroupIDs: []int64{20}, Contact: "b"}, items[1])
	})

	t.Run("a policy compares a computed column requests cannot filter by", func(t *testing.T) {
		contact := func(value string) *filter.PolicyConstraints {
			contact := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: "contact", Operator: filter.OpEq, Value: value}}}
			return contact
		}
		assert.Equal(t, []string{"2"}, keysOf(t, db, computedAccounts, `{}`, quarry.Scope{Tenant: "t1", Policy: contact("b")}), "the name stands in for the NULL email")
		assert.Equal(t, []string{"t1"}, keysOf(t, db, accountTenants, `{"shared_accounts":{"$some":{}}}`, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"accounts": contact("b")}}), "the target's policy")
		assert.Equal(t, []string{"t2"}, keysOf(t, db, accountTenants, `{"shared_accounts":{"$some":{}}}`, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"accounts": contact("f@example.com")}}))
	})

	t.Run("relations filter by their targets' computed columns", func(t *testing.T) {
		t1 := quarry.Scope{Tenant: "t1"}
		related := func(policy *filter.PolicyConstraint) quarry.Scope {
			related := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{"accounts": {Constraints: []*filter.PolicyConstraint{policy}}}}
			return related
		}
		tests := []struct {
			name string
			ids  []string
			want []string
		}{
			{"has-many", keysOf(t, db, accountTenants, `{"accounts":{"$some":{"email":""}}}`, t1), []string{"t1"}},
			{"has-many, held to the tenant", keysOf(t, db, accountTenants, `{"accounts":{"$some":{"member_count":{"$gte":3}}}}`, t1), nil},
			{"many-to-many", keysOf(t, db, accessGroups, `{"accounts":{"$some":{"email":""}}}`, t1), []string{"20"}},
			{"many-to-many by count", keysOf(t, db, accessGroups, `{"accounts":{"$some":{"member_count":1}}}`, t1), []string{"20"}},
			{"belongs-to", keysOf(t, db, accountMemberships, `{"account":{"$is":{"member_count":2}}}`, t1), []string{"1", "2", "4", "5"}},
			{"has-many, then many-to-many", keysOf(t, db, accountTenants, `{"accounts":{"$some":{"groups":{"$some":{"size":2}}}}}`, t1), []string{"t1"}},
			{"has-many, then many-to-many, none", keysOf(t, db, accountTenants, `{"accounts":{"$some":{"groups":{"$some":{"size":3}}}}}`, t1), nil},
			{"belongs-to, then many-to-many", keysOf(t, db, accountMemberships, `{"account":{"$is":{"groups":{"$some":{"size":2}}}}}`, t1), []string{"1", "2", "3"}},
			{"the target's policy", keysOf(t, db, accountTenants, `{"shared_accounts":{"$some":{}}}`, related(&filter.PolicyConstraint{Field: "member_count", Operator: filter.OpGte, Value: 3})), []string{"t2"}},
			{"the target's policy, both", keysOf(t, db, accountTenants, `{"shared_accounts":{"$some":{}}}`, related(&filter.PolicyConstraint{Field: "member_count", Operator: filter.OpGte, Value: 2})), []string{"t1", "t2"}},
		}
		for _, tt := range tests {
			assert.Equal(t, tt.want, tt.ids, tt.name)
		}
	})

	t.Run("a keyset walk sorted by a computed column visits every row once", func(t *testing.T) {
		all, err := computedAccounts.ParseList(url.Values{filter.ParamSort: {"-member_count"}, filter.ParamPageSize: {"10"}})
		require.NoError(t, err)
		var want, counts []int
		for _, item := range page(t, all).Items {
			want = append(want, item.ID)
			counts = append(counts, item.MemberCount)
		}
		require.Equal(t, []int{2, 2, 1, 1, 0}, counts, "one page holds t1's accounts by count, ties and all")

		var got []int
		cursor := ""
		for range 10 {
			q := url.Values{filter.ParamSort: {"-member_count"}}
			if cursor != "" {
				q.Set(filter.ParamCursor, cursor)
			}
			req, err := computedAccounts.ParseList(q)
			require.NoError(t, err)
			p := page(t, req)
			got = append(got, quarrytest.ItemIDs(p.Items, computedAccountID)...)
			if !p.PageInfo.HasNextPage {
				break
			}
			cursor = string(p.PageInfo.EndCursor)
		}
		assert.Equal(t, want, got, "two rows a page, in the one page's order")
	})

	t.Run("a masked list reads a computed sort column through its expression", func(t *testing.T) {
		q := url.Values{filter.ParamSort: {"-member_count"}, filter.ParamFields: {"name"}}
		var walked []int
		for range 10 {
			req, err := computedAccounts.ParseList(q)
			require.NoError(t, err)
			whole := page(t, req)
			partial, err := computedAccounts.ListPartial(t.Context(), req, quarry.Scope{Tenant: "t1"})
			require.NoError(t, err)
			assert.Equal(t, whole.PageInfo, partial.PageInfo)
			require.Len(t, partial.Items, len(whole.Items))
			for i, item := range partial.Items {
				w := whole.Items[i]
				assert.Equal(t, quarrytest.ComputedAccount{ID: w.ID, Name: w.Name, MemberCount: w.MemberCount}, item.Item,
					"the key, the mask's name and the sort's computed count, and none of the other computed columns")
				assert.False(t, item.Has("member_count"))
				walked = append(walked, item.Item.ID)
			}
			if !partial.PageInfo.HasNextPage {
				break
			}
			q.Set(filter.ParamCursor, string(partial.PageInfo.EndCursor))
		}
		all, err := computedAccounts.ParseList(url.Values{filter.ParamSort: {"-member_count"}, filter.ParamPageSize: {"10"}})
		require.NoError(t, err)
		assert.Equal(t, quarrytest.ItemIDs(page(t, all).Items, computedAccountID), walked)
	})

	t.Run("filters and counts compare the computed value", func(t *testing.T) {
		req, err := computedAccounts.ParseList(url.Values{
			filter.ParamFilter:       {`{"member_count":{"$gte":2}}`},
			filter.ParamIncludeTotal: {"exact"},
			filter.ParamPageSize:     {"10"},
		})
		require.NoError(t, err)
		listed := page(t, req)
		assert.Equal(t, []int{1, 3}, quarrytest.ItemIDs(listed.Items, computedAccountID), "t2's account 6 has more, but is not t1's")
		require.NotNil(t, listed.PageInfo.TotalCount)
		assert.Equal(t, int64(2), *listed.PageInfo.TotalCount)

		assert.Equal(t, []int{2}, list(t, url.Values{filter.ParamFilter: {`{"email":""}`}}), "the NULL email compares as the dialect's expression reads it")
	})

	t.Run("search and sorts read the dialect's expression", func(t *testing.T) {
		assert.Equal(t, []int{5}, list(t, url.Values{filter.ParamSearch: {"e@example.com"}}))
		assert.Equal(t, []int{2, 1, 3, 4, 5}, list(t, url.Values{filter.ParamSort: {"email"}, filter.ParamPageSize: {"10"}}), "the NULL email sorts as the empty string")
	})

	t.Run("an update returns the computed columns", func(t *testing.T) {
		p, err := computedAccounts.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		plan, err := computedAccounts.BuildUpdate(p, quarry.ByID(3), quarry.Scope{Tenant: "t1"})
		require.NoError(t, err)
		owner := unlockedOwner(t, plan)
		rows := dbtest.QueryRows[[]any](t, db, owner.SQL, owner.Args...)
		require.Len(t, rows, 1)
		assert.Equal(t, "renamed", fmt.Sprint(rows[0][2]))
		assert.Equal(t, int64(2), computedInt(t, rows[0][4]), "member_count")
	})

	t.Run("an update reads computed columns after its relation changes", func(t *testing.T) {
		update := func(t *testing.T, body string, target quarry.Target, opts ...quarry.UpdateOption) quarry.UpdateResult[quarrytest.ComputedAccount] {
			t.Helper()
			p, err := computedAccounts.ParseMergePatch([]byte(body))
			require.NoError(t, err)
			res, err := applyUpdate(t, computedAccounts, false, p, target, quarry.Scope{Tenant: "t1"}, opts...)
			require.NoError(t, err)
			return res
		}
		res := update(t, `{"groups":[30]}`, quarry.ByID(1))
		assert.Empty(t, res.Unchanged)
		require.Len(t, res.Changed, 1, "its memberships moved")
		assert.Equal(t, []int64{30}, res.Changed[0].GroupIDs, "the pairs the patch left, not the ones Owner read")
		assert.Equal(t, int64(3), res.RelationRows, "10 and 20 removed, 30 added")

		res = update(t, `{"name":"a","groups":[20]}`, quarry.ByIDs(1, 4), quarry.SkipUnchanged())
		assert.Empty(t, res.Unchanged)
		assert.ElementsMatch(t, []int{1, 4}, quarrytest.ItemIDs(res.Changed, computedAccountID), "a's memberships moved, though it is already a; d is renamed")
		for _, row := range res.Changed {
			assert.Equal(t, []int64{20}, row.GroupIDs, "account %d", row.ID)
		}

		res = update(t, `{"name":"a","groups":[20]}`, quarry.ByIDs(1, 4), quarry.SkipUnchanged())
		assert.Empty(t, res.Changed, "neither a column nor a membership moves")
		assert.ElementsMatch(t, []int{1, 4}, quarrytest.ItemIDs(res.Unchanged, computedAccountID))
		assert.Zero(t, res.RelationRows)
		for _, row := range res.Unchanged {
			assert.Equal(t, []int64{20}, row.GroupIDs, "account %d", row.ID)
		}
	})
}

func computedAccountID(a quarrytest.ComputedAccount) int { return a.ID }

// keysOf runs the page r builds for filterJSON on db and returns its rows'
// keys.
func keysOf[T any](t *testing.T, db *sql.DB, r *quarry.Resource[T], filterJSON string, scope quarry.Scope) []string {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamFilter: {filterJSON}})
	require.NoError(t, err)
	quarrytest.Checked(t, r.Provider())
	plan, err := r.BuildList(req, scope)
	require.NoError(t, err)
	key := slices.Index(r.ColumnNames(), r.PrimaryKeyColumns()[0])
	var out []string
	for _, row := range dbtest.QueryRows[[]any](t, db, plan.Page.SQL, plan.Page.Args...) {
		out = append(out, fmt.Sprint(row[key]))
	}
	return out
}

// The relation's includes and facets compile its target's policy for the
// owner's dialect too. They read the target under an alias, so a policy on
// a computed column fails the build instead of reading a stored column the
// table lacks.
func readExprRelationIncludesCompileTheTargetsPolicy(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		if !b.supports(ComputedColumns) {
			requireComputedRefused(t, b)
			return
		}
		scope := quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
			"accounts": {Constraints: []*filter.PolicyConstraint{{Field: "member_count", Operator: filter.OpGte, Value: 1}}},
		}}
		provider, db := b.open(t)
		dbtest.Exec(t, db, quarrytest.ComputedAccountFixture()...)
		_, _, tenants, _ := quarrytest.NewComputedResources(t, provider)
		req, err := tenants.ParseList(url.Values{filter.ParamInclude: {"shared_accounts"}})
		require.NoError(t, err)
		quarrytest.Checked(t, provider)
		plan, err := tenants.BuildList(req, scope)
		require.NoError(t, err)
		_, err = tenants.IncludeQueries(plan, []quarry.Key{{"t1"}})
		require.ErrorContains(t, err, "field member_count is not a column of accounts and cannot be filtered through a relation")

		// A membership change holds its pairs to the targets the same policy
		// admits, once the owner statement has returned the group, and so
		// writes nothing.
		defs := quarrytest.NewComputedDefinitions(quarrytest.GroupIDsExpr)
		model := quarry.MustModel(quarry.Related(defs.Groups, "accounts", quarry.ManyToMany(defs.Accounts, quarry.Through("account_groups", "group_id", "account_id"), quarry.Writable(), quarry.PolicyScoped())))
		bound := quarrytest.BindModel(t, model, provider)
		groups := quarry.Of(bound, defs.Groups)
		p, err := groups.ParseMergePatch([]byte(`{"accounts":[1]}`))
		require.NoError(t, err)
		_, err = groups.Update(t.Context(), p, quarry.ByID(20), scope)
		require.ErrorContains(t, err, "field member_count is not a column of accounts and cannot be filtered through a relation")
		assert.Equal(t, []string{"1:10", "1:20", "2:20", "3:30"}, dbtest.QueryRows[string](t, db, `SELECT account_id || ':' || group_id FROM account_groups ORDER BY 1`))
	})
}

// An update reads its owners again only when its relation statements may
// have changed what a computed column reads: after them, in its
// transaction, held to the update's tenant. The update runs in the
// application's transaction, whose statements every engine reports.
func readExprUpdateRereadsAfterRelationChanges(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		if !b.supports(ComputedColumns) {
			requireComputedRefused(t, b)
			return
		}
		provider, db := b.open(t)
		dbtest.Exec(t, db, quarrytest.ComputedAccountFixture()...)
		_, accounts, _, _ := quarrytest.NewComputedResources(t, provider)
		scope := quarry.Scope{Tenant: "t1"}
		var statements []string
		record := func(_ context.Context, query string) {
			if !strings.Contains(query, "SAVEPOINT") {
				statements = append(statements, query)
			}
		}
		reread := "SELECT " + strings.Join(accounts.Columns(), ", ") + ` FROM "accounts" WHERE `
		update := func(t *testing.T, body string) quarry.UpdateResult[quarrytest.ComputedAccount] {
			t.Helper()
			statements = nil
			var res quarry.UpdateResult[quarrytest.ComputedAccount]
			callerTx(t, b, db, func(tx *quarry.Tx, _ inTx) {
				scoped, err := accounts.In(tx)
				require.NoError(t, err)
				p, err := accounts.ParseMergePatch([]byte(body))
				require.NoError(t, err)
				res, err = scoped.Update(dbtest.OnStatement(t.Context(), record), p, quarry.ByID(1), scope)
				require.NoError(t, err)
			})
			require.NotEmpty(t, statements)
			return res
		}

		update(t, `{"name":"x"}`)
		for _, query := range statements {
			assert.False(t, strings.HasPrefix(query, reread), "no relation statements: Owner's rows are current: %s", query)
		}

		res := update(t, `{"groups":[30]}`)
		last := statements[len(statements)-1]
		assert.True(t, strings.HasPrefix(last, reread), "the reread follows the relation statements: %s", last)
		assert.Contains(t, last, `"accounts"."tenant_id" = `)
		require.Len(t, res.Changed, 1, "its memberships moved")
		assert.Equal(t, []int64{30}, res.Changed[0].GroupIDs, "the pairs the relation statements left")
	}, hooked())
}

func computedInt(t *testing.T, v any) int64 {
	t.Helper()
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		count := int64(n)
		return count
	}
	require.Fail(t, fmt.Sprintf("not an integer: %T %v", v, v))
	return 0
}
