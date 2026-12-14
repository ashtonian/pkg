//go:build integration

package corpus

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// patternRow is a row of pt_rows: text a pattern, a substring or a search
// matches.
type patternRow struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,search"`
}

// patternRows is the resource of pt_rows on b under opts, holding a row
// per text. PostgreSQL's columns take pg_c_utf8, which lower-cases every
// letter as `$ilike` does elsewhere.
func patternRows(t *testing.T, b sqlBackend, texts map[string]string, opts ...core.Option) *quarry.Resource[patternRow] {
	t.Helper()
	b = b.with(collation(filter.CollationPgCUTF8))
	p, db := b.open(t)
	var rows [][]any
	for id, text := range texts {
		rows = append(rows, []any{id, text})
	}
	b.load(t, db, sqlTable{name: "pt_rows", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[string]("name").required(),
	}}, rows)
	r := quarry.MustNew[patternRow](p, "pt_rows", quarry.Global(), quarry.ParserOptions(opts...))
	return r
}

// patternFilter is the filter parameter of name's op over text.
func patternFilter(t *testing.T, op filter.FilterOperator, text string) url.Values {
	t.Helper()
	doc, err := json.Marshal(map[string]any{"name": map[string]string{"$" + string(op): text}})
	require.NoError(t, err)
	q := url.Values{filter.ParamFilter: {string(doc)}}
	return q
}

// patternRowIDs is the ids a list of q reads.
func patternRowIDs(t *testing.T, r *quarry.Resource[patternRow], q url.Values) []string {
	t.Helper()
	req, err := r.ParseList(q)
	require.NoError(t, err)
	page := listPage(t, r, req, quarry.Scope{})
	ids := sortedIDs(page.Items, func(row patternRow) string { return row.ID })
	return ids
}

// requirePatternTooLong requires err to be the E2073 a text past
// MaxPatternLength is, naming the field or parameter detail names.
func requirePatternTooLong(t *testing.T, err error, detail, name string) {
	t.Helper()
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v is no Error", err)
	assert.Equal(t, core.CodeValueTypeMismatch.String(), pe.Code, pe.Message)
	assert.Equal(t, name, pe.Details[detail])
}

// A $like, $ilike and $contains operand and a search term of
// MaxPatternLength characters run on every engine, however SQL renders
// them: `*` SQLite's GLOB writes in 3 bytes and `Ⱥ` that lower-cases from
// 2 bytes to 3. One character more is refused at parse with E2073, so no
// engine is handed a pattern it cannot match.
func patternLengthAtTheBound(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		limit := core.DefaultConfig().MaxPatternLength
		stars, folds := strings.Repeat("*", limit), strings.Repeat("Ⱥ", limit)
		r := patternRows(t, b, map[string]string{
			"stars": stars,
			"folds": strings.Repeat("ⱥ", limit),
			"short": "*Ⱥ",
		})

		for _, tt := range []struct {
			op   filter.FilterOperator
			text string
			want []string
		}{
			{filter.OpLike, stars, []string{"stars"}},
			{filter.OpILike, folds, []string{"folds"}},
			{filter.OpContains, stars, []string{"stars"}},
		} {
			assert.Equal(t, tt.want, patternRowIDs(t, r, patternFilter(t, tt.op, tt.text)), "$%s of %d characters", tt.op, limit)
			_, err := r.ParseList(patternFilter(t, tt.op, tt.text+"*"))
			requirePatternTooLong(t, err, core.DetailField, "name")
		}
		assert.Equal(t, []string{"folds"}, patternRowIDs(t, r, url.Values{filter.ParamSearch: {folds}}))
		_, err := r.ParseList(url.Values{filter.ParamSearch: {folds + "Ⱥ"}})
		requirePatternTooLong(t, err, core.DetailParameter, filter.ParamSearch)
	})
}

// The longest pattern a configuration takes (core.ParserConfig.Validate),
// 12,500 characters of 4 bytes, renders as the longest SQLite matches,
// 50,000 bytes, and runs as `$like` (GLOB) and `$ilike` (LIKE over folded
// text).
func patternLengthAtTheConfiguredMaximum(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		const longest = 12500
		wide := strings.Repeat("𐐀", longest)
		r := patternRows(t, b, map[string]string{"wide": wide, "short": "𐐀"}, core.WithMaxPatternLength(longest))

		assert.Equal(t, []string{"wide"}, patternRowIDs(t, r, patternFilter(t, filter.OpLike, wide)))
		assert.Equal(t, []string{"wide"}, patternRowIDs(t, r, patternFilter(t, filter.OpILike, strings.Repeat("𐐨", longest))))
	})
}
