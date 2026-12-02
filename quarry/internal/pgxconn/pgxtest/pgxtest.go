//go:build integration

// Package pgxtest opens fresh schemas of the test servers the pgx providers'
// tests run on (quarrypgx's PostgreSQL and PostGIS, quarrycrdb's CockroachDB),
// each named by an environment variable holding its DSN: as pgx configs and
// pools, each test on a schema of its own on a shared server, dropped at
// cleanup.
package pgxtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// The test servers' variables, each a DSN pgx reads, as `make
// quarry-postgres-up` and `make quarry-cockroach-up` print them: PostgreSQL
// (PostgresDSNEnv), PostgreSQL with PostGIS (PostGISDSNEnv, one server in
// CI serving both) and CockroachDB (CockroachDSNEnv). A test that asks for
// a server whose variable is unset skips, unless its require variable is 1
// (NewServer).
const (
	PostgresDSNEnv      = "QUARRY_POSTGRES_DSN"
	PostGISDSNEnv       = "QUARRY_POSTGIS_DSN"
	RequirePostgresEnv  = "QUARRY_REQUIRE_PG"
	CockroachDSNEnv     = "QUARRY_COCKROACH_DSN"
	RequireCockroachEnv = "QUARRY_REQUIRE_COCKROACH"
)

// TimeoutEnv names the deadline of a database test, a Go duration (default
// 30s): each statement the fixture runs, connection included, and the
// context Context returns. It is bounded so an unreachable server fails the
// first call rather than stalling for the operating system's connect
// timeout; raise it on a host contended enough to miss it.
const TimeoutEnv = "QUARRY_TEST_TIMEOUT"

const defaultTimeout = 30 * time.Second

// Server is a test server named by an environment variable.
type Server struct {
	dsnEnv     string
	requireEnv string
	// ready parses the server's DSN, reaches the server and runs its setup
	// once per process; every later call answers with the first call's
	// result. The config is shared: callers copy it.
	ready func() (*pgxpool.Config, error)
}

// NewServer is the server dsnEnv names, a DSN pgx reads: a URL
// (postgres://user:password@host:port/db?sslmode=disable) or keyword/value
// pairs (host=… port=… user=… dbname=…). setup, when set, runs once per
// process on the first connection, such as to enable an extension. A test
// that asks for the server while dsnEnv is unset skips, unless requireEnv is
// 1: then it fails, so a CI job whose coverage is that server's run cannot
// pass with no statement executed.
func NewServer(dsnEnv, requireEnv string, setup func(context.Context, *pgx.Conn) error) *Server {
	s := &Server{dsnEnv: dsnEnv, requireEnv: requireEnv}
	s.ready = sync.OnceValues(func() (*pgxpool.Config, error) {
		limit, err := timeout()
		if err != nil {
			return nil, err
		}
		// pgxpool's parse is pgx's, less the pool's own pool_* settings, so
		// one parse serves connections, database/sql handles and pools.
		config, err := pgxpool.ParseConfig(os.Getenv(dsnEnv))
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
		if err != nil {
			err = fmt.Errorf("reaching the server: %w", err)
			return nil, err
		}
		defer func() { _ = conn.Close(ctx) }()
		if setup != nil {
			err = setup(ctx, conn)
			if err != nil {
				return nil, err
			}
		}
		return config, nil
	})
	return s
}

// timeout is TimeoutEnv's duration, or its default when it is unset.
func timeout() (time.Duration, error) {
	v := os.Getenv(TimeoutEnv)
	if v == "" {
		return defaultTimeout, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		err = fmt.Errorf("%s=%q is no positive duration", TimeoutEnv, v)
		return 0, err
	}
	return d, nil
}

// Timeout is the deadline TimeoutEnv sets. A value that is no positive
// duration fails the test.
func Timeout(t testing.TB) time.Duration {
	t.Helper()
	d, err := timeout()
	if err != nil {
		t.Fatalf("pgxtest: %v", err)
	}
	return d
}

