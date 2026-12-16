//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

func policyServerFields(t *testing.T, engine Engine) {
	runOn(t, engine, runPolicyServerFields)
}

func runPolicyServerFields(t *testing.T, b sqlBackend) {
	p, db := b.open(t)
	integer := func(name string) sqlColumn {
		integer := column[int64](name).required()
		return integer
	}
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	b.load(t, db, sqlTable{name: "documents", key: []string{"id"}, columns: []sqlColumn{integer("id"), integer("owner_id"), text("region_code"), text("title"), integer("folder_id")}},
		[][]any{{1, 7, "eu", "alpha", 1}, {2, 7, "us", "beta", 1}, {3, 8, "eu", "alpha", 2}, {4, 7, "eu", "gamma", 2}})
	docs := quarrytest.ServerFieldDocuments(t, p)
	req, err := docs.ParseList(url.Values{filter.ParamIncludeTotal: {"exact"}, filter.ParamFacets: {"title"}})
	require.NoError(t, err)
	page := listPage(t, docs, req, quarrytest.OwnerEUPolicy())

	assert.Equal(t, []int{1, 4}, quarrytest.ItemIDs(page.Items, func(d quarrytest.ServerFieldDocument) int { return d.ID }))
	require.NotNil(t, page.PageInfo.TotalCount)
	assert.Equal(t, int64(2), *page.PageInfo.TotalCount)
	counts := map[string]int64{}
	for _, bucket := range page.Facets["title"] {
		counts[bucket.Key] = bucket.Count
	}
	assert.Equal(t, map[string]int64{"alpha": 1, "gamma": 1}, counts, "the facet counts the policy's population")
}

// A raw policy fragment whose top level is an OR, under every statement
// that ANDs it with something: the tenant floor, a user filter, a cursor, a
// search, an update's target and a relation's correlation. Each must hold
// for the whole fragment, not its first disjunct.

type rawPolicyNote struct {
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	OwnerID  string `json:"owner_id"  db:"owner_id"  quarry:"filter"`
	Public   bool   `json:"public"    db:"public"    quarry:"filter"`
	Title    string `json:"title"     db:"title"     quarry:"filter,search,patch"`
}

type rawPolicyLabel struct {
	ID    string `json:"id"    db:"id"    quarry:"filter,sort"`
	Level string `json:"level" db:"level" quarry:"filter"`
	Open  bool   `json:"open"  db:"open"  quarry:"filter"`
}

func rawPolicyNotes(t *testing.T, p *quarry.Provider) *quarry.Resource[rawPolicyNote] {
	t.Helper()
	notesDef, err := quarry.Define[rawPolicyNote]("notes", quarry.TenantColumn("tenant_id"))
	require.NoError(t, err)
	labels, err := quarry.Define[rawPolicyLabel]("labels")
	require.NoError(t, err)
	model, err := quarry.NewModel(quarry.Related(notesDef, "labels", quarry.ManyToMany(labels, quarry.Through("note_labels", "note_id", "label_id"), quarry.PolicyScoped(), quarry.Indexed())))
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	notes := quarry.Of(bound, notesDef)
	return notes
}

