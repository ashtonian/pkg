//go:build unit

package quarrymem_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

type badge struct {
	ID        string     `json:"id"         db:"id"         quarry:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"  quarry:"filter"`
	Code      string     `json:"code"       db:"code"       quarry:"filter,sort,facet" facet:"terms"`
	Name      string     `json:"name"       db:"name"       quarry:"filter,sort,search"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at" quarry:"filter"`
}

// badgeTenant is the badges' tenant.
const badgeTenant = "t1"

// badges is a fresh database of n badges of tenant t1, b00000 on, badge
// i with code C<i> and name n<i>, declared by opts.
func badges(t *testing.T, n int, opts ...quarry.Option) (*quarrymem.Database, *quarry.Resource[badge]) {
	t.Helper()
	db := open(t, 100_000)
	declared := append([]quarry.Option{quarry.TenantColumn("tenant_id")}, opts...)
	r, err := quarry.New[badge](db.Provider(), "badges", declared...)
	require.NoError(t, err)
	rows := make([]quarrymem.Row, n)
	for i := range rows {
		rows[i] = badgeRow(fmt.Sprintf("b%05d", i), fmt.Sprintf("C%05d", i), fmt.Sprintf("n%05d", i), nil)
	}
	require.NoError(t, db.Put(t.Context(), "badges", rows...))
	return db, r
}

// badgeRow is a badge of tenant t1, deleted at deleted unless it is nil.
func badgeRow(id, code, name string, deleted *time.Time) quarrymem.Row {
	row := quarrymem.Row{"id": id, "tenant_id": "t1", "code": code, "name": name, "deleted_at": nil}
	if deleted != nil {
		row["deleted_at"] = *deleted
	}
	return row
}

// governedBy is the scope whose governance holds code to one value, in
// place of the tenant floor, as a lookup of a row by a natural key unique
// across tenants scopes its read.
func governedBy(code string) quarry.Scope {
	s := quarry.Scope{Governance: &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{
		{Field: "code", Operator: filter.OpEq, Value: code},
	}}}
	return s
}

// listedBy is the ids of the rows r lists for in under s, in its order, and
// the checks of its context the list made: a scan checks once every 1024
// rows it reads (countingContext).
func listedBy[T any](t *testing.T, r *quarry.Resource[T], in quarry.ListInput, s quarry.Scope, id func(T) string) ([]string, int64) {
	t.Helper()
	req, err := r.ParseListInput(in)
	require.NoError(t, err)
	ctx := &countingContext{Context: t.Context()}
	page, err := r.List(ctx, req, s)
	require.NoError(t, err)
	checked := ctx.checks.Load()
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		ids[i] = id(item)
	}
	return ids, checked
}

func badgeID(b badge) string { return b.ID }

func parcelID(p parcel) string { return p.ID }

// A list whose filter or scope holds a unique constraint's columns to
// values reads the rows its index names: the rows it reads, and so the
// checks it makes, do not grow with the rows the table holds. A filter on
// a column no index holds reads every row, which the checks show.
func TestList_ReadsTheRowsAUniqueIndexNames(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input quarry.ListInput
		scope quarry.Scope
		want  []string
		scans bool
	}{
		{"an equality", quarry.ListInput{Filter: `{"code":"C00005"}`}, quarry.Scope{Tenant: badgeTenant}, []string{"b00005"}, false},
		{"a set", quarry.ListInput{Filter: `{"code":{"$in":["C00007","C00001","C00007"]}}`}, quarry.Scope{Tenant: badgeTenant}, []string{"b00001", "b00007"}, false},
		{"an equality the governance holds", quarry.ListInput{}, governedBy("C00005"), []string{"b00005"}, false},
		{"a column of no index", quarry.ListInput{Filter: `{"name":"n00005"}`}, quarry.Scope{Tenant: badgeTenant}, []string{"b00005"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checks := func(t *testing.T, n int) int64 {
				t.Helper()
				_, r := badges(t, n, quarry.Unique("badges_code_key", "code"))
				ids, checked := listedBy(t, r, tt.input, tt.scope, badgeID)
				assert.Equal(t, tt.want, ids)
				return checked
			}
			few := checks(t, 10)
			many := checks(t, 10_000)
			if tt.scans {
				assert.Greater(t, many, few, "the checks of a scan over 10 rows and over 10,000")
				return
			}
			assert.Equal(t, few, many, "the checks of the list over 10 rows and over 10,000")
		})
	}
}