// Context is a context with Timeout's deadline, for a test that runs
// statements of its own. It is not the test's context, which is cancelled
// before cleanups run, so a cleanup can use it too.
func Context(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Timeout(t))
	t.Cleanup(cancel)
	return ctx
}

// Pool is a pgx pool on a fresh schema of the server (PoolConfig), closed
// at cleanup (ClosePool).
func (s *Server) Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(Context(t), s.PoolConfig(t))
	if err != nil {
		t.Fatalf("pgxtest: %s pool: %v", s.dsnEnv, err)
	}
	t.Cleanup(func() { ClosePool(t, pool) })
	return pool
}

// ClosePool closes pool as a test ends. Close waits for every connection a
// request acquired to be released, so one a request kept would hold the
// test forever: after a minute the test fails instead, the pool left open.
func ClosePool(t testing.TB, pool *pgxpool.Pool) {
	closed := make(chan struct{})
	go func() {
		pool.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(time.Minute):
		t.Errorf("pgxtest: closing the pool: %d of its connections still acquired after a minute", pool.Stat().AcquiredConns())
	}
}

// CallerTx is the corpus's caller transaction (corpus.Engine.CallerTx) for
// a pgx provider whose Tx is wrap: it runs fn in a pgx.Tx begun on conn's
// pgx connection, wrapped, and rolls it back unless fn settled it. The
// transaction reports each statement it sends to dbtest.OnStatement's hook
// (announced).
func CallerTx(wrap func(pgx.Tx) *quarry.Tx) func(ctx context.Context, conn *sql.Conn, fn func(tx *quarry.Tx, query func(stmt string) ([]string, error)) error) error {
	callerTx := func(ctx context.Context, conn *sql.Conn, fn func(tx *quarry.Tx, query func(stmt string) ([]string, error)) error) error {
		err := conn.Raw(func(driverConn any) (err error) {
			c, ok := driverConn.(*stdlib.Conn)
			if !ok {
				err = fmt.Errorf("conn is no pgx stdlib connection: %T", driverConn)
				return err
			}
			pgxTx, err := c.Conn().Begin(ctx)
			if err != nil {
				return err
			}
			tx := wrap(announced{Tx: pgxTx})
			defer func() { err = errors.Join(err, tx.Rollback(context.WithoutCancel(ctx))) }()
			err = fn(tx, func(stmt string) ([]string, error) {
				rows, err := pgxTx.Query(ctx, stmt)
				if err != nil {
					return nil, err
				}
				texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
				return texts, err
			})
			return err
		})
		return err
	}
	return callerTx
}

// announced is a caller's pgx.Tx that reports each statement it sends to
// the hook dbtest.OnStatement put in the statement's context, as the
// database quarrysql.HookedMemoryDB opens does on SQLite (dbtest.Hooked).
type announced struct {
	pgx.Tx
}

func (c announced) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	for _, q := range b.QueuedQueries {
		// pgx refuses the batch itself once a hook has ended ctx.
		_ = dbtest.Announce(ctx, q.SQL)
	}
	sendBatch := c.Tx.SendBatch(ctx, b)
	return sendBatch
}

func (c announced) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	err := dbtest.Announce(ctx, query)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tx, err := c.Tx.Exec(ctx, query, args...)
	return tx, err
}

