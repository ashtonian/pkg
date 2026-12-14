//go:build unit

package quarry_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

type bareNote struct {
	ID        int64     `json:"id"         db:"id"         quarry:"filter,sort"`
	Title     string    `json:"title"      db:"title"      quarry:"filter,search,patch,facet" facet:"terms"`
	Slug      string    `json:"slug"       db:"slug"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// SearchSubstring and SearchLanguage set the search schema's mode, the last
// one given winning, and a CustomizeSchemas function after them, and the
// schema document states it; New
// refuses a language search the provider has none of, a language that is
// no text search configuration name, and a mode on a resource that has no
// search fields.
func TestNew_SearchModes(t *testing.T) {
	onCockroach := providertest.Compile(filter.CockroachDialect{})
	tests := []struct {
		name     string
		provider *quarry.Provider
		opts     []quarry.Option
		mode     filter.SearchMode
		language string
	}{
		{name: "substring by default", provider: onPostgres, mode: filter.SearchModeSubstring},
		{name: "language on PostgreSQL", provider: onPostgres, opts: []quarry.Option{quarry.SearchLanguage("english")}, mode: filter.SearchModeLanguage, language: "english"},
		{name: "language on CockroachDB", provider: onCockroach, opts: []quarry.Option{quarry.SearchLanguage("pg_catalog.simple")}, mode: filter.SearchModeLanguage, language: "pg_catalog.simple"},
		{name: "the last mode wins", provider: onPostgres, opts: []quarry.Option{quarry.SearchLanguage("english"), quarry.SearchSubstring()}, mode: filter.SearchModeSubstring},
		{name: "a customization after the option", provider: onPostgres, opts: []quarry.Option{
			quarry.SearchLanguage("english"),
			quarry.CustomizeSchemas(func(s quarry.Schemas) error {
				s.Search.Language = "simple"
				return nil
			}),
		}, mode: filter.SearchModeLanguage, language: "simple"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notes, err := quarry.New[bareNote](tt.provider, "notes", tt.opts...)
			require.NoError(t, err)
			search := notes.SearchSchema()
			assert.Equal(t, tt.mode, search.Mode())
			assert.Equal(t, tt.language, search.Language)
			reg := quarry.NewSchemaRegistry()
			require.NoError(t, quarry.RegisterResource(reg, notes))
			doc := reg.SchemaFor("notes")
			require.NotNil(t, doc)
			require.NotNil(t, doc.Search)
			assert.Equal(t, tt.mode, doc.Search.Mode, "the schema document states the mode")
			assert.Equal(t, tt.language, doc.Search.Language)
		})
	}

	t.Run("language on SQLite", func(t *testing.T) {
		_, err := quarry.New[bareNote](onSQLite, "notes", quarry.SearchLanguage("english"))
		require.ErrorIs(t, err, quarry.ErrUnsupported)
		unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
		require.True(t, ok)
		assert.Equal(t, "language search", unsupported.Capability)
	})
	t.Run("language set by a customization on SQLite", func(t *testing.T) {
		_, err := quarry.New[bareNote](onSQLite, "notes", quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			s.Search.Language = "english"
			return nil
		}))
		require.ErrorIs(t, err, quarry.ErrUnsupported)
	})
	t.Run("a language that is no configuration name", func(t *testing.T) {
		_, err := quarry.New[bareNote](onPostgres, "notes", quarry.SearchLanguage("english') OR (1=1"))
		require.ErrorContains(t, err, "is not a text search configuration name")
	})
	t.Run("a mode without search fields", func(t *testing.T) {
		_, err := quarry.New[reading](onPostgres, "readings", quarry.SearchSubstring())
		require.ErrorContains(t, err, "a search mode is set, but no field is searchable")
	})
}

type reading struct {
	ID    int64   `json:"id"    db:"id"    quarry:"filter,sort"`
	Value float32 `json:"value" db:"value" quarry:"filter,facet" facet:"terms"`
}

// A provider whose dialect cannot key a facet the schema declares refuses
// the resource as it is built, naming the facet: CockroachDB renders no
// float32 key. The same resource builds on PostgreSQL.
func TestNew_RefusesFacetsTheDialectCannotKey(t *testing.T) {
	_, err := quarry.New[reading](providertest.Compile(filter.CockroachDialect{}), "readings")
	require.ErrorIs(t, err, quarry.ErrUnsupported)
	require.ErrorIs(t, err, filter.ErrUnsupportedDialect)
	unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "cockroachdb", unsupported.Provider)
	assert.Equal(t, "the facets the schema declares", unsupported.Capability)
	require.ErrorContains(t, err, "quarry: readings: the cockroachdb provider does not support the facets the schema declares: facet value: float32 values")

	_, err = quarry.New[reading](onPostgres, "readings")
	require.NoError(t, err)
}
