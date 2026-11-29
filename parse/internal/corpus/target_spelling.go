//go:build integration

package corpus

import (
	"database/sql"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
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

// spellingShape is the type of a case-insensitive target key column and
// of the junction's column pairing it, which compares as the key does or
// byte for byte.
type spellingShape struct {
	name, key, pair string
}

// spellingShapes are the case-insensitive keys engine has, with the
// junction column of the key's type and of plain text: citext and an ICU
// collation of no case on PostgreSQL (spellingTypes), NOCASE on SQLite.
func spellingShapes(engine Kind) []spellingShape {
	if engine == SQLite {
		nocase := []spellingShape{
			{name: "a NOCASE key over a TEXT junction", key: "TEXT COLLATE NOCASE", pair: "TEXT"},
			{name: "a NOCASE key over a NOCASE junction", key: "TEXT COLLATE NOCASE", pair: "TEXT COLLATE NOCASE"},
		}
		return nocase
	}
	postgres := []spellingShape{
		{name: "a citext key over a citext junction", key: "citext", pair: "citext"},
		{name: "a citext key over a text junction", key: "citext", pair: "TEXT"},
		{name: "a key of no case over a junction of no case", key: "TEXT COLLATE no_case", pair: "TEXT COLLATE no_case"},
	}
	return postgres
}

// spellingTypes creates in db, a database of b, the types spellingShapes
// names: on PostgreSQL the citext extension and the collation no_case.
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
	return dbtest.QueryRows[string](t, db, "SELECT CAST("+q("tag_id")+" AS TEXT) FROM "+q(table)+
		" WHERE "+q("owner_id")+" = "+b.dialect.Placeholder(1)+" ORDER BY "+b.dialect.CodePointOrder("CAST("+q("tag_id")+" AS TEXT)"), owner)
}

// spellingPairRow is where the database holds owner's one pair spelled
// key in table, byte for byte: its ctid on PostgreSQL, its rowid on
// SQLite. A statement that leaves the pair in place leaves it the same; a
// delete and an insert of it again moves it.
func spellingPairRow(t *testing.T, b sqlBackend, db *sql.DB, table, owner, key string) string {
	t.Helper()
	q := b.dialect.QuoteIdent
	address := "CAST(rowid AS TEXT)"
	if b.engine == Postgres {
		address = "ctid::text"
	}
	rows := dbtest.QueryRows[string](t, db, "SELECT "+address+" FROM "+q(table)+" WHERE "+q("owner_id")+" = "+b.dialect.Placeholder(1)+
		" AND "+b.dialect.CodePointOrder("CAST("+q("tag_id")+" AS TEXT)")+" = "+b.dialect.Placeholder(2), owner, key)
	require.Len(t, rows, 1, "%s holds one pair of %s spelled %q", table, owner, key)
	return rows[0]
}

// A membership change names target rows by their key, compared as the
// key's column compares it, so "ABC" names the row "abc" under a
// case-insensitive key: an add and a replace write the pair with the row's
// own key, a remove and a replace's removal reach the pairs of the rows
// the values name, whatever the junction's column compares, a replace
// leaves the pairs of the rows it keeps where they are, and a key no row
// has pairs nothing. Lists, includes and facets then read the pairs as
// written. The memory provider compares keys byte for byte, so no spelling
// names another row there.
func relationWritesTargetKeySpelling(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, s := range spellingShapes(b.engine) {
			t.Run(s.name, func(t *testing.T) {
				p, db := b.open(t)
				spellingTypes(t, b, db)
				text := func(name string) sqlColumn { return column[string](name).required() }
				b.load(t, db, sqlTable{name: "spelled_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"o1"}, {"o2"}, {"o3"}})
				b.load(t, db, sqlTable{name: "spelled_tags", key: []string{"id"}, columns: []sqlColumn{text("id").holding(b.engine, s.key)}}, [][]any{{"abc"}, {"def"}, {"ghi"}})
				b.load(t, db, sqlTable{name: "spelled_owner_tags", key: []string{"owner_id", "tag_id"},
					columns: []sqlColumn{text("owner_id"), text("tag_id").holding(b.engine, s.pair)}}, [][]any{{"o1", "abc"}})
				owners := parse.MustResource[spellingOwner](p, "spelled_owners")
				tags := parse.MustResource[spellingTag](p, "spelled_tags")
				owners.MustRelate("tags", parse.ManyToMany(tags, parse.Through("spelled_owner_tags", "owner_id", "tag_id"),
					parse.Includable(), parse.Facetable(), parse.Writable()))
				apply := func(id, body string, merge bool) {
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
					require.NoError(t, err, body)
				}
				pairs := func(owner string) []string {
					t.Helper()
					return spellingPairs(t, b, db, "spelled_owner_tags", owner)
				}

				apply("o2", `[{"op":"add","path":"/tags","value":["ABC"]}]`, false)
				assert.Equal(t, []string{"abc"}, pairs("o2"), "an add writes the row's own key")
				kept := spellingPairRow(t, b, db, "spelled_owner_tags", "o1", "abc")
				apply("o1", `{"tags":["ABC","DEF"]}`, true)
				assert.Equal(t, []string{"abc", "def"}, pairs("o1"), "a replace keeps the pair of the row it names and writes the row's key")
				assert.Equal(t, kept, spellingPairRow(t, b, db, "spelled_owner_tags", "o1", "abc"),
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
