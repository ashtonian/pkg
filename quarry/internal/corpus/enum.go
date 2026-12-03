//go:build integration

package corpus

import (
	"cmp"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// levelKeyed is a row keyed by a level, a label of a database enum
// (storage:"enum"): PostgreSQL and CockroachDB hold it in an enum type,
// SQLite and the memory provider as text. Its tag lists levelLabels.
type levelKeyed struct {
	Key string `json:"key" db:"key" storage:"enum" enum:"low,medium,high,'it''s urgent'"`
	N   int64  `json:"n"   db:"n"   quarry:"patch"`
}

// leveled is a row keyed by N holding a level, or none, which it filters,
// sorts and facets by. Its tag lists levelLabels.
type leveled struct {
	N     int64   `json:"n"     db:"n"`
	Level *string `json:"level" db:"level" quarry:"filter,sort,facet,patch" filter_ops:"eq,ne,in,nin,null" storage:"enum" enum:"low,medium,high,'it''s urgent'"`
}

// levelLabels are the enum's labels in the order its type declares them,
// which orders its values: by code point they order high, it's urgent,
// low, medium. One holds a quote, which SQLite's order names as a literal.
func levelLabels() []string {
	labels := []string{"low", "medium", "high", "it's urgent"}
	return labels
}

// levelEnum is the enum of levelLabels.
func levelEnum(t testing.TB) *core.Enum {
	t.Helper()
	e, err := core.NewEnum(levelLabels())
	require.NoError(t, err)
	return e
}

// levelType creates the enum type of levelLabels named typeName in db on
// PostgreSQL and CockroachDB, which hold levels in it (levelColumn).
func levelType(t *testing.T, db *sql.DB, b sqlBackend, typeName string) {
	t.Helper()
	if !b.postgresFamily() {
		return
	}
	labels := levelLabels()
	literals := make([]string, len(labels))
	for i, label := range labels {
		literals[i] = "'" + strings.ReplaceAll(label, "'", "''") + "'"
	}
	_, err := db.ExecContext(t.Context(), "CREATE TYPE "+typeName+" AS ENUM ("+strings.Join(literals, ", ")+")")
	require.NoError(t, err)
}

// levelColumn is a column name holding levels: on PostgreSQL and
// CockroachDB of the enum type typeName (levelType), and on SQLite and the
// memory provider of text, the memory provider's declared with the enum's
// labels, as a resource declares it.
func levelColumn(t *testing.T, name, typeName string) sqlColumn {
	t.Helper()
	c := sqlColumn{name: name, kind: core.TypeInfo{Type: core.FieldTypeString, SQLType: core.SQLEnum, Enum: levelEnum(t)}}
	c = c.holding(Postgres, typeName)
	return c
}

// levelTicket is a row related to levels (levelKeyed) through a pair
// table.
type levelTicket struct {
	ID int64 `json:"id" db:"id"`
}

// taggedTicket is a row whose relation tag relates it to levels through a
// pair table; the tag names the enum its target column holds.
type taggedTicket struct {
	ID     int64    `json:"id"     db:"id"`
	Levels []string `json:"levels" db:"-"  quarry:"filter,include,facet" relation:"kw_tagged_levels,ticket_id,level" indexed:"true" storage:"enum" enum:"low,medium,high,'it''s urgent'"`
}

// enumKeys keys a resource by a database enum's labels (EnumColumns) and
// holds every engine to their declared order: a walk of its pages in key
// order forwards and backwards at every page size meets them as the type
// lists them, not as their text orders. A key set, a request filter on
// the key and an update of several rows, which locks them in key order
// (filter.KeyOrder), find the rows they name, and a value that is no label
// names no key. A many-to-many relation to the levels includes them in
// that order, facets them by it and filters by them.
func enumKeys(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		levelType(t, db, b, "kw_level")
		labels := levelLabels()
		runKeyWalk(t, b, p, db, "kw_levels", levelColumn(t, "key", "kw_level"), labels, func(r levelKeyed) int64 { return r.N })
		res := quarry.MustNew[levelKeyed](p, "kw_levels", quarry.PrimaryKey("key"))

		t.Run("key filter", func(t *testing.T) {
			got := filteredNs(t, res, `{"key":{"$in":["it's urgent","low"]}}`, func(r levelKeyed) int64 { return r.N })
			assert.Equal(t, []int64{0, 3}, got)
		})
		t.Run("a key that is no label", func(t *testing.T) {
			_, err := res.ParseListInput(quarry.ListInput{Filter: `{"key":{"$in":["low","nope"]}}`})
			requireParseCode(t, err, filter.ECodeInvalidEnumValue)
			patched, err := res.ParsePatch([]byte(`[{"op":"replace","path":"/n","value":9}]`))
			require.NoError(t, err)
			_, err = res.Update(t.Context(), patched, quarry.ByIDs("low", "nope"), quarry.Scope{})
			require.ErrorIs(t, err, quarry.ErrKeyInvalid)
		})
		t.Run("update by keys", func(t *testing.T) {
			patched, err := res.ParsePatch([]byte(`[{"op":"replace","path":"/n","value":7}]`))
			require.NoError(t, err)
			result, err := res.Update(t.Context(), patched, quarry.ByIDs("high", "low", "it's urgent"), quarry.Scope{})
			require.NoError(t, err)
			changed := make([]string, len(result.Changed))
			for i, r := range result.Changed {
				assert.Equal(t, int64(7), r.N, "row %s", r.Key)
				changed[i] = r.Key
			}
			slices.Sort(changed)
			assert.Equal(t, []string{"high", "it's urgent", "low"}, changed)
		})
		t.Run("a batch by keys", func(t *testing.T) {
			rows := make([]quarry.RowUpdate, 0, 2)
			for i, key := range []string{"it's urgent", "medium"} {
				patched, err := res.ParsePatch([]byte(`[{"op":"replace","path":"/n","value":` + strconv.Itoa(20+i) + `}]`))
				require.NoError(t, err)
				rows = append(rows, quarry.RowUpdate{Key: quarry.Key{key}, Patch: patched})
			}
			result, err := res.UpdateBatch(t.Context(), rows, quarry.Scope{}, quarry.SkipUnchanged())
			require.NoError(t, err)
			written := map[string]int64{}
			for _, r := range result.Changed {
				written[r.Key] = r.N
			}
			assert.Equal(t, map[string]int64{"it's urgent": 20, "medium": 21}, written)
		})
		ticketLevels := [][]any{{int64(1), "high"}, {int64(1), "low"}, {int64(1), "it's urgent"}, {int64(2), "medium"}, {int64(2), "high"}}
		// Each ticket's levels in key order, and buckets of one count so.
		wantLevels := map[string][]string{"1": {"low", "high", "it's urgent"}, "2": {"medium", "high"}}
		wantBuckets := []filter.FacetBucket{{Key: "high", Count: 2}, {Key: "low", Count: 1}, {Key: "medium", Count: 1}, {Key: "it's urgent", Count: 1}}
		tickets := func(t *testing.T, table, pairTable string) {
			t.Helper()
			b.load(t, db, sqlTable{name: table, key: []string{"id"}, columns: []sqlColumn{column[int64]("id").required()}}, [][]any{{int64(1)}, {int64(2)}})
			pairs := sqlTable{name: pairTable, key: []string{"ticket_id", "level"},
				columns: []sqlColumn{column[int64]("ticket_id").required(), levelColumn(t, "level", "kw_level").required()}}
			b.load(t, db, pairs, ticketLevels)
		}
		t.Run("relations", func(t *testing.T) {
			tickets(t, "kw_tickets", "kw_ticket_levels")
			ownersDef := quarry.MustDefine[levelTicket]("kw_tickets")
			levelsDef := quarry.MustDefine[levelKeyed]("kw_levels", quarry.PrimaryKey("key"))
			levels := quarry.ManyToMany(levelsDef, quarry.Through("kw_ticket_levels", "ticket_id", "level"), quarry.Indexed(), quarry.Includable(), quarry.Facetable())
			model := quarry.MustModel(quarry.Related(ownersDef, "levels", levels))
			bound := quarrytest.BindModel(t, model, p)
			owners := quarry.Of(bound, ownersDef)
			relatedLevels(t, owners, func(r levelTicket) int64 { return r.ID }, wantLevels, wantBuckets)
		})
		t.Run("tag relations", func(t *testing.T) {
			tickets(t, "kw_tagged", "kw_tagged_levels")
			owners := quarry.MustNew[taggedTicket](p, "kw_tagged")
			relatedLevels(t, owners, func(r taggedTicket) int64 { return r.ID }, wantLevels, wantBuckets)
		})
	})
}

