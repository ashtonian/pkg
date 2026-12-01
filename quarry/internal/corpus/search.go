//go:build integration

package corpus

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// searchedItem is a row a search matches by its name or its note; the
// name may be NULL.
type searchedItem struct {
	ID   string  `json:"id"   db:"id"   quarry:"filter,sort"`
	Name *string `json:"name" db:"name" quarry:"search"`
	Note string  `json:"note" db:"note" quarry:"search"`
}

func searchedItemID(i searchedItem) string { return i.ID }

// searchedItems loads rows into a fresh database on b and builds the
// resource searching them.
func searchedItems(t *testing.T, b sqlBackend, rows [][]any, opts ...quarry.ResourceOption) (*quarry.Resource[searchedItem], error) {
	t.Helper()
	p, db := b.open(t)
	b.load(t, db, sqlTable{name: "searched", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id"), column[*string]("name"), column[string]("note"),
	}}, rows)
	items, err := quarry.New[searchedItem](p, "searched", opts...)
	return items, err
}

// searchIDs lists the ids of the rows query matches, in id order, and
// requires the count to agree with the page.
func searchIDs(t *testing.T, items *quarry.Resource[searchedItem], query string) []string {
	t.Helper()
	req, err := items.ParseList(url.Values{filter.ParamSearch: {query}, filter.ParamSort: {"id"}, filter.ParamPageSize: {"100"}, filter.ParamIncludeTotal: {"exact"}})
	require.NoError(t, err)
	page, err := items.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err, query)
	ids := quarrytest.ItemIDs(page.Items, searchedItemID)
	require.NotNil(t, page.PageInfo.TotalCount, query)
	assert.Equal(t, int64(len(ids)), *page.PageInfo.TotalCount, "%q: the count is the page's population", query)
	return ids
}

// substringRows hold the text the substring cases search: a name or a
// note, a NULL name, and LIKE's metacharacters as text.
func substringRows() [][]any {
	rows := [][]any{
		{"s1", "cordless drill", ""},
		{"s2", "Éclair", ""},
		{"s3", "50% off", ""},
		{"s4", "a_b", ""},
		{"s5", `back\slash`, ""},
		{"s6", nil, ""},
		{"s7", "hammer", "Cordless"},
		{"s8", nil, "drill press"},
	}
	return rows
}

// substringCase is a query and the rows it finds, on every engine.
type substringCase struct {
	query string
	ids   []string
}

