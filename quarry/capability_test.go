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
		_, err = notes.List(ctx, search, quarry.Scope{})
		requireUnsupported(t, err, "search")
		_, err = notes.Facets(ctx, search, quarry.Scope{})
		requireUnsupported(t, err, "search")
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

// A SQL provider supports every operation a provider may lack.
func TestCapabilities_SQLProvidersSupportEvery(t *testing.T) {
	assert.Equal(t, "SQL builders, Query, search, computed columns, StampSQL", backend.AllCapabilities.String())
	assert.Equal(t, "no capability", backend.Capabilities(0).String())
	notes, err := quarry.New[bareNote](onSQLite, "notes", quarry.ReadExpr("slug", quarry.SQL("lower(title)")))
	require.NoError(t, err)
	_, err = notes.ListQuery()
	require.NoError(t, err)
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