// A unique constraint among the live rows alone serves a list that reads
// the live rows, which its index holds every one of, and no list whose
// scope shows the deleted rows too: those read every row, and find the
// deleted row holding the live row's code.
func TestList_ReadsTheLiveRowsALiveUniqueIndexNames(t *testing.T) {
	deleted := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in := quarry.ListInput{Filter: `{"code":"C00005"}`}
	checks := func(t *testing.T, n int, s quarry.Scope) ([]string, int64) {
		t.Helper()
		db, r := badges(t, n, quarry.DeletedColumn("deleted_at"), quarry.LiveUnique("badges_code_key", "code"))
		require.NoError(t, db.Put(t.Context(), "badges", badgeRow("z00000", "C00005", "gone", &deleted)))
		ids, checked := listedBy(t, r, in, s, badgeID)
		return ids, checked
	}
	liveFew, fewChecks := checks(t, 10, quarry.Scope{Tenant: badgeTenant})
	liveMany, manyChecks := checks(t, 10_000, quarry.Scope{Tenant: badgeTenant})
	assert.Equal(t, []string{"b00005"}, liveFew)
	assert.Equal(t, []string{"b00005"}, liveMany)
	assert.Equal(t, fewChecks, manyChecks, "the checks of a list of live rows over 10 rows and over 10,000")

	every := quarry.Scope{Tenant: "t1", IncludeDeleted: true}
	everyFew, fewChecks := checks(t, 10, every)
	everyMany, manyChecks := checks(t, 10_000, every)
	assert.Equal(t, []string{"b00005", "z00000"}, everyFew)
	assert.Equal(t, []string{"b00005", "z00000"}, everyMany)
	assert.Greater(t, manyChecks, fewChecks, "the checks of a list of every row over 10 rows and over 10,000")
}

func TestTxn_RejectedPutKeepsRowsAndIndexes(t *testing.T) {
	ctx := t.Context()
	db, r := badges(t, 10, quarry.Unique("badges_code_key", "code"))
	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, txn.Rollback(ctx)) })
	scoped, err := r.In(quarrymem.Tx(txn))
	require.NoError(t, err)
	err = txn.Put(ctx, "badges", badgeRow("prior", "held", "earlier", nil))
	require.NoError(t, err)
	err = txn.Put(ctx, "badges",
		badgeRow("extra", "free", "first", nil),
		badgeRow("b00000", "C00001", "second", nil))
	require.ErrorIs(t, err, quarry.ErrConflict)

	check := func(phase string, resource *quarry.Resource[badge]) {
		t.Helper()
		scope := quarry.Scope{Tenant: badgeTenant}
		for _, tc := range []struct {
			filter string
			want   []string
		}{
			{`{"code":"C00000"}`, []string{"b00000"}},
			{`{"name":"n00000"}`, []string{"b00000"}},
			{`{"code":"held"}`, []string{"prior"}},
			{`{"code":"free"}`, []string{}},
			{`{"name":"first"}`, []string{}},
		} {
			t.Run(phase+"/"+tc.filter, func(t *testing.T) {
				ids, _ := listedBy(t, resource, quarry.ListInput{Filter: tc.filter}, scope, badgeID)
				assert.Equal(t, tc.want, ids)
			})
		}
	}
	check("in transaction", scoped)
	require.NoError(t, txn.Commit(ctx))
	check("after commit", r)
}