// enumColumns holds a database enum column that is no key (EnumColumns)
// to its declared order on every engine: a sort by it walks its labels as
// the type lists them, NULL last ascending, and a terms facet orders
// buckets of one count by it. Filters take equality, sets and NULL tests
// of its labels; a value that is no label, a range and a pattern are
// refused before anything runs.
func enumColumns(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		levelType(t, db, b, "lv_level")
		level := levelColumn(t, "level", "lv_level")
		labels := levelLabels()
		// Two rows each of low and high, one each of medium and it's
		// urgent, and one NULL: buckets of one count apart by position.
		held := []*string{&labels[2], &labels[0], nil, &labels[3], &labels[0], &labels[1], &labels[2]}
		rows := make([][]any, len(held))
		for n, v := range held {
			rows[n] = []any{int64(n), v}
		}
		b.load(t, db, sqlTable{name: "levels", key: []string{"n"}, columns: []sqlColumn{column[int64]("n").required(), level}}, rows)
		res := quarry.MustNew[leveled](p, "levels", quarry.PrimaryKey("n"), quarry.PageSize(1, len(held)))
		n := func(r leveled) int64 { return r.N }

		t.Run("sort", func(t *testing.T) {
			position := func(v *string) int {
				if v == nil {
					greatest := len(labels) // NULL is greatest
					return greatest
				}
				at := slices.Index(labels, *v)
				return at
			}
			ascending := make([]int64, len(held))
			for i := range held {
				ascending[i] = int64(i)
			}
			slices.SortStableFunc(ascending, func(a, b int64) int {
				order := cmp.Compare(position(held[a]), position(held[b]))
				return order
			})
			descending := slices.Clone(ascending)
			slices.Reverse(descending)
			w := resourceWalk(res, n)
			w.check(t, "level", ascending)
			w.check(t, "-level", descending)
		})
		t.Run("filters", func(t *testing.T) {
			for _, tc := range []struct {
				name, filter string
				want         []int64
			}{
				{"eq", `{"level":"high"}`, []int64{0, 6}},
				{"ne", `{"level":{"$ne":"high"}}`, []int64{1, 3, 4, 5}},
				{"in", `{"level":{"$in":["it's urgent","medium"]}}`, []int64{3, 5}},
				{"nin", `{"level":{"$nin":["low","high"]}}`, []int64{3, 5}},
				{"null", `{"level":{"$null":true}}`, []int64{2}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					assert.Equal(t, tc.want, filteredNs(t, res, tc.filter, n))
				})
			}
		})
		t.Run("refused", func(t *testing.T) {
			for _, tc := range []struct {
				name, filter string
				code         core.Code
			}{
				{"eq of no label", `{"level":"nope"}`, filter.ECodeInvalidEnumValue},
				{"in of no label", `{"level":{"$in":["low","nope"]}}`, filter.ECodeInvalidEnumValue},
				{"range", `{"level":{"$gt":"low"}}`, filter.ECodeInvalidOperator},
				{"pattern", `{"level":{"$like":"l%"}}`, filter.ECodeInvalidOperator},
			} {
				t.Run(tc.name, func(t *testing.T) {
					_, err := res.ParseListInput(quarry.ListInput{Filter: tc.filter})
					requireParseCode(t, err, tc.code)
				})
			}
		})
		t.Run("facet", func(t *testing.T) {
			req, err := res.ParseListInput(quarry.ListInput{Facets: []string{"level"}, PageSize: len(held)})
			require.NoError(t, err)
			page := listPage(t, res, req, quarry.Scope{})
			want := []filter.FacetBucket{{Key: "low", Count: 2}, {Key: "high", Count: 2}, {Key: "medium", Count: 1}, {Key: "it's urgent", Count: 1}}
			assert.Equal(t, map[string][]filter.FacetBucket{"level": want}, page.Facets)
		})
		// Last: it changes rows the other subtests read.
		t.Run("writes", func(t *testing.T) {
			label, err := res.ParsePatch([]byte(`[{"op":"replace","path":"/level","value":"it's urgent"}]`))
			require.NoError(t, err)
			result, err := res.Update(t.Context(), label, quarry.ByIDs(int64(1), int64(4)), quarry.Scope{}, quarry.SkipUnchanged())
			require.NoError(t, err)
			require.Len(t, result.Changed, 2)
			for _, r := range result.Changed {
				require.NotNil(t, r.Level, "row %d", r.N)
				assert.Equal(t, "it's urgent", *r.Level, "row %d", r.N)
			}
			cleared, err := res.ParseMergePatch([]byte(`{"level":null}`))
			require.NoError(t, err)
			_, err = res.Update(t.Context(), cleared, quarry.ByID(int64(0)), quarry.Scope{})
			require.NoError(t, err)
			assert.Equal(t, []int64{1, 3, 4}, filteredNs(t, res, `{"level":"it's urgent"}`, n))
			assert.Equal(t, []int64{0, 2}, filteredNs(t, res, `{"level":{"$null":true}}`, n))

			_, err = res.ParsePatch([]byte(`[{"op":"replace","path":"/level","value":"nope"}]`))
			assert.ErrorContains(t, err, `value "nope" is not one of`)
		})
	})
}