// substringCases are the queries #503's decision tabulates, on "cordless
// drill" and "Éclair", and LIKE's metacharacters matching themselves.
func substringCases() []substringCase {
	cases := []substringCase{
		{query: "cordless drill", ids: []string{"s1"}},
		{query: "CORDLESS", ids: []string{"s1", "s7"}},
		{query: "drill cordless"},
		{query: "drills"},
		{query: "dril", ids: []string{"s1", "s8"}},
		{query: "rill", ids: []string{"s1", "s8"}},
		{query: "éclair", ids: []string{"s2"}},
		{query: "ÉCLAIR", ids: []string{"s2"}},
		{query: "press", ids: []string{"s8"}},
		{query: "50%", ids: []string{"s3"}},
		{query: "%", ids: []string{"s3"}},
		{query: "_", ids: []string{"s4"}},
		{query: "a%b"},
		{query: `\`, ids: []string{"s5"}},
		{query: `k\s`, ids: []string{"s5"}},
	}
	return cases
}

// Substring search answers alike on every engine: case folded, a part of
// a word found, words never reordered or stemmed, LIKE's metacharacters
// matching themselves, a NULL field matching nothing, and a match in any
// searched field.
func searchSubstring(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		items, err := searchedItems(t, b, substringRows())
		require.NoError(t, err)
		for _, c := range substringCases() {
			t.Run(c.query, func(t *testing.T) {
				ids := searchIDs(t, items, c.query)
				assert.Equal(t, c.ids, nonNil(c.ids, ids))
			})
		}
	})
}

// nonNil is got with nil for empty when want is nil, so a case that finds
// nothing compares whatever the page held.
func nonNil(want, got []string) []string {
	if want == nil && len(got) == 0 {
		return nil
	}
	return got
}

// searchFoldRows are text whose case folds differ by collation outside
// ASCII.
func searchFoldRows() [][]any {
	rows := [][]any{
		{"f1", "İstanbul", ""},
		{"f2", "istanbul", ""},
		{"f3", "ΟΔΟΣ", ""},
		{"f4", "οδος", ""},
		{"f5", "STRAẞE", ""},
		{"f6", "straße", ""},
		{"f7", "ſtar", ""},
		{"f8", "\u212aelvin", ""},
		{"f9", "kelvin", ""},
		{"f10", "Éclair", ""},
	}
	return rows
}

// searchCollation is a collation PostgreSQL's searched columns are
// declared with, by its SQL name: PostgreSQL's ILIKE folds by the column's
// collation, where every other engine folds as Go does.
type searchCollation struct {
	name   string
	option sqlBackendOption
}

// The collations whose folds the fold cases state: the database's default
// (the corpus server's en_US.utf8), the two quarry orders text by, and
// ICU's root locale.
const (
	defaultCollation = ""
	icuCollation     = `"und-x-icu"`
)

func searchCollations() []searchCollation {
	collations := []searchCollation{
		{name: defaultCollation, option: func(*sqlBackend) {}},
		{name: filter.CollationPgCUTF8.String(), option: collation(filter.CollationPgCUTF8)},
		{name: filter.CollationC.String(), option: collation(filter.CollationC)},
		{name: icuCollation, option: on(Postgres, storing(core.FieldTypeString, "TEXT COLLATE "+icuCollation))},
	}
	return collations
}

// searchFoldCase is a query outside ASCII and the rows it finds: ids on
// every engine, and under, by collation, what PostgreSQL finds where the
// searched columns' collation folds otherwise.
type searchFoldCase struct {
	query string
	ids   []string
	under map[string][]string
}

// idsOn are the rows c finds on an engine of kind k, its text columns
// declared with the named collation on PostgreSQL.
func (c searchFoldCase) idsOn(k Kind, collation string) []string {
	ids, differs := c.under[collation]
	if k == Postgres && differs {
		return ids
	}
	return c.ids
}

// searchFoldCases are the queries whose answer depends on the fold: dotted
// capital I, medial and final sigma, the sharp s and its capital, the long
// s, the Kelvin sign, and a Latin-1 letter. "C" lower-cases ASCII letters
// alone; ICU lower-cases by Unicode's full, context-sensitive mapping, "İ"
// to "i̇" (i and a combining dot) and a final "Σ" to "ς".
func searchFoldCases() []searchFoldCase {
	c := filter.CollationC.String()
	cases := []searchFoldCase{
		{query: "istanbul", ids: []string{"f1", "f2"}, under: map[string][]string{c: {"f2"}, icuCollation: {"f2"}}},
		{query: "İSTANBUL", ids: []string{"f1", "f2"}, under: map[string][]string{c: {"f1"}, icuCollation: {"f1"}}},
		{query: "οδοσ", ids: []string{"f3"}, under: map[string][]string{c: nil, icuCollation: nil}},
		{query: "οδος", ids: []string{"f4"}, under: map[string][]string{icuCollation: {"f3", "f4"}}},
		{query: "straße", ids: []string{"f5", "f6"}, under: map[string][]string{c: {"f6"}}},
		{query: "star"},
		{query: "kelvin", ids: []string{"f8", "f9"}, under: map[string][]string{c: {"f9"}}},
		{query: "éclair", ids: []string{"f10"}, under: map[string][]string{c: nil}},
	}
	return cases
}

// Search folds as `$ilike` does on each engine: Go's and SQLite's
// quarry_fold by Unicode's simple lower-case mapping, CockroachDB by Go's
// lower(), PostgreSQL's ILIKE by the searched column's collation, which the
// case declares with each of searchCollations. docs/capabilities.md renders
// what each finds.
func searchFolds(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		if b.engine != Postgres {
			runSearchFolds(t, b, defaultCollation)
			return
		}
		for _, c := range searchCollations() {
			t.Run("collation "+cmp.Or(c.name, "default"), func(t *testing.T) {
				runSearchFolds(t, b.with(c.option), c.name)
			})
		}
	})
}

// runSearchFolds runs the fold cases on b, its text columns declared with
// the named collation on PostgreSQL.
func runSearchFolds(t *testing.T, b sqlBackend, collation string) {
	t.Helper()
	items, err := searchedItems(t, b, searchFoldRows())
	require.NoError(t, err)
	for _, c := range searchFoldCases() {
		t.Run(c.query, func(t *testing.T) {
			want := c.idsOn(b.engine, collation)
			ids := searchIDs(t, items, c.query)
			assert.Equal(t, want, nonNil(want, ids))
		})
	}
}

// languageRows are what stemmed search reads: "drill" and its plural, and
// a word holding "rill" as its part.
func languageRows() [][]any {
	rows := [][]any{
		{"l1", "cordless drill", ""},
		{"l2", "two drills", ""},
		{"l3", "trill", ""},
	}
	return rows
}

// Stemmed full-text search matches words by their stems, every query word
// in any order, on the engines that have it, and is refused where the
// resource is built on the others.
func searchLanguage(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		items, err := searchedItems(t, b, languageRows(), quarry.SearchLanguage("english"))
		if !b.supports(LanguageSearch) {
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			return
		}
		require.NoError(t, err)
		for _, c := range []substringCase{
			{query: "drills", ids: []string{"l1", "l2"}},
			{query: "drill cordless", ids: []string{"l1"}},
			{query: "rill"},
		} {
			t.Run(c.query, func(t *testing.T) {
				ids := searchIDs(t, items, c.query)
				assert.Equal(t, c.ids, nonNil(c.ids, ids))
			})
		}
	})
}

// languageSearchCalls builds widgets that search stemmed English, and
// lists and facets what "gammas" finds: "gamma", by its stem.
func languageSearchCalls(t *testing.T, b sqlBackend) []call {
	p, _ := loadWidgets(t, b)
	widgets, err := newWidgets(p, quarry.SearchLanguage("english"))
	if err != nil {
		calls := []call{{"New", err}}
		return calls
	}
	scope := quarry.Scope{Tenant: "t1"}
	req, err := widgets.ParseList(url.Values{filter.ParamSearch: {"gammas"}})
	require.NoError(t, err)
	page, listErr := widgets.List(t.Context(), req, scope)
	if listErr == nil {
		assert.Equal(t, []string{"w3"}, quarrytest.ItemIDs(page.Items, widgetID))
	}
	facets, err := widgets.ParseFacets(url.Values{filter.ParamSearch: {"gammas"}, filter.ParamFacets: {"name"}})
	require.NoError(t, err)
	buckets, facetsErr := widgets.Facets(t.Context(), facets, scope)
	if facetsErr == nil {
		assert.Equal(t, map[string][]filter.FacetBucket{"name": {{Key: "gamma", Count: 1}}}, buckets)
	}
	calls := []call{{"New", nil}, {"List", listErr}, {"Facets", facetsErr}}
	return calls
}

// searchFoldCell names the rows ids are by their texts, for the guide's
// table.
func searchFoldCell(ids []string) string {
	texts := map[string]string{}
	for _, row := range searchFoldRows() {
		id, _ := row[0].(string)
		text, _ := row[1].(string)
		texts[id] = text
	}
	if len(ids) == 0 {
		return "none"
	}
	found := make([]string, len(ids))
	for i, id := range ids {
		found[i] = "`" + texts[id] + "`"
	}
	slices.Sort(found)
	cell := strings.Join(found, ", ")
	return cell
}
