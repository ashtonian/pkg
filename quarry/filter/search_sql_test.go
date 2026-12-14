//go:build unit

package filter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An empty WHERE fragment is no condition: the search stands alone and its
// placeholders follow the arguments before it.
func TestAndSearch_AnEmptyFragmentIsNoCondition(t *testing.T) {
	schema := &SearchSchema{Fields: []SearchField{{Name: "name", Table: "items", Column: "name"}}}
	for _, where := range []string{"", "  "} {
		got, args, err := andSearch(schema, SQLiteDialect{}, where, nil, 2, "x")
		require.NoError(t, err)
		assert.NotContains(t, got, "()", "fragment %q", where)
		assert.Contains(t, got, "?3", "the search's placeholder follows the offset")
		assert.Len(t, args, 1)
	}
	got, _, err := andSearch(schema, SQLiteDialect{}, "a = 1 OR b = 2", nil, 0, "x")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(got, "((a = 1 OR b = 2) AND "), got)
}

// Substring search compiles per dialect: SQLite finds the query, folded in
// Go, in each field folded by quarry_fold, whose instr has no
// metacharacters; PostgreSQL and CockroachDB ILIKE the query escaped, so
// "50%_x" matches its own text and never a wildcard.
func TestSubstringSearch_CompilesPerDialect(t *testing.T) {
	schema := &SearchSchema{
		Fields: []SearchField{{Name: "name", Table: "items", Column: "name"}, {Name: "sku", Table: "items", Column: "sku"}},
	}
	tests := []struct {
		name    string
		dialect Dialect
		where   string
		arg     string
	}{
		{
			name: "SQLite", dialect: SQLiteDialect{},
			where: `((TRUE) AND (instr(quarry_fold("items"."name"), ?1) > 0 OR instr(quarry_fold("items"."sku"), ?2) > 0))`,
			arg:   "50%_x é",
		},
		{
			name: "PostgreSQL", dialect: PostgresDialect{},
			where: `((TRUE) AND ("items"."name" ILIKE $1 ESCAPE '\' OR "items"."sku" ILIKE $2 ESCAPE '\'))`,
			arg:   `%50\%\_X É%`,
		},
		{
			name: "CockroachDB", dialect: CockroachDialect{},
			where: `((TRUE) AND (lower(("items"."name")::STRING) LIKE $1 ESCAPE '\' OR lower(("items"."sku")::STRING) LIKE $2 ESCAPE '\'))`,
			arg:   `%50\%\_x é%`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			where, args, err := andSearch(schema, tt.dialect, "TRUE", nil, 0, "50%_X É")
			require.NoError(t, err)
			assert.Equal(t, tt.where, where)
			assert.Equal(t, []any{tt.arg, tt.arg}, args)
		})
	}
}

// SQLite has no stemmed full-text search: a schema with a Language is
// refused rather than searched by substring.
func TestLanguageSearch_SQLiteRefusesIt(t *testing.T) {
	schema := &SearchSchema{
		Fields:   []SearchField{{Name: "name", Table: "items", Column: "name"}},
		Language: "english",
	}
	_, _, err := andSearch(schema, SQLiteDialect{}, "TRUE", nil, 0, "drills")
	require.ErrorIs(t, err, ErrUnsupportedDialect)
	assert.False(t, SearchesLanguage(SQLiteDialect{}))
	assert.True(t, SearchesLanguage(PostgresDialect{}))
	assert.True(t, SearchesLanguage(CockroachDialect{}))
}

// The search language is interpolated into to_tsvector('…'); only a text
// search configuration name is accepted.
func TestSearchLanguageMustBeIdentifier(t *testing.T) {
	schema := &SearchSchema{
		Fields:   []SearchField{{Name: "name", Table: "items", Column: "name"}},
		Language: "english'); DROP TABLE items; --",
	}
	_, _, err := andSearch(schema, PostgresDialect{}, "TRUE", nil, 0, "q")
	if err == nil {
		t.Fatal("expected an error for a non-identifier language")
	}
	schema.Language = "pg_catalog.english"
	_, _, err = andSearch(schema, PostgresDialect{}, "TRUE", nil, 0, "q")
	if err != nil {
		t.Fatalf("qualified configuration name rejected: %v", err)
	}
}
