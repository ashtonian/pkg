//go:build integration

package corpus

import (
	"database/sql"
	"errors"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/dbtest"
	"github.com/ashtonian/pkg/parse/patch"
)

// A target key compared case-insensitively names one row by several
// spellings: "ABC" is the row "abc". Its relation's writes and reads take a
// spelling as the row it names, and each case runs on every column type
// that compares so (spellingShapes).

// spellingOwner and spellingTag are the rows a case-insensitive target key
// relates: an owner pairs tags through a junction.
type spellingOwner struct {
	ID string `json:"id" db:"id" parse:"filter,sort"`
}

type spellingTag struct {
	ID string `json:"id" db:"id" parse:"filter,sort"`
}

// spellingNote belongs to a spellingTag by its tag_id.
type spellingNote struct {
	ID    string `json:"id" db:"id" parse:"filter,sort"`
	TagID string `json:"tag_id" db:"tag_id"`
}

// spellingShape is the type of a case-insensitive target key column and
// of the junction's column pairing it, which compares as the key does or
// byte for byte. joins is whether the relation's join of the two takes a
// spelling otherwise than the row's as the row: PostgreSQL compares citext
// with text as text. countsRows is whether a read's cap counts each row an
// owner pairs once however many spellings the junction holds of it, as
// SQLite's reads and a PostgreSQL citext junction's DISTINCT do; a DISTINCT
// by code point counts each spelling, as CockroachDB's does, which reads a
// key as a STRING. refused is the SQLSTATE the database refuses the
// relation's reads, replaces and removes with, where it compares the key's
// type with no junction column's.
type spellingShape struct {
	name, key, pair   string
	joins, countsRows bool
	refused           string
}

// spellingShapes are the case-insensitive keys engine has, with the
// junction column of the key's type and of plain text: citext and an ICU
// collation of no case on PostgreSQL (spellingTypes), NOCASE on SQLite,
// and on CockroachDB CITEXT and the collation of no case und-u-ks-level2,
// which it compares with no STRING (22023).
func spellingShapes(engine Kind) []spellingShape {
	if engine == SQLite {
		nocase := []spellingShape{
			{name: "a NOCASE key over a TEXT junction", key: "TEXT COLLATE NOCASE", pair: "TEXT", joins: true, countsRows: true},
			{name: "a NOCASE key over a NOCASE junction", key: "TEXT COLLATE NOCASE", pair: "TEXT COLLATE NOCASE", joins: true, countsRows: true},
		}
		return nocase
	}
	if engine == Cockroach {
		cockroach := []spellingShape{
			{name: "a CITEXT key over a CITEXT junction", key: "CITEXT", pair: "CITEXT", joins: true},
			{name: "a CITEXT key over a STRING junction", key: "CITEXT", pair: "STRING", refused: "22023"},
			{name: "a key of no case over a junction of no case", key: `STRING COLLATE "und-u-ks-level2"`, pair: `STRING COLLATE "und-u-ks-level2"`, joins: true},
		}
		return cockroach
	}
	postgres := []spellingShape{
		{name: "a citext key over a citext junction", key: "citext", pair: "citext", joins: true, countsRows: true},
		{name: "a citext key over a text junction", key: "citext", pair: "TEXT"},
		{name: "a key of no case over a junction of no case", key: "TEXT COLLATE no_case", pair: "TEXT COLLATE no_case", joins: true},
	}
	return postgres
}

// spellingTypes creates in db, a database of b, the types spellingShapes
// names: on PostgreSQL the citext extension and the collation no_case.
// CockroachDB has both of its own.
func spellingTypes(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	if b.engine == Postgres {
		dbtest.Exec(t, db, `CREATE EXTENSION IF NOT EXISTS citext SCHEMA public`,
			`CREATE COLLATION no_case (provider = icu, locale = 'und-u-ks-level2', deterministic = false)`)
	}
}

// spellingPairs are owner's pairs in table, each target as its column
// holds it, byte for byte, in code point order.
func spellingPairs(t *testing.T, b sqlBackend, db *sql.DB, table, owner string) []string {
	t.Helper()
	q := b.dialect.QuoteIdent
	pairs := dbtest.QueryRows[string](t, db, "SELECT CAST("+q("tag_id")+" AS TEXT) FROM "+q(table)+
		" WHERE "+q("owner_id")+" = "+b.dialect.Placeholder(1)+" ORDER BY "+b.dialect.CodePointOrder("CAST("+q("tag_id")+" AS TEXT)"), owner)
	return pairs
}

