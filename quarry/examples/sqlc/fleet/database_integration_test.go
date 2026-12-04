//go:build integration

package fleet

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// database is one database the tests run every case on: a Fleet on it,
// built from the schema sqlc generates from, and how it reports the audit
// table's CHECK constraint refusing an entry.
type database struct {
	name string
	open func(t *testing.T, now func() time.Time) *Fleet
	// checkViolation reports whether err is the database refusing a row its
	// CHECK constraint does not hold.
	checkViolation func(err error) bool
}

// databases are SQLite, always, and PostgreSQL on a fresh schema when
// QUARRY_POSTGRES_DSN names a server. Its subtests skip without one, unless
// QUARRY_REQUIRE_PG=1 fails them, as CI's quarry-example job does.
func databases() []database {
	dbs := []database{
		{name: "sqlite", open: openSQLite, checkViolation: sqliteCheckViolation},
		{name: "postgres", open: openPostgres, checkViolation: postgresCheckViolation},
	}
	return dbs
}

// eachDatabase runs fn on each database, a Fleet of its own per test.
func eachDatabase(t *testing.T, fn func(t *testing.T, db database)) {
	t.Helper()
	for _, db := range databases() {
		t.Run(db.name, func(t *testing.T) {
			fn(t, db)
		})
	}
}

// openSQLite is a Fleet on a SQLite file of the test's own, opened as
// NewSQLite asks: quarry's functions registered, transactions IMMEDIATE,
// foreign keys enforced.
func openSQLite(t *testing.T, now func() time.Time) *Fleet {
	t.Helper()
	require.NoError(t, quarrysql.Register())
	path := filepath.Join(t.TempDir(), "fleet.db")
	db, err := sql.Open("sqlite", path+"?_journal_mode=WAL&_txlock=immediate&_busy_timeout=5000&_pragma=foreign_keys(1)")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	schema := readSchema(t, "sqlite")
	_, err = db.ExecContext(t.Context(), schema)
	require.NoError(t, err)
	fleet, err := NewSQLite(t.Context(), db, now)
	require.NoError(t, err)
	return fleet
}

// openPostgres is a Fleet on a pool of a schema created for the test.
func openPostgres(t *testing.T, now func() time.Time) *Fleet {
	t.Helper()
	pool := openPool(t, DecodeTimestamptzInUTC)
	fleet, err := NewPostgres(t.Context(), pool, now)
	require.NoError(t, err)
	return fleet
}

// openPool is a pool of a schema created for the test, holding the schema
// sqlc generates from, each connection set up by afterConnect.
func openPool(t *testing.T, afterConnect func(context.Context, *pgx.Conn) error) *pgxpool.Pool {
	t.Helper()
	dsn := freshSchema(t)
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.AfterConnect = afterConnect
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	schema := readSchema(t, "postgres")
	_, err = pool.Exec(t.Context(), schema)
	require.NoError(t, err)
	return pool
}

// readSchema is the schema sqlc generates dialect's queries from
// (sql/<dialect>/schema.sql), so the tests' tables are the ones the
// generated code was checked against.
func readSchema(t *testing.T, dialect string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "sql", dialect, "schema.sql"))
	require.NoError(t, err)
	schema := string(data)
	return schema
}

// freshSchema is QUARRY_POSTGRES_DSN on a schema created for the test,
// first on the search path, and dropped once it ends.
func freshSchema(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("QUARRY_POSTGRES_DSN")
	if dsn == "" {
		required := os.Getenv("QUARRY_REQUIRE_PG")
		if required == "1" {
			t.Fatal("QUARRY_REQUIRE_PG=1 and QUARRY_POSTGRES_DSN is unset")
		}
		t.Skip("QUARRY_POSTGRES_DSN is unset")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	schema := "quarry_sqlc_" + strings.ToLower(rand.Text())
	_, err = conn.Exec(t.Context(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		// t.Context is done before cleanups run.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		assert.NoError(t, err)
		assert.NoError(t, conn.Close(ctx))
	})
	// pgx sends a URL parameter it does not read as a session setting, and
	// a keyword/value string takes one more pair.
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		scoped := dsn + " search_path=" + schema
		return scoped
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	scoped := u.String()
	return scoped
}

// postgresCheckViolation reports PostgreSQL's check_violation (23514).
func postgresCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	violation := pgErr.Code == "23514"
	return violation
}

// sqliteCheckViolation reports SQLite's SQLITE_CONSTRAINT_CHECK.
func sqliteCheckViolation(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	violation := sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_CHECK
	return violation
}
