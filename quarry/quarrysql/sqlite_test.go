//go:build unit || integration

package quarrysql

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// MemoryDB is a fresh in-memory database with quarry's functions, closed at
// test cleanup, for quarrysql's tests in both their packages. One
// connection: every statement sees the same in-memory database.
// Transactions begin IMMEDIATE, as Open begins them.
func MemoryDB(t testing.TB) *sql.DB {
	t.Helper()
	db := registeredHandle(t)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// HookedMemoryDB is MemoryDB through connections that report each statement
// to the hook dbtest.OnStatement puts in its context (dbtest.Hooked).
func HookedMemoryDB(t testing.TB) *sql.DB {
	t.Helper()
	// The handle only names the registered driver; it never connects.
	handle := registeredHandle(t)
	db := dbtest.Hooked(t, handle.Driver(), dbtest.SQLiteDSN)
	err := handle.Close()
	if err != nil {
		t.Fatalf("closing the sqlite handle: %v", err)
	}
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
	err := Register()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("opening sqlite: %v", err)
	}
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
	handle := registeredHandle(t)
	db := dbtest.HookedPool(t, handle.Driver(), dsn, conns)
	err := handle.Close()
	if err != nil {
		t.Fatalf("closing the sqlite handle: %v", err)
	}
	return db
}

// registeredHandle opens, without connecting, a handle on dbtest.SQLiteDSN
// through the sqlite driver, quarry's functions registered on it first.
func registeredHandle(t testing.TB) *sql.DB {
	t.Helper()
	err := Register()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbtest.SQLiteDSN)
	if err != nil {
		t.Fatalf("opening sqlite: %v", err)
	}
	return db
}