// spellingPairMark is the mark column of owner's one pair spelled key in
// table, byte for byte, "" where it is NULL. A case marks the pairs it
// loads, and parse writes a pair's owner and target columns alone, so a
// pair a statement deleted and inserted again holds no mark.
func spellingPairMark(t *testing.T, b sqlBackend, db *sql.DB, table, owner, key string) string {
	t.Helper()
	q := b.dialect.QuoteIdent
	marks := dbtest.QueryRows[sql.NullString](t, db, "SELECT "+q("mark")+" FROM "+q(table)+" WHERE "+q("owner_id")+" = "+b.dialect.Placeholder(1)+
		" AND "+b.dialect.CodePointOrder("CAST("+q("tag_id")+" AS TEXT)")+" = "+b.dialect.Placeholder(2), owner, key)
	require.Len(t, marks, 1, "%s holds one pair of %s spelled %q", table, owner, key)
	mark := marks[0].String
	return mark
}

// listOf lists r's rows under the request values give, for its error
// alone.
func listOf[T any](t *testing.T, r *parse.Resource[T]) func(url.Values) error {
	list := func(values url.Values) error {
		req, err := r.ParseList(values)
		require.NoError(t, err)
		_, err = r.List(t.Context(), req, parse.Scope{})
		return err
	}
	return list
}

// assertRefused asserts err is the database's refusal with SQLSTATE code.
func assertRefused(t *testing.T, err error, code, msg string) {
	t.Helper()
	refusal, ok := errors.AsType[sqlStateError](err)
	require.True(t, ok, "%s: %v", msg, err)
	assert.Equal(t, code, refusal.SQLState(), "%s: %v", msg, err)
}

