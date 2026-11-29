//go:build unit || integration

package quarrysql

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// statementCacheSizeEnv names the size of the Connector the test databases
// open through, DefaultStatementCacheSize while it is unset: 0 runs the
// tests, and the workload and its benchmark, without a statement cache.
const statementCacheSizeEnv = "QUARRY_SQLITE_STATEMENT_CACHE_SIZE"

// MemoryDB is a fresh in-memory database with quarry's functions, closed at
// test cleanup, for quarrysql's tests in both their packages. One
// connection: every statement sees the same in-memory database.
// Transactions begin IMMEDIATE, as Open begins them.
func MemoryDB(t testing.TB) *sql.DB {
	t.Helper()
	connector := testConnector(t, dbtest.SQLiteDSN)
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// HookedMemoryDB is MemoryDB through connections that report each statement
// to the hook dbtest.OnStatement puts in its context (dbtest.Hooked).
func HookedMemoryDB(t testing.TB) *sql.DB {
	t.Helper()
	connector := testConnector(t, dbtest.SQLiteDSN)
	db := dbtest.Hooked(t, connector)
	return db
}

// ReaderFileDB is a fresh database file in WAL mode with quarry's
// functions, opened as Open opens it with a reader: writer on one
// connection whose transactions begin IMMEDIATE and that enforces foreign
// keys, and reader, a query_only pool of the same file whose transactions
// begin DEFERRED. Both close at test cleanup.
func ReaderFileDB(t testing.TB) (writer, reader *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	writer = fileHandle(t, path+"?_journal_mode=WAL&_txlock=immediate&_busy_timeout=5000&_pragma=foreign_keys(1)", 1)
	reader = fileHandle(t, path+"?_journal_mode=WAL&_txlock=deferred&_busy_timeout=5000&_pragma=query_only(1)", 4)
	return writer, reader
}

// fileHandle opens dsn with quarry's functions on conns connections, all
// kept, closed at test cleanup.
func fileHandle(t testing.TB, dsn string, conns int) *sql.DB {
	t.Helper()
	connector := testConnector(t, dsn)
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// HookedFileDB is the SQLite database dsn names, a file, with quarry's
// functions, on up to conns connections that report each statement to the
// hook dbtest.OnStatement puts in its context (dbtest.HookedPool), closed at
// test cleanup. Its transactions begin as dsn's _txlock says.
func HookedFileDB(t testing.TB, dsn string, conns int) *sql.DB {
	t.Helper()
	connector := testConnector(t, dsn)
	db := dbtest.HookedPool(t, connector, conns)
	return db
}

// testConnector is the Connector to dsn the test databases open through,
// of the size statementCacheSizeEnv names.
func testConnector(t testing.TB, dsn string) *Connector {
	t.Helper()
	size := DefaultStatementCacheSize
	named, set := os.LookupEnv(statementCacheSizeEnv)
	if set {
		parsed, err := strconv.Atoi(named)
		if err != nil {
			t.Fatalf("%s: %v", statementCacheSizeEnv, err)
		}
		size = parsed
	}
	connector, err := NewConnector(dsn, size)
	if err != nil {
		t.Fatalf("opening a connector: %v", err)
	}
	return connector
}
