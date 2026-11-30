//go:build unit

package quarry_test

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
)

type bareNote struct {
	ID        int64     `json:"id"         db:"id"         quarry:"filter,sort"`
	Title     string    `json:"title"      db:"title"      quarry:"filter,search,patch,facet" facet:"terms"`
	Slug      string    `json:"slug"       db:"slug"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// requireUnsupported asserts err is the bare provider's refusal of
// capability for the notes resource, before any request reached its
// executor.
func requireUnsupported(t *testing.T, err error, capability string) {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrUnsupported)
	require.NotErrorIs(t, err, providertest.ErrNoDatabase)
	unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
	require.True(t, ok)
	assert.Equal(t, "bare", unsupported.Provider)
	assert.Equal(t, capability, unsupported.Capability)
	require.EqualError(t, err, "quarry: notes: the bare provider does not support "+capability)
}

// A provider that compiles no SQL and supports none of what a provider may
// lack refuses each such operation before its executor sees a request, and
// hands every other request to the executor: the bare provider's fails
// with ErrNoDatabase.
func TestCapabilities_RefusedBeforeTheExecutor(t *testing.T) {
	bare := providertest.Bare("bare")

	_, err := quarry.New[bareNote](bare, "notes", quarry.ReadExpr("slug", quarry.SQL("lower(title)")))
	requireUnsupported(t, err, "computed columns")
	_, err = quarry.New[bareNote](bare, "notes", quarry.SearchLanguage("english"))
	requireUnsupported(t, err, "language search")

	notes, err := quarry.New[bareNote](bare, "notes")
	require.NoError(t, err)
	assert.Nil(t, notes.Columns(), "no projection without a dialect")
	patch, err := notes.ParseMergePatch([]byte(`{"title":"x"}`))
	require.NoError(t, err)
	search, err := notes.ParseList(url.Values{"search": {"x"}})
	require.NoError(t, err)
	facets, err := notes.ParseFacets(url.Values{"facets": {"title"}})
	require.NoError(t, err)

	t.Run("operations", func(t *testing.T) {
		ctx := t.Context()
		_, err := notes.Query(ctx, quarry.Statement{SQL: "SELECT 1"})
		requireUnsupported(t, err, "Query")
		_, err = notes.Update(ctx, patch, quarry.ByID(int64(1)), quarry.Scope{}, quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"))
		requireUnsupported(t, err, "StampSQL")
		_, err = notes.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: patch}}, quarry.Scope{}, quarry.UpdateBatchLimits{}, quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"))
		requireUnsupported(t, err, "StampSQL")
	})

	t.Run("SQL builders", func(t *testing.T) {
		_, err := notes.BuildList(nil, quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildFacets(facets, quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.IncludeQueries(&quarry.ListPlan{}, []quarry.Key{{int64(1)}})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.Page(nil, &quarry.ListPlan{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.PagePointers(nil, &quarry.ListPlan{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.ListQuery()
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildUpdate(patch, quarry.ByID(int64(1)), quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: patch}}, quarry.Scope{}, quarry.UpdateBatchLimits{})
		requireUnsupported(t, err, "SQL builders")
	})

	t.Run("requests the executor runs", func(t *testing.T) {
		ctx := t.Context()
		_, err := notes.List(ctx, nil, quarry.Scope{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase)
		_, err = notes.List(ctx, search, quarry.Scope{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase, "every provider searches by substring")
		_, err = notes.Facets(ctx, search, quarry.Scope{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase)
		_, err = notes.Facets(ctx, facets, quarry.Scope{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase)
		_, err = notes.Update(ctx, patch, quarry.ByID(int64(1)), quarry.Scope{}, quarry.Stamp("updated_at", time.Unix(1, 0)))
		require.ErrorIs(t, err, providertest.ErrNoDatabase)
		_, err = notes.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: patch}}, quarry.Scope{}, quarry.UpdateBatchLimits{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase)

		scoped, err := notes.In(quarry.NewTx(backend.Transaction{Provider: "bare"}))
		require.NoError(t, err)
		_, err = scoped.List(ctx, nil, quarry.Scope{})
		require.ErrorIs(t, err, providertest.ErrNoDatabase)
	})
}

// A SQL provider supports every operation a provider may lack that its
// dialect compiles: SQLite has no stemmed full-text search.
func TestCapabilities_SQLProvidersSupportEvery(t *testing.T) {
	assert.Equal(t, "SQL builders, Query, language search, computed columns, StampSQL", backend.AllCapabilities.String())
	assert.Equal(t, "no capability", backend.Capabilities(0).String())
	notes, err := quarry.New[bareNote](onSQLite, "notes", quarry.ReadExpr("slug", quarry.SQL("lower(title)")))
	require.NoError(t, err)
	_, err = notes.ListQuery()
	require.NoError(t, err)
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
		opts     []quarry.ResourceOption
		mode     filter.SearchMode
		language string
	}{
		{name: "substring by default", provider: onPostgres, mode: filter.SearchModeSubstring},
		{name: "language on PostgreSQL", provider: onPostgres, opts: []quarry.ResourceOption{quarry.SearchLanguage("english")}, mode: filter.SearchModeLanguage, language: "english"},
		{name: "language on CockroachDB", provider: onCockroach, opts: []quarry.ResourceOption{quarry.SearchLanguage("pg_catalog.simple")}, mode: filter.SearchModeLanguage, language: "pg_catalog.simple"},
		{name: "the last mode wins", provider: onPostgres, opts: []quarry.ResourceOption{quarry.SearchLanguage("english"), quarry.SearchSubstring()}, mode: filter.SearchModeSubstring},
		{name: "a customization after the option", provider: onPostgres, opts: []quarry.ResourceOption{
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
