//go:build integration

// Package pgtest opens fresh schemas of the PostgreSQL test servers for
// parsepgx's tests (PARSE_POSTGRES_DSN, and PARSE_POSTGIS_DSN with PostGIS
// enabled), as pgx configs, and the provider on a pool. Each test gets a
// schema of its own on a shared server, dropped at cleanup
// (internal/pgxconn/pgxtest).
package pgtest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse/internal/pgxconn/pgxtest"
)

// PostgresDSNEnv and PostGISDSNEnv name the servers the helpers use, each a
// DSN pgx reads: a URL (postgres://user:password@host:port/db?sslmode=disable)
// or keyword/value pairs (host=… port=… user=… dbname=…). A test that asks
// for a server whose variable is unset skips, unless RequirePostgresEnv is 1.
// `make parse-postgres-up` starts one PostGIS server that serves both and
// prints the exports.
const (
	PostgresDSNEnv = "PARSE_POSTGRES_DSN"
	PostGISDSNEnv  = "PARSE_POSTGIS_DSN"
)

// RequirePostgresEnv set to 1 makes an unset DSN variable fail the test that
// asks for its server instead of skipping it: a CI job whose coverage is the
// PostgreSQL run cannot pass with no statement executed.
const RequirePostgresEnv = "PARSE_REQUIRE_PG"

// postgisLockKey serializes CREATE EXTENSION across test processes that share
// a server: concurrent first creations collide on the catalog's unique index.
const postgisLockKey = 0x7061727365676973

var (
	postgresServer = pgxtest.NewServer(PostgresDSNEnv, RequirePostgresEnv, nil)          //nolint:gochecknoglobals // one setup per test process for each server the tests share
	postgisServer  = pgxtest.NewServer(PostGISDSNEnv, RequirePostgresEnv, enablePostGIS) //nolint:gochecknoglobals // one setup per test process for each server the tests share
)

func enablePostGIS(ctx context.Context, conn *pgx.Conn) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(postgisLockKey))
		if err != nil {
			return fmt.Errorf("locking extension setup: %w", err)
		}
		_, err = tx.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS postgis SCHEMA public")
		if err != nil {
			return fmt.Errorf("enabling postgis: %w", err)
		}
		return nil
	})
}

// Timeout is the deadline of a PostgreSQL test (pgxtest.TimeoutEnv).
func Timeout(t testing.TB) time.Duration {
	t.Helper()
	return pgxtest.Timeout(t)
}

// Context is a context with Timeout's deadline, for a test that runs
// statements of its own; a cleanup can use it too.
func Context(t testing.TB) context.Context {
	t.Helper()
	return pgxtest.Context(t)
}

// PostgresConfig is the connection config of a fresh schema on the Postgres
// server, for a test that connects itself: pgx.ConnectConfig, or
// stdlib.OpenDB after setting runtime parameters of its own. It skips when
// PARSE_POSTGRES_DSN is unset, unless PARSE_REQUIRE_PG=1; a server that is
// set and unavailable fails the test.
func PostgresConfig(t testing.TB) *pgx.ConnConfig {
	t.Helper()
	return postgresServer.PoolConfig(t).ConnConfig
}

// PostgresPoolConfig is PostgresConfig for a test that opens pgxpool pools.
// Each pool on the schema takes a Copy of it.
func PostgresPoolConfig(t testing.TB) *pgxpool.Config {
	t.Helper()
	return postgresServer.PoolConfig(t)
}

// PostGISPoolConfig is PostgresPoolConfig on the PostGIS server, with the
// PostGIS extension enabled in its public schema, for geo predicates.
func PostGISPoolConfig(t testing.TB) *pgxpool.Config {
	t.Helper()
	return postgisServer.PoolConfig(t)
}