// loadRawPolicy seeds a fresh database of b with t1's notes n1 to n5 and
// t2's n6 and n7, and returns the notes resource on it and the test's own
// handle on it. Under the owner-or-public policy for alice, t1 admits n1,
// n2 and n5; the search "alpha" drops n4 and the user filter drops n5.
// Labels visible under the label policy are high-closed (its level) and
// low-open (open).
func loadRawPolicy(t *testing.T, b sqlBackend) (*quarry.Resource[rawPolicyNote], *sql.DB) {
	t.Helper()
	p, db := b.open(t)
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	b.load(t, db, sqlTable{name: "notes", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tenant_id"), text("owner_id"), column[bool]("public").required(), text("title")}}, [][]any{
		{"n1", "t1", "alice", false, "alpha one"}, {"n2", "t1", "bob", true, "alpha two"}, {"n3", "t1", "bob", false, "alpha three"},
		{"n4", "t1", "alice", false, "beta four"}, {"n5", "t1", "alice", true, "alpha five"},
		{"n6", "t2", "bob", true, "alpha six"}, {"n7", "t2", "alice", false, "alpha seven"},
	})
	b.load(t, db, sqlTable{name: "labels", key: []string{"id"}, columns: []sqlColumn{text("id"), text("level"), column[bool]("open").required()}}, [][]any{
		{"high-closed", "high", false}, {"low-open", "low", true}, {"low-closed", "low", false},
	})
	b.load(t, db, sqlTable{name: "note_labels", key: []string{"note_id", "label_id"}, columns: []sqlColumn{text("note_id"), text("label_id")}}, [][]any{
		{"n1", "low-closed"}, {"n2", "high-closed"}, {"n3", "low-open"}, {"n6", "low-open"},
	})
	policyNotes := rawPolicyNotes(t, p)
	return policyNotes, db
}

// rawOwnerOrPublic admits alice's notes and public ones.
func rawOwnerOrPublic() *filter.PolicyConstraints {
	policy := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{
		RawSQL: "notes.owner_id = $1 OR notes.public = $2", RawArgs: []any{"alice", true},
	}}}
	return policy
}

func rawPolicyScope() quarry.Scope {
	scope := quarry.Scope{Tenant: "t1", Policy: rawOwnerOrPublic()}
	return scope
}

// A raw policy fragment whose top level is an OR holds for the whole
// fragment under every statement that ANDs it with something, on each
// backend.
func rawPolicy(t *testing.T, engine Engine) {
	runOn(t, engine, runRawPolicy)
}