// A list whose filter holds a foreign key's columns to values reads the
// rows the key's index names.
func TestList_ReadsTheRowsAForeignKeyIndexNames(t *testing.T) {
	hasMany := func(crates, parcels quarry.AnyDefinition) []quarry.ModelRelation {
		rels := []quarry.ModelRelation{quarry.Related(crates, "parcels", quarry.HasMany(parcels, "crate_id"))}
		return rels
	}
	checks := func(t *testing.T, n int) int64 {
		t.Helper()
		_, _, parcelsOf := crates(t, n, hasMany)
		ids, checked := listedBy(t, parcelsOf, quarry.ListInput{Filter: `{"crate_id":"c0"}`}, quarry.Scope{}, parcelID)
		assert.Equal(t, []string{"p00000"}, ids)
		return checked
	}
	few := checks(t, 10)
	many := checks(t, 10_000)
	assert.Equal(t, few, many, "the checks of the list over 10 parcels and over 10,000")
}

// A unique constraint declared after its table's rows were written has
// no index until a write of the table builds it: until then a list its
// columns would serve reads every row, and finds what it finds after.
func TestList_ReadsEveryRowUntilAWriteBuildsTheIndex(t *testing.T) {
	db, _ := badges(t, 10_000)
	r, err := quarry.New[badge](db.Provider(), "badges", quarry.TenantColumn("tenant_id"), quarry.Unique("badges_code_key", "code"))
	require.NoError(t, err)
	in := quarry.ListInput{Filter: `{"code":"C00005"}`}
	before, scanned := listedBy(t, r, in, quarry.Scope{Tenant: badgeTenant}, badgeID)
	assert.Equal(t, []string{"b00005"}, before)
	assert.GreaterOrEqual(t, scanned, int64(10_000/1024), "the checks of a list that reads every row")

	require.NoError(t, db.Put(t.Context(), "badges", badgeRow("b99999", "C99999", "n99999", nil)))
	after, indexed := listedBy(t, r, in, quarry.Scope{Tenant: badgeTenant}, badgeID)
	assert.Equal(t, []string{"b00005"}, after)
	assert.Less(t, indexed, scanned, "the checks of a list the index serves")
}

// listing is what one list request returns: its pages' ids, walked by
// their cursors, its total and its facets.
type listing struct {
	pages  [][]string
	total  *int64
	facets map[string][]filter.FacetBucket
}

// listAll is every page r lists for in under s, each read past the last's
// end cursor.
func listAll(t *testing.T, r *quarry.Resource[badge], in quarry.ListInput, s quarry.Scope) listing {
	t.Helper()
	var out listing
	for range 100 {
		req, err := r.ParseListInput(in)
		require.NoError(t, err)
		page, err := r.List(t.Context(), req, s)
		require.NoError(t, err)
		ids := make([]string, len(page.Items))
		for i, item := range page.Items {
			ids[i] = item.ID
		}
		out.pages = append(out.pages, ids)
		out.total, out.facets = page.PageInfo.TotalCount, page.Facets
		if in.NoRows || !page.PageInfo.HasNextPage {
			return out
		}
		in.Cursor = string(page.PageInfo.EndCursor)
	}
	require.Fail(t, "the walk did not end in 100 pages")
	return out
}