// A junction written outside parse, or by an older version, may spell a
// target row's key otherwise than the row does ("ABC" for "abc"), and one
// row twice ("ABC" and "Abc"). An include, an expansion and a belongs-to's
// expansion name each row its spellings join by the row's own key, once an
// owner. Where the cap counts rows (spellingShape.countsRows) they are
// exact; where it counts spellings, an owner's rows fall short of the cap
// while the owner is reported truncated, and none is named twice. Facets
// bucket the pairs by the junction's spelling. Where the database compares
// the key's type with no junction column's (spellingShape.refused), it
// refuses every read of the relation. The memory provider compares keys
// byte for byte, so no spelling names another row there.
func relationReadsTargetKeySpellings(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, s := range spellingShapes(b.engine) {
			t.Run(s.name, func(t *testing.T) {
				p, db := b.open(t)
				spellingTypes(t, b, db)
				text := func(name string) sqlColumn {
					text := column[string](name).required()
					return text
				}
				b.load(t, db, sqlTable{name: "spelled_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"o1"}, {"o2"}, {"o3"}})
				b.load(t, db, sqlTable{name: "spelled_tags", key: []string{"id"}, columns: []sqlColumn{text("id").holding(b.engine, s.key)}}, [][]any{{"abc"}, {"def"}, {"ghi"}})
				// No unique index: one comparing as the key does would refuse
				// o1's second spelling of abc.
				b.load(t, db, sqlTable{name: "spelled_owner_tags", columns: []sqlColumn{text("owner_id"), text("tag_id").holding(b.engine, s.pair)}},
					[][]any{{"o1", "ABC"}, {"o1", "Abc"}, {"o1", "def"}, {"o2", "GHI"}, {"o3", "abc"}, {"o3", "def"}, {"o3", "ghi"}})
				b.load(t, db, sqlTable{name: "spelled_notes", key: []string{"id"}, columns: []sqlColumn{text("id"), text("tag_id").holding(b.engine, s.pair)}},
					[][]any{{"n1", "ABC"}, {"n2", "def"}, {"n3", "XYZ"}})
				owners := parse.MustResource[spellingOwner](p, "spelled_owners")
				tags := parse.MustResource[spellingTag](p, "spelled_tags")
				notes := parse.MustResource[spellingNote](p, "spelled_notes")
				owners.MustRelate("tags", parse.ManyToMany(tags, parse.Through("spelled_owner_tags", "owner_id", "tag_id"),
					parse.Includable(), parse.Facetable(), parse.Expandable(), parse.ExpandLimit(2)))
				notes.MustRelate("tag", parse.BelongsTo(tags, "tag_id", parse.Expandable()))

				if s.refused != "" {
					reads := []struct {
						name   string
						list   func(url.Values) error
						values url.Values
					}{
						{"the include", listOf(t, owners), url.Values{filter.ParamInclude: {"tags"}}},
						{"the expansion", listOf(t, owners), url.Values{filter.ParamExpand: {"tags"}}},
						{"the facet", listOf(t, owners), url.Values{filter.ParamFacets: {"tags"}}},
						{"the belongs-to's expansion", listOf(t, notes), url.Values{filter.ParamExpand: {"tag"}}},
					}
					for _, r := range reads {
						err := r.list(r.values)
						assertRefused(t, err, s.refused, r.name)
					}
					return
				}

				// Each owner's rows, uncapped and at a cap of two.
				all := map[string][]string{"o1": {"abc", "def"}, "o2": {"ghi"}, "o3": {"abc", "def", "ghi"}}
				capped := map[string][]string{"o1": {"abc", "def"}, "o2": {"ghi"}, "o3": {"abc", "def"}}
				truncated := []string{"o3"}
				rows := `{"abc":{"id":"abc"},"def":{"id":"def"},"ghi":{"id":"ghi"}}`
				noted, notedRows := map[string][]string{"n1": {"abc"}, "n2": {"def"}}, `{"abc":{"id":"abc"},"def":{"id":"def"}}`
				buckets := map[string]int64{"ABC": 1, "Abc": 1, "GHI": 1, "abc": 1, "def": 2, "ghi": 1}
				switch {
				case !s.joins:
					all, capped = map[string][]string{"o1": {"def"}, "o3": {"abc", "def", "ghi"}}, map[string][]string{"o1": {"def"}, "o3": {"abc", "def"}}
					rows = `{"abc":{"id":"abc"},"def":{"id":"def"}}`
					noted, notedRows = map[string][]string{"n2": {"def"}}, `{"def":{"id":"def"}}`
					buckets = map[string]int64{"abc": 1, "def": 2, "ghi": 1}
				case !s.countsRows:
					// o1's ABC and Abc spend the cap on abc, and def is past it.
					capped["o1"], truncated = []string{"abc"}, []string{"o1", "o3"}
				}

				list := func(values url.Values) expandedPage {
					t.Helper()
					req, err := owners.ParseList(values)
					require.NoError(t, err)
					expansion := encodedExpansion(t, listPage(t, owners, req, parse.Scope{}))
					return expansion
				}
				got := list(url.Values{filter.ParamInclude: {"tags"}, filter.ParamSort: {"id"}})
				assert.Equal(t, all, got.Relations["tags"], "the include names each row once, by its own key")
				assert.Empty(t, got.Truncated)

				got = list(url.Values{filter.ParamExpand: {"tags"}, filter.ParamSort: {"id"}})
				assert.Equal(t, capped, got.Relations["tags"], "the expansion names each row once, by its own key")
				assert.Equal(t, map[string][]string{"tags": truncated}, got.Truncated)
				assertExpanded(t, map[string]string{"tags": rows}, got)

				field := owners.FilterSchema().Fields["tags"]
				require.NotNil(t, field)
				include := b.includeOf(t, db, field, []core.Key{{"o1"}, {"o2"}, {"o3"}}, filter.WithMaxIncludePerRelation(2))
				assert.Equal(t, filter.IncludeRows{IDs: capped, Truncated: truncated}, include, "the include's cap is the expansion's")

				req, err := owners.ParseList(url.Values{filter.ParamFacets: {"tags"}})
				require.NoError(t, err)
				counts := map[string]int64{}
				for _, bucket := range listPage(t, owners, req, parse.Scope{}).Facets["tags"] {
					counts[bucket.Key] = bucket.Count
				}
				assert.Equal(t, buckets, counts, "the facet buckets the pairs by the junction's spelling")

				noteReq, err := notes.ParseList(url.Values{filter.ParamExpand: {"tag"}, filter.ParamSort: {"id"}})
				require.NoError(t, err)
				gotNotes := encodedExpansion(t, listPage(t, notes, noteReq, parse.Scope{}))
				assert.Equal(t, noted, gotNotes.Relations["tag"], "a belongs-to names its row by the row's own key")
				assertExpanded(t, map[string]string{"tag": notedRows}, gotNotes)
			})
		}
	})
}