// PoolConfig creates a schema for the test, dropped at cleanup, and returns
// the server's config with that schema first on the search path, public
// after it for extension functions (PostGIS). Each pool on the schema takes
// a Copy of it; its ConnConfig serves pgx.ConnectConfig and stdlib.OpenDB.
func (s *Server) PoolConfig(t testing.TB) *pgxpool.Config {
	t.Helper()
	s.RequireSet(t)
	base, err := s.ready()
	if err != nil {
		t.Fatalf("pgxtest: %s server: %v", s.dsnEnv, err)
	}

	// Random, not the clock: test binaries of several packages share one
	// server, and two fixtures can start in the same clock tick.
	schema := "t_" + strings.ToLower(rand.Text())
	limit := Timeout(t)
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	err = exec(ctx, base.ConnConfig, "CREATE SCHEMA "+schema)
	if err != nil {
		t.Fatalf("pgxtest: create schema: %v", err)
	}
	t.Cleanup(func() {
		// The test's context is already cancelled when cleanups run.
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		err := exec(ctx, base.ConnConfig, "DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			t.Logf("pgxtest: drop schema %s: %v", schema, err)
		}
	})

	config := base.Copy()
	// A startup parameter, so every connection opened from the config has
	// it, whichever form the DSN takes.
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	return config
}

// Database creates a database for the test on a PostgreSQL server, dropped
// at cleanup with the connections still on it, and returns the server's
// config on that database. It is a database rather than the schema
// PoolConfig gives, for connections that cannot carry the search_path
// startup parameter: PgBouncer forwards it only where it tracks it
// (PostgreSQL 18 and later) and refuses it elsewhere.
func (s *Server) Database(t testing.TB) *pgxpool.Config {
	t.Helper()
	s.RequireSet(t)
	base, err := s.ready()
	if err != nil {
		t.Fatalf("pgxtest: %s server: %v", s.dsnEnv, err)
	}

	name := "t_" + strings.ToLower(rand.Text())
	limit := Timeout(t)
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	err = exec(ctx, base.ConnConfig, "CREATE DATABASE "+name)
	if err != nil {
		t.Fatalf("pgxtest: create database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		// FORCE ends the connections still on it, such as those a PgBouncer
		// holds to the server.
		err := exec(ctx, base.ConnConfig, "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Logf("pgxtest: drop database %s: %v", name, err)
		}
	})

	config := base.Copy()
	config.ConnConfig.Database = name
	return config
}

// RequireSet skips the test when the server's variable is unset, or fails
// it when the server is required.
func (s *Server) RequireSet(t testing.TB) {
	t.Helper()
	getenv := os.Getenv(s.dsnEnv)
	if getenv != "" {
		return
	}
	text := os.Getenv(s.requireEnv)
	if text == "1" {
		t.Fatalf("pgxtest: %s is unset and %s=1 requires its server", s.dsnEnv, s.requireEnv)
	}
	t.Skipf("pgxtest: set %s to run its server's tests", s.dsnEnv)
}

func exec(ctx context.Context, config *pgx.ConnConfig, stmt string) error {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, stmt)
	return err
}

// SimpleQuery runs query over the simple protocol on conn, a database/sql
// connection on pgx's stdlib driver, and returns the first column of each
// row as text. With args, pgx writes them into the text as literals, for a
// statement the server takes no parameter for (CockroachDB's EXPLAIN, an
// EXECUTE's arguments); without, the text goes as written, its
// placeholders left to the server (a PREPARE).
func SimpleQuery(ctx context.Context, conn *sql.Conn, query string, args []any) ([]string, error) {
	var lines []string
	err := conn.Raw(func(driverConn any) error {
		c, ok := driverConn.(*stdlib.Conn)
		if !ok {
			err := fmt.Errorf("pgxtest: not a pgx stdlib connection: %T", driverConn)
			return err
		}
		if len(args) == 0 {
			results, err := c.Conn().PgConn().Exec(ctx, query).ReadAll()
			if err != nil {
				return err
			}
			for _, r := range results {
				for _, row := range r.Rows {
					if len(row) > 0 {
						lines = append(lines, string(row[0]))
					}
				}
			}
			return nil
		}
		rows, err := c.Conn().Query(ctx, query, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			values := rows.RawValues()
			if len(values) > 0 {
				lines = append(lines, string(values[0]))
			}
		}
		err = rows.Err()
		return err
	})
	return lines, err
}