// A list an index serves finds what a scan finds: its pages in their
// order, walked by their cursors, its total, its facets and its search.
// The scan is the same list of the same rows on a database whose resource
// declares no unique constraint, so it has no index to read.
func TestList_IndexedReadsFindWhatAScanFinds(t *testing.T) {
	deleted := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	gone := []quarrymem.Row{badgeRow("z00000", "C00005", "gone", &deleted), badgeRow("z00001", "C00009", "n00009", &deleted)}
	indexedDB, indexed := badges(t, 60, quarry.DeletedColumn("deleted_at"), quarry.LiveUnique("badges_code_key", "code"))
	require.NoError(t, indexedDB.Put(t.Context(), "badges", gone...))
	scannedDB, scanned := badges(t, 60, quarry.DeletedColumn("deleted_at"))
	require.NoError(t, scannedDB.Put(t.Context(), "badges", gone...))
	filters := []string{
		`{"code":"C00005"}`,
		`{"code":{"$in":["C00005","C00009","C00005","C00042","C99999"]}}`,
		`{"code":{"$in":[]}}`,
		`{"code":"C00005","name":"n00006"}`,
		`{"code":{"$in":["C00005","C00006"]},"name":{"$ne":"n00006"}}`,
		`{"$or":[{"code":"C00005"},{"code":"C00006"}]}`,
		`{"code":"C00005","id":"b00005"}`,
	}
	inputs := []struct {
		name  string
		input quarry.ListInput
	}{
		{"pages", quarry.ListInput{PageSize: 2, Sort: "-name", IncludeTotal: filter.TotalExact}},
		{"key order", quarry.ListInput{PageSize: 1}},
		{"facets", quarry.ListInput{NoRows: true, Facets: []string{"code"}, IncludeTotal: filter.TotalExact}},
		{"search", quarry.ListInput{Search: "n0000", IncludeTotal: filter.TotalExact}},
	}
	scopes := []struct {
		name  string
		scope quarry.Scope
	}{
		{"tenant", quarry.Scope{Tenant: badgeTenant}},
		{"tenant and deleted rows", quarry.Scope{Tenant: "t1", IncludeDeleted: true}},
		{"governance", governedBy("C00009")},
		{"governance and deleted rows", quarry.Scope{Governance: governedBy("C00009").Governance, IncludeDeleted: true}},
	}
	for _, f := range filters {
		for _, in := range inputs {
			for _, sc := range scopes {
				t.Run(strings.Join([]string{f, in.name, sc.name}, " "), func(t *testing.T) {
					input := in.input
					input.Filter = f
					want := listAll(t, scanned, input, sc.scope)
					got := listAll(t, indexed, input, sc.scope)
					assert.Equal(t, want, got)
				})
			}
		}
	}
}

// BenchmarkList_ByAUniqueColumn looks a row up by a unique column in a
// table of benchRows rows: through the constraint's index, one probe in
// O(log n), and, for comparison, by a column of no index, which reads
// every row.
func BenchmarkList_ByAUniqueColumn(b *testing.B) {
	db, err := quarrymem.Open(b.Context(), quarrymem.Config{MaxRows: benchRows})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		err := db.Close()
		if err != nil {
			b.Error(err)
		}
	})
	r, err := quarry.New[badge](db.Provider(), "badges", quarry.TenantColumn("tenant_id"), quarry.Unique("badges_code_key", "code"))
	if err != nil {
		b.Fatal(err)
	}
	rows := make([]quarrymem.Row, benchRows)
	for i := range rows {
		rows[i] = badgeRow(fmt.Sprintf("b%05d", i), fmt.Sprintf("C%05d", i), fmt.Sprintf("n%05d", i), nil)
	}
	err = db.Put(b.Context(), "badges", rows...)
	if err != nil {
		b.Fatal(err)
	}
	for _, l := range []struct {
		name  string
		input quarry.ListInput
		scope quarry.Scope
	}{
		{"unique column", quarry.ListInput{Filter: `{"code":"C54321"}`}, quarry.Scope{Tenant: badgeTenant}},
		{"unique column the governance holds", quarry.ListInput{}, governedBy("C54321")},
		{"column of no index", quarry.ListInput{Filter: `{"name":"n54321"}`}, quarry.Scope{Tenant: badgeTenant}},
	} {
		req, err := r.ParseListInput(l.input)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(l.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				page, err := r.List(b.Context(), req, l.scope)
				if err != nil {
					b.Fatal(err)
				}
				if len(page.Items) != 1 {
					b.Fatalf("%d rows, want 1", len(page.Items))
				}
			}
		})
	}
}
