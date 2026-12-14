//go:build unit

package filter_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// patternSchema has a string field that takes every text operand and is
// searched by substring.
func patternSchema() (*filter.ResourceSchema, *filter.SearchSchema) {
	schema := &filter.ResourceSchema{
		Name:       "items",
		PrimaryKey: []string{"id"},
		Fields: map[string]*filter.FieldSchema{
			"name": {
				ExternalName: "name", Table: "items", Column: "name", DataType: core.FieldTypeString,
				AllowedOperators: []filter.FilterOperator{filter.OpEq, filter.OpLike, filter.OpILike, filter.OpContains},
			},
		},
		SystemFields: map[string]*filter.FieldSchema{
			"id": {ExternalName: "id", Table: "items", Column: "id", DataType: core.FieldTypeString, AllowedOperators: []filter.FilterOperator{filter.OpEq}},
		},
	}
	search := &filter.SearchSchema{Fields: []filter.SearchField{{Name: "name", Column: "name"}}}
	return schema, search
}

// operandFilter is a filter of name's op with text as its operand.
func operandFilter(t *testing.T, op filter.FilterOperator, text string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": map[string]string{"$" + string(op): text}})
	require.NoError(t, err)
	doc := string(body)
	return doc
}

// requireTooLong requires err to be the E2073 a text operand past the
// bound is, naming the field it is about or the list parameter.
func requireTooLong(t *testing.T, err error, detail, name string) {
	t.Helper()
	pe, ok := errors.AsType[*core.Error](err)
	require.True(t, ok, "%v is no Error", err)
	assert.Equal(t, filter.ECodeValueTypeMismatch.String(), pe.Code, pe.Message)
	assert.Equal(t, map[string]any{detail: name}, pe.Details)
	assert.Contains(t, pe.Message, "characters")
}

// A $like or $ilike pattern and a $contains substring are held to
// MaxPatternLength characters at parse, from a JSON filter and from flat
// parameters alike, whatever bytes each character takes or SQL renders
// it as: a pattern SQLite expands three bytes a character, or one that
// folding lengthens, is refused one character past the bound.
func TestMaxPatternLength_BoundsTextOperands(t *testing.T) {
	schema, _ := patternSchema()
	limit := core.DefaultConfig().MaxPatternLength
	require.Equal(t, 1024, limit)
	for _, op := range []filter.FilterOperator{filter.OpLike, filter.OpILike, filter.OpContains} {
		for _, char := range []string{"a", "*", "Ⱥ", "𐐀"} {
			t.Run(string(op)+" "+char, func(t *testing.T) {
				atTheBound := strings.Repeat(char, limit)
				_, err := filter.NewFilterParser(schema, nil).Parse(operandFilter(t, op, atTheBound))
				require.NoError(t, err)
				_, err = filter.NewFilterParser(schema, nil).Parse(operandFilter(t, op, atTheBound+char))
				requireTooLong(t, err, core.DetailField, "name")

				params := url.Values{"name_" + string(op): {atTheBound + char}}
				_, err = queryParams(t, schema).Parse(params)
				requireTooLong(t, err, core.DetailField, "name")
			})
		}
	}

	t.Run("an escape counts its backslash", func(t *testing.T) {
		escaped := strings.Repeat(`\%`, limit/2)
		_, err := filter.NewFilterParser(schema, nil).Parse(operandFilter(t, filter.OpLike, escaped))
		require.NoError(t, err)
		_, err = filter.NewFilterParser(schema, nil).Parse(operandFilter(t, filter.OpLike, escaped+`\%`))
		requireTooLong(t, err, core.DetailField, "name")
	})
	t.Run("the reported patterns", func(t *testing.T) {
		_, err := filter.NewFilterParser(schema, nil).Parse(operandFilter(t, filter.OpLike, strings.Repeat("*", 17000)))
		requireTooLong(t, err, core.DetailField, "name")
		_, err = filter.NewFilterParser(schema, nil).Parse(operandFilter(t, filter.OpILike, strings.Repeat("Ⱥ", 17000)))
		requireTooLong(t, err, core.DetailField, "name")
	})
	t.Run("configured", func(t *testing.T) {
		cfg := &core.ParserConfig{MaxPatternLength: 3}
		_, err := filter.NewFilterParser(schema, cfg).Parse(operandFilter(t, filter.OpLike, "%a%"))
		require.NoError(t, err)
		_, err = filter.NewFilterParser(schema, cfg).Parse(operandFilter(t, filter.OpLike, "%ab%"))
		requireTooLong(t, err, core.DetailField, "name")
		_, err = filter.NewFilterParser(schema, cfg).Parse(`{"name":"` + strings.Repeat("a", 10) + `"}`)
		require.NoError(t, err, "an equality is no pattern")
	})
}

// A search term is held to MaxPatternLength characters, refused with
// E2073 naming the search parameter, before a list composes.
func TestMaxPatternLength_BoundsSearch(t *testing.T) {
	schema, search := patternSchema()
	limit := core.DefaultConfig().MaxPatternLength
	atTheBound := strings.Repeat("Ⱥ", limit)

	require.NoError(t, filter.CheckSearchQuery(search, atTheBound, nil))
	requireTooLong(t, filter.CheckSearchQuery(search, atTheBound+"Ⱥ", nil), core.DetailParameter, filter.ParamSearch)
	renamed := &filter.SearchSchema{Fields: search.Fields, Param: "q"}
	requireTooLong(t, filter.CheckSearchQuery(renamed, atTheBound+"Ⱥ", nil), core.DetailParameter, "q")
	require.NoError(t, filter.CheckSearchQuery(search, atTheBound+"Ⱥ", &core.ParserConfig{MaxPatternLength: limit + 1}))

	for _, d := range []filter.Dialect{filter.SQLiteDialect{}, filter.PostgresDialect{}} {
		lq, err := filter.NewListQuery(schema, nil, d)
		require.NoError(t, err)
		lq = lq.WithSearchSchema(search)
		_, err = lq.Compose(filter.ListSearch(atTheBound))
		require.NoError(t, err)
		_, err = lq.Compose(filter.ListSearch(atTheBound + "Ⱥ"))
		requireTooLong(t, err, core.DetailParameter, filter.ParamSearch)
	}
}