// A membership change names target rows by their key, compared as the
// key's column compares it, so "ABC" names the row "abc" under a
// case-insensitive key: an add and a replace write the pair with the row's
// own key, a remove and a replace's removal reach the pairs of the rows
// the values name, whatever the junction's column compares, a replace
// leaves the pairs of the rows it keeps where they are, and a key no row
// has pairs nothing. Lists, includes and facets then read the pairs as
// written. Where the database compares the key's type with no junction
// column's (spellingShape.refused), an add still writes the row's own key,
// and the database refuses a replace and a remove. The memory provider
// compares keys byte for byte, so no spelling names another row there.
func relationWritesTargetKeySpelling(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, s := range spellingShapes(b.engine) {
			t.Run(s.name, func(t *testing.T) {
				p, db := b.open(t)
				spellingTypes(t, b, db)
				text := func(name string) sqlColumn {
					text := column[string](name).required()
					return text
				}
				b.load(t, db, sqlTable{name: "spelled_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"o1"}, {"o2"}, {"o3"}})
				b.load(t, db, sqlTable{name: "spelled_tags", key: []string{"id"}, columns: []sqlColumn{text("id").holding(b.engine, s.key)}}, [][]any{{"abc"}, {"def"}, {"ghi"}})
				b.load(t, db, sqlTable{name: "spelled_owner_tags", key: []string{"owner_id", "tag_id"},
					columns: []sqlColumn{text("owner_id"), text("tag_id").holding(b.engine, s.pair), column[string]("mark")}}, [][]any{{"o1", "abc", "loaded"}})
				owners := parse.MustResource[spellingOwner](p, "spelled_owners")
				tags := parse.MustResource[spellingTag](p, "spelled_tags")
				owners.MustRelate("tags", parse.ManyToMany(tags, parse.Through("spelled_owner_tags", "owner_id", "tag_id"),
					parse.Includable(), parse.Facetable(), parse.Writable()))
				update := func(id, body string, merge bool) error {
					t.Helper()
					var parsed *patch.ParsedPatch
					var err error
					if merge {
						parsed, err = owners.ParseMergePatch([]byte(body))
					} else {
						parsed, err = owners.ParsePatch([]byte(body))
					}
					require.NoError(t, err, body)
					_, err = owners.Update(t.Context(), parsed, parse.ByID(id), parse.Scope{})
					return err
				}
				apply := func(id, body string, merge bool) {
					t.Helper()
					err := update(id, body, merge)
					require.NoError(t, err, body)
				}
				pairs := func(owner string) []string {
					t.Helper()
					pairs := spellingPairs(t, b, db, "spelled_owner_tags", owner)
					return pairs
				}

				apply("o2", `[{"op":"add","path":"/tags","value":["ABC"]}]`, false)
				assert.Equal(t, []string{"abc"}, pairs("o2"), "an add writes the row's own key")
				if s.refused != "" {
					// An add reads the target rows alone; a replace and a
					// remove compare the junction's pairs with them.
					err := update("o1", `{"tags":["ABC","DEF"]}`, true)
					assertRefused(t, err, s.refused, "a replace")
					err = update("o1", `[{"op":"remove","path":"/tags","value":["ABC"]}]`, false)
					assertRefused(t, err, s.refused, "a remove")
					assert.Equal(t, []string{"abc"}, pairs("o1"), "a refused change leaves the owner's pairs as they were")
					apply("o3", `[{"op":"add","path":"/tags","value":["XYZ"]}]`, false)
					assert.Empty(t, pairs("o3"), "a key no row has pairs nothing")
					return
				}
				apply("o1", `{"tags":["ABC","DEF"]}`, true)
				assert.Equal(t, []string{"abc", "def"}, pairs("o1"), "a replace keeps the pair of the row it names and writes the row's key")
				assert.Equal(t, "loaded", spellingPairMark(t, b, db, "spelled_owner_tags", "o1", "abc"),
					"a replace leaves the pair of a row it keeps in place, neither deleted nor inserted again")
				apply("o1", `[{"op":"remove","path":"/tags","value":["ABC"]}]`, false)
				assert.Equal(t, []string{"def"}, pairs("o1"), "a remove reaches the pair of the row it names")
				apply("o3", `[{"op":"add","path":"/tags","value":["XYZ"]}]`, false)
				assert.Empty(t, pairs("o3"), "a key no row has pairs nothing")

				req, err := owners.ParseList(url.Values{filter.ParamInclude: {"tags"}, filter.ParamFacets: {"tags"}, filter.ParamSort: {"id"}})
				require.NoError(t, err)
				page := listPage(t, owners, req, parse.Scope{})
				got := encodedExpansion(t, page)
				assert.Equal(t, map[string][]string{"o1": {"def"}, "o2": {"abc"}}, got.Relations["tags"], "the include names the pairs as written")
				assert.Empty(t, got.Truncated)
				counts := map[string]int64{}
				for _, bucket := range page.Facets["tags"] {
					counts[bucket.Key] = bucket.Count
				}
				assert.Equal(t, map[string]int64{"abc": 1, "def": 1}, counts, "the facet buckets the pairs as written")
			})
		}
	})
}
