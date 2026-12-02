//go:build integration

package quarrypgx_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// tvRow is a row of tv_rows: a field of each type a value binds as its
// canonical text, in a column of the field's own type, and a date a text
// column holds.
type tvRow struct {
	ID   int64           `json:"id"   db:"id"   quarry:"filter,sort"`
	I8   int64           `json:"i8"   db:"i8"   quarry:"filter,patch"`
	F8   float64         `json:"f8"   db:"f8"   quarry:"filter,patch"`
	Num  decimal.Decimal `json:"num"  db:"num"  quarry:"filter,patch"`
	At   time.Time       `json:"at"   db:"at"   quarry:"filter,patch"`
	Day  core.Date       `json:"day"  db:"day"  quarry:"filter,patch"`
	U    uuid.UUID       `json:"u"    db:"u"    quarry:"filter,patch"`
	Flag bool            `json:"flag" db:"flag" quarry:"filter,patch"`
	Held core.Date       `json:"held" db:"held" quarry:"filter,patch" filter_ops:"eq,in"`
}

// tvCount reads tv_rows' count, a text column, as the integer it holds. Its
// lists run as BuildList plans the test scans itself: pgx scans no text
// into an int64.
type tvCount struct {
	ID    int64 `json:"id"    db:"id"    quarry:"filter,sort"`
	Count int64 `json:"count" db:"count" quarry:"filter" filter_ops:"eq,in"`
}

// tvScore is a row of tv_scores, whose float key holds NaN and the
// infinities.
type tvScore struct {
	ID    int64   `json:"id"    db:"id"    quarry:"filter,sort"`
	Score float64 `json:"score" db:"score" quarry:"filter,sort"`
}

// tvWrite is what mode n writes to its own row of tv_rows: values that need
// every digit their text carries, each mode's float another extreme.
type tvWrite struct {
	i8   int64
	f8   float64
	num  string
	at   time.Time
	day  string
	u    string
	held string
}

func tvWriteOf(n int) tvWrite {
	floats := []float64{0.30000000000000004, 5e-324, math.MaxFloat64, -2.5e-7, 1e21}
	w := tvWrite{
		i8:   9007199254740993 + int64(n),
		f8:   floats[(n-1)%len(floats)],
		num:  fmt.Sprintf("12345678901234567890.12345678901234567890%d", n),
		at:   time.Date(2026, time.January, 2, 3, 4, n, 123456000, time.UTC),
		day:  fmt.Sprintf("2026-02-%02d", n),
		u:    fmt.Sprintf("00000000-0000-0000-0000-%012d", n),
		held: fmt.Sprintf("2026-03-%02d", n),
	}
	return w
}

// tvCountOf is the integer row n's count column holds as text.
func tvCountOf(n int) int64 {
	countOf := 40 + int64(n)
	return countOf
}

