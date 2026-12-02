//go:build unit || concurrency

package quarry_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/providertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// onSQLite and onPostgres compile for SQLite and PostgreSQL without a
// database (providertest.Compile), for a test of what a resource parses
// and builds rather than of what its statements read.
var (
	onSQLite   = providertest.Compile(filter.SQLiteDialect{})   //nolint:gochecknoglobals // one compiling provider per dialect, which every test binds on
	onPostgres = providertest.Compile(filter.PostgresDialect{}) //nolint:gochecknoglobals // one compiling provider per dialect, which every test binds on
)

// computedDialect is a dialect the computed columns compile for, with its
// expressions.
type computedDialect struct {
	dialect                  filter.Dialect
	email, groupIDs, contact string
}

// computedDialects are the dialects the computed columns compile for, with
// each one's expressions.
func computedDialects() []computedDialect {
	dialects := []computedDialect{
		{filter.PostgresDialect{}, quarrytest.PgEmailExpr, quarrytest.PgGroupIDsExpr, quarrytest.PgContactExpr},
		{filter.SQLiteDialect{}, quarrytest.SqliteEmailExpr, quarrytest.SqliteGroupIDsExpr, quarrytest.SqliteContactExpr},
	}
	return dialects
}

// queryParams is filter.NewQueryParamParser over schema with options it
// accepts.
func queryParams(t testing.TB, schema *filter.ResourceSchema, opts ...filter.QueryParamOption) *filter.QueryParamParser {
	t.Helper()
	qp, err := filter.NewQueryParamParser(schema, opts...)
	require.NoError(t, err)
	return qp
}

// newSchema builds a test schema, which must be valid, holding at most
// maxOperations operations (0: any number).
func newSchema(resource string, maxOperations int, paths map[string]*patch.PathSchema) *patch.PatchSchema {
	s, err := patch.NewPatchSchema(resource, paths)
	if err != nil {
		panic(err)
	}
	s.MaxOperations = maxOperations
	return s
}

// pathOf is the path schema s declares under key, or nil.
func pathOf(s *patch.PatchSchema, key string) *patch.PathSchema {
	ps, _ := s.Path(key)
	return ps
}

// ownerOf is plan's Owner for the rows of locked, the keys its first
// statement, Current or Lock, returned (UpdatePlan.Owner); a plan without
// one takes none.
func ownerOf(t testing.TB, plan *quarry.UpdatePlan, locked ...quarry.Key) quarry.Statement {
	t.Helper()
	owner, err := plan.Owner(locked)
	require.NoError(t, err)
	require.NotNil(t, owner, "a plan whose first statement locked rows writes them")
	return *owner
}
