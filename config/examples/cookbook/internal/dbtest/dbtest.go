// Package dbtest runs a cookbook test on each database the database recipes
// open: SQLite always, PostgreSQL when pgtest has a server.
package dbtest

import (
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/ashtonian/pkg/config/examples/cookbook/internal/pgtest"
)

// SQLiteOptions are the options the README gives a SQLite URL: a connection
// waits for another's write instead of failing, and reads during one.
const SQLiteOptions = "?_busy_timeout=10000&_journal_mode=WAL"

// Backend is a database the recipes run on.
type Backend struct {
	Name string
	// Driver is the database/sql driver, as a recipe's DATABASE_DRIVER
	// variable names it.
	Driver string
	// DSN names an empty database for the test, dropped when it ends.
	DSN func(t testing.TB) string
	// Tables is the query listing the tables of the database a connection
	// is open on, by name.
	Tables string
}

// SQLite is a database file of the test's own.
func SQLite() Backend {
	backend := Backend{
		Name:   "sqlite",
		Driver: "sqlite",
		DSN: func(t testing.TB) string {
			dsn := filepath.Join(t.TempDir(), "settings.db") + SQLiteOptions
			return dsn
		},
		Tables: `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`,
	}
	return backend
}

// PostgreSQL is a schema of the test's own on pgtest's server. A test that
// asks for its DSN skips without one.
func PostgreSQL() Backend {
	backend := Backend{
		Name:   "postgres",
		Driver: pgtest.Driver,
		DSN:    pgtest.DSN,
		Tables: `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() ORDER BY table_name`,
	}
	return backend
}

// Each runs test once on each backend, as a subtest named for it.
func Each(t *testing.T, test func(t *testing.T, b Backend)) {
	t.Helper()
	for _, b := range []Backend{SQLite(), PostgreSQL()} {
		t.Run(b.Name, func(t *testing.T) { test(t, b) })
	}
}