// relatedLevels holds owners' levels relation to the levels it relates:
// each owner's include in key order (want), its terms facet's buckets
// (buckets), a filter by a label and the refusal of one by no label.
func relatedLevels[T any](t *testing.T, owners *quarry.Resource[T], id func(T) int64, want map[string][]string, buckets []filter.FacetBucket) {
	t.Helper()
	req, err := owners.ParseListInput(quarry.ListInput{Include: []string{"levels"}, Facets: []string{"levels"}})
	require.NoError(t, err)
	page := listPage(t, owners, req, quarry.Scope{})
	assert.Equal(t, want, page.Relations["levels"], "each owner's levels in key order")
	assert.Equal(t, buckets, page.Facets["levels"], "buckets of one count in key order")
	assert.Equal(t, []int64{1}, filteredNs(t, owners, `{"levels":"it's urgent"}`, id))
	_, err = owners.ParseListInput(quarry.ListInput{Filter: `{"levels":"nope"}`})
	requireParseCode(t, err, filter.ECodeInvalidEnumValue)
}

// filteredNs lists res's rows a filter document selects, in key order, as
// n names them.
func filteredNs[T any](t *testing.T, res *quarry.Resource[T], doc string, n func(T) int64) []int64 {
	t.Helper()
	req, err := res.ParseListInput(quarry.ListInput{Filter: doc, PageSize: 100})
	require.NoError(t, err)
	page := listPage(t, res, req, quarry.Scope{})
	ns := make([]int64, len(page.Items))
	for i, row := range page.Items {
		ns[i] = n(row)
	}
	return ns
}
