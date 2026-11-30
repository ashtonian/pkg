//go:build integration

// Package crdbtest opens fresh schemas of the CockroachDB test server for
// parsecrdb's tests (PARSE_COCKROACH_DSN), as pgx configs and pools, and the
// provider on a pool. Each test gets a schema of its own on a shared server,
// dropped at cleanup (internal/pgxconn/pgxtest).
package crdbtest

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/internal/pgxconn/pgxtest"
	"github.com/ashtonian/pkg/parse/parsecrdb"
)

// The helpers use the server pgxtest.CockroachDSNEnv names, a DSN pgx
// reads: a postgresql:// URL
// (postgresql://root@host:26257/parse?sslmode=disable) or keyword/value
// pairs. A test that asks for it while it is unset skips, unless
// pgxtest.RequireCockroachEnv is 1, so a CI job whose coverage is the
// CockroachDB run cannot pass with no statement executed. `make
// parse-cockroach-up` starts a single-node server and prints the export.
var server = pgxtest.NewServer(pgxtest.CockroachDSNEnv, pgxtest.RequireCockroachEnv, nil) //nolint:gochecknoglobals // one setup per test process for the server the tests share

// Context is a context with the test's deadline (pgxtest.TimeoutEnv), for a
// test that runs statements of its own; a cleanup can use it too.
func Context(t testing.TB) context.Context {
	t.Helper()
	ctx := pgxtest.Context(t)
	return ctx
}

// PoolConfig is the pool config of a fresh schema on the server, for a test
// that opens pools or connections itself. Each pool on the schema takes a
// Copy of it.
func PoolConfig(t testing.TB) *pgxpool.Config {
	t.Helper()
	poolConfig := server.PoolConfig(t)
	return poolConfig
}

// Pool is a pgx pool on a fresh schema of the server, closed at cleanup.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool := server.Pool(t)
	return pool
}

// ProviderOn is the CockroachDB provider on pool (parsecrdb.New), with a
// database/sql handle on pool, closed at cleanup.
func ProviderOn(t testing.TB, pool *pgxpool.Pool, opts ...parsecrdb.Option) (*parse.Provider, *sql.DB) {
	t.Helper()
	p, err := parsecrdb.New(Context(t), pool, opts...)
	if err != nil {
		t.Fatalf("crdbtest: %v", err)
	}
	db := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = db.Close() })
	return p, db
}