// Every value binds as its canonical text, which the column's own input
// reads, in every execution mode: an update writes a value of each type, a
// date into a text column among them, which `$eq` and `$in` then find, as
// they find an integer a text column holds; and a float key's walk carries
// NaN and the infinities in its cursors, forwards in both orders and
// backwards. Every statement the provider sent runs again through
// database/sql (pgx's stdlib) in the same mode.
func TestTypedValues_EveryExecMode(t *testing.T) {
	ctx := testContext(t)
	config := pgtest.PostgresPoolConfig(t)
	setup := openPool(t, ctx, config, pgx.QueryExecModeCacheStatement)
	for _, stmt := range []string{
		`CREATE TABLE tv_rows (id bigint PRIMARY KEY, i8 bigint NOT NULL, f8 double precision NOT NULL, num numeric NOT NULL,
			at timestamptz NOT NULL, day date NOT NULL, u uuid NOT NULL, flag boolean NOT NULL, held text NOT NULL, count text NOT NULL)`,
		`CREATE TABLE tv_scores (id bigint PRIMARY KEY, score double precision NOT NULL)`,
	} {
		_, err := setup.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	modes := execModes()
	names := slices.Sorted(maps.Keys(modes))
	for i := range names {
		_, err := setup.Exec(ctx, `INSERT INTO tv_rows VALUES ($1, 0, 0, 0, '2000-01-01T00:00:00Z', '2000-01-01', '00000000-0000-0000-0000-000000000000', false, '2000-01-01', $2)`,
			i+1, fmt.Sprint(tvCountOf(i+1)))
		require.NoError(t, err)
	}
	// PostgreSQL orders NaN after +Infinity.
	for i, score := range []float64{math.Inf(-1), -1.5, 0, 2.5, math.Inf(1), math.NaN()} {
		_, err := setup.Exec(ctx, `INSERT INTO tv_scores VALUES ($1, $2)`, i+1, score)
		require.NoError(t, err)
	}

	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			var log statementLog
			pool := openPool(t, ctx, config, modes[name], func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = &log })
			p := provider(t, ctx, pool)
			// The $eq of all eight fields costs more than the default bound.
			rows := quarry.MustNew[tvRow](p, "tv_rows", quarry.ParserOptions(core.WithMaxCost(100)))
			counts := quarry.MustNew[tvCount](p, "tv_rows")
			scores := quarry.MustNew[tvScore](p, "tv_scores")

			n := i + 1
			w := tvWriteOf(n)
			body, err := json.Marshal(map[string]any{
				"i8": w.i8, "f8": w.f8, "num": w.num, "at": w.at.Format(time.RFC3339Nano), "day": w.day,
				"u": w.u, "flag": true, "held": w.held,
			})
			require.NoError(t, err)
			updated, err := rows.Update(ctx, mergePatch(t, rows, string(body)), quarry.ByID(int64(n)), quarry.Scope{})
			require.NoError(t, err)
			require.Len(t, updated.Changed, 1)

			var (
				i8                int64
				f8                float64
				at                time.Time
				flag              bool
				num, day, u, held string
			)
			require.NoError(t, setup.QueryRow(ctx, `SELECT i8, f8, num::text, at, day::text, u::text, flag, held FROM tv_rows WHERE id = $1`, n).
				Scan(&i8, &f8, &num, &at, &day, &u, &flag, &held))
			assert.Equal(t, w.i8, i8)
			assert.Equal(t, math.Float64bits(w.f8), math.Float64bits(f8), "%v is stored as %v", w.f8, f8)
			assert.Equal(t, w.num, num)
			assert.True(t, w.at.Equal(at), "%v is stored as %v", w.at, at)
			assert.Equal(t, w.day, day)
			assert.Equal(t, w.u, u)
			assert.True(t, flag)
			assert.Equal(t, w.held, held, "a date a text column holds is stored as its text")

			// The patch's body, as a filter, is each field's $eq.
			set, err := json.Marshal(map[string]any{"held": map[string]any{"$in": []string{w.held, "1999-12-31"}}})
			require.NoError(t, err)
			for _, f := range []string{string(body), string(set)} {
				page, err := rows.List(ctx, listRequest(t, rows, "filter="+url.QueryEscape(f)), quarry.Scope{})
				require.NoError(t, err, f)
				ids := make([]int64, len(page.Items))
				for j, r := range page.Items {
					ids[j] = r.ID
				}
				assert.Equal(t, []int64{int64(n)}, ids, f)
			}
			for _, f := range []string{fmt.Sprintf(`{"count":%d}`, tvCountOf(n)), fmt.Sprintf(`{"count":{"$in":[%d,7]}}`, tvCountOf(n))} {
				plan, err := counts.BuildList(listRequest(t, counts, "filter="+url.QueryEscape(f)), quarry.Scope{})
				require.NoError(t, err, f)
				found, err := pool.Query(ctx, plan.Page.SQL, plan.Page.Args...)
				require.NoError(t, err, f)
				ids, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (int64, error) {
					var id int64
					var count string
					err := row.Scan(&id, &count)
					return id, err
				})
				require.NoError(t, err, f)
				assert.Equal(t, []int64{int64(n)}, ids, "%s: an integer a text column holds is found by its text", f)
			}

			walk := func(t *testing.T, sort, cursor string, backward bool) ([]int64, string) {
				t.Helper()
				var pages [][]int64
				var lastStart string
				for range 7 {
					query := "sort=" + sort + ",id&page_size=1"
					if cursor != "" {
						query += "&cursor=" + url.QueryEscape(cursor)
					}
					page, err := scores.List(ctx, listRequest(t, scores, query), quarry.Scope{})
					require.NoError(t, err)
					ids := make([]int64, len(page.Items))
					for j, r := range page.Items {
						ids[j] = r.ID
					}
					pages = append(pages, ids)
					lastStart = string(page.PageInfo.StartCursor)
					next, more := page.PageInfo.EndCursor, page.PageInfo.HasNextPage
					if backward {
						next, more = page.PageInfo.StartCursor, page.PageInfo.HasPrevPage
					}
					if !more {
						if backward {
							slices.Reverse(pages)
						}
						concat := slices.Concat(pages...)
						return concat, lastStart
					}
					cursor = string(next)
				}
				require.FailNow(t, "the walk does not end", "sort=%s, pages %v", sort, pages)
				return nil, ""
			}
			ascending, lastStart := walk(t, "score", "", false)
			assert.Equal(t, []int64{1, 2, 3, 4, 5, 6}, ascending, "-Infinity first, NaN after +Infinity")
			back, _ := walk(t, "score", lastStart, true)
			assert.Equal(t, []int64{1, 2, 3, 4, 5}, back, "back from NaN's page")
			descending, _ := walk(t, "-score", "", false)
			assert.Equal(t, []int64{6, 5, 4, 3, 2, 1}, descending)

			replayed := openPool(t, ctx, config, modes[name])
			db := stdlib.OpenDBFromPool(replayed)
			t.Cleanup(func() { _ = db.Close() })
			replay(t, ctx, db, log.taken())
		})
	}
}