// runRawPolicy runs every case on a fresh database of b holding
// loadRawPolicy's rows.
func runRawPolicy(t *testing.T, b sqlBackend) {
	t.Helper()
	noteID := func(n rawPolicyNote) string { return n.ID }
	rename := func(t *testing.T, r *quarry.Resource[rawPolicyNote]) *patch.ParsedPatch {
		t.Helper()
		parsed, err := r.ParseMergePatch([]byte(`{"title":"changed"}`))
		require.NoError(t, err)
		return parsed
	}
	renamed := func(t *testing.T, db *sql.DB) []string {
		t.Helper()
		renamed := dbtest.QueryRows[string](t, db, "SELECT id FROM notes WHERE title = 'changed' ORDER BY id")
		return renamed
	}

	t.Run("QUERY revalidates under the current tenant and policy", func(t *testing.T) {
		r, _ := loadRawPolicy(t, b)
		query := func(scope quarry.Scope, tag string, ids ...string) string {
			t.Helper()
			routes, err := exchange.Routes(r, func(context.Context, exchange.Request) (quarry.Scope, error) {
				return scope, nil
			})
			require.NoError(t, err)
			router, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "/notes", Routes: routes})
			require.NoError(t, err)
			req := exchangetest.Request{Method: "QUERY", Path: "/notes", ContentType: "application/json", Body: json.RawMessage(`{"sort":"id"}`)}
			if tag != "" {
				req.Header = map[string]string{"If-None-Match": tag}
			}
			res, err := exchangetest.Record(t.Context(), router, req)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.Status, string(res.Body))
			var page filter.Page[rawPolicyNote]
			require.NoError(t, json.Unmarshal(res.Body, &page))
			assert.Equal(t, ids, quarrytest.ItemIDs(page.Items, noteID))
			current := res.Header["ETag"]
			require.NotEmpty(t, current)
			assert.NotEqual(t, tag, current)
			return current
		}
		tag := query(quarry.Scope{Tenant: "t1"}, "", "n1", "n2", "n3", "n4", "n5")
		restricted := query(rawPolicyScope(), tag, "n1", "n2", "n4", "n5")
		query(quarry.Scope{Tenant: "t2", Policy: rawOwnerOrPublic()}, restricted, "n6", "n7")
	})

	t.Run("list walks the tenant's admitted rows after each cursor", func(t *testing.T) {
		r, _ := loadRawPolicy(t, b)
		q := url.Values{
			filter.ParamFilter:       {`{"title":{"$ne":"alpha five"}}`},
			filter.ParamSearch:       {"alpha"},
			filter.ParamPageSize:     {"1"},
			filter.ParamIncludeTotal: {"exact"},
		}
		var seen []string
		for n := 0; ; n++ {
			require.Less(t, n, 10, "walk did not terminate")
			req, err := r.ParseList(q)
			require.NoError(t, err)
			page := listPage(t, r, req, rawPolicyScope())
			require.NotNil(t, page.PageInfo.TotalCount)
			assert.Equal(t, int64(2), *page.PageInfo.TotalCount)
			seen = append(seen, quarrytest.ItemIDs(page.Items, noteID)...)
			if !page.PageInfo.HasNextPage {
				break
			}
			q.Set(filter.ParamCursor, string(page.PageInfo.EndCursor))
		}
		assert.Equal(t, []string{"n1", "n2"}, seen)
	})

	t.Run("update changes only the addressed row of the tenant", func(t *testing.T) {
		for _, tc := range []struct {
			key  string
			want []string
		}{
			{key: "n2", want: []string{"n2"}},
			{key: "n3", want: nil}, // t1, refused by the policy
			{key: "n6", want: nil}, // public, but t2's
		} {
			t.Run(tc.key, func(t *testing.T) {
				r, db := loadRawPolicy(t, b)
				res, err := r.Update(t.Context(), rename(t, r), quarry.ByID(tc.key), rawPolicyScope())
				require.NoError(t, err)
				assert.Equal(t, tc.want, quarrytest.ItemIDs(res.Changed, noteID))
				assert.Equal(t, tc.want, renamed(t, db))
			})
		}
	})

	t.Run("update batch changes only the addressed row of the tenant", func(t *testing.T) {
		for _, tc := range []struct {
			key     string
			want    []string
			wantErr error
		}{
			{key: "n2", want: []string{"n2"}},
			{key: "n6", want: nil, wantErr: quarry.ErrUpdateBatchTargets},
		} {
			t.Run(tc.key, func(t *testing.T) {
				r, db := loadRawPolicy(t, b)
				_, err := r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{tc.key}, Patch: rename(t, r)}}, rawPolicyScope())
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
				} else {
					require.NoError(t, err)
				}
				assert.Equal(t, tc.want, renamed(t, db))

				// The batch refuses a target its Current does not read before
				// it writes; its Owner statement holds the scope by itself
				// too, run alone on a fresh database.
				r, db = loadRawPolicy(t, b)
				quarrytest.Checked(t, r.Provider())
				plan, err := r.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{tc.key}, Patch: rename(t, r)}}, rawPolicyScope())
				require.NoError(t, err)
				require.Len(t, plan.Chunks, 1)
				owner := plan.Chunks[0].Owner
				require.NotNil(t, owner)
				dbtest.QueryRows[[]any](t, db, owner.SQL, owner.Args...)
				assert.Equal(t, tc.want, renamed(t, db), owner.SQL)
			})
		}
	})

	t.Run("relation filter under a raw related policy needs a visible related row", func(t *testing.T) {
		r, _ := loadRawPolicy(t, b)
		req, err := r.ParseList(url.Values{filter.ParamFilter: {`{"labels":{"$some":{}}}`}, filter.ParamPageSize: {"50"}})
		require.NoError(t, err)
		page := listPage(t, r, req, quarry.Scope{Tenant: "t1", Related: map[string]*filter.PolicyConstraints{
			"labels": {Constraints: []*filter.PolicyConstraint{{RawSQL: "labels.level = $1 OR labels.open = $2", RawArgs: []any{"high", true}}}},
		}})
		assert.Equal(t, []string{"n2", "n3"}, quarrytest.ItemIDs(page.Items, noteID))
	})
}
