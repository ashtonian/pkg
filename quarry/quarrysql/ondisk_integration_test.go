//go:build integration

package quarrysql_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// entry is a row of entries, a table on a database file.
type entry struct {
	ID     string          `json:"id"     db:"id"     quarry:"filter,sort"`
	Amount decimal.Decimal `json:"amount" db:"amount" quarry:"filter,sort,patch"`
	Note   string          `json:"note"   db:"note"   quarry:"patch"`
}

// createEntries creates entries on db with four rows and an index on
// parse_decimal_key, whose entries are results of quarry's functions the
// database file stores: by amount the rows are a (2.50), d (7), b (10) and
// c (1e2).
func createEntries(t *testing.T, db *sql.DB) {
	t.Helper()
	dbtest.Exec(t, db,
		`CREATE TABLE entries (id TEXT PRIMARY KEY, amount TEXT NOT NULL, note TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX entries_amount ON entries (parse_decimal_key(amount), id)`,
		`INSERT INTO entries (id, amount) VALUES ('a', '2.50'), ('b', '10'), ('c', '1e2'), ('d', '7')`,
	)
}

// databaseFile is the path of a database file in a directory of t's.
func databaseFile(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "app.db")
	return file
}

// openFile opens dsn, a database file, through Open on one connection with
// busy as the busy timeout, closed at test cleanup if the test has not
// closed it.
func openFile(t *testing.T, dsn string, busy time.Duration) *quarrysql.Database {
	t.Helper()
	db, err := quarrysql.Open(t.Context(), quarrysql.Config{DSN: dsn, MaxOpenConns: 1, BusyTimeout: busy, SettleTimeout: quarry.DefaultSettleTimeout, CatalogTimeout: quarry.DefaultCatalogTimeout})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// otherHandle is another handle on the database file path, as another
// process holds one, opened with params.
func otherHandle(t *testing.T, path, params string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?"+params)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// noteOf is row id's note, read on q.
func noteOf(t *testing.T, q dbtest.Queryer, id string) string {
	t.Helper()
	notes := dbtest.QueryRows[string](t, q, `SELECT note FROM entries WHERE id = ?`, id)
	require.Len(t, notes, 1)
	s := notes[0]
	return s
}

// writeNote is a merge patch of an entry's note.
func writeNote(t *testing.T, entries *quarry.Resource[entry], note string) *quarry.RowUpdate {
	t.Helper()
	patch, err := entries.ParseMergePatch([]byte(`{"note":"` + note + `"}`))
	require.NoError(t, err)
	update := &quarry.RowUpdate{Key: quarry.Key{"a"}, Patch: patch}
	return update
}

// pageByAmount lists entries by amount two to a page, from cursor ("" for
// the first page): the page's ids, and the cursor after it ("" on the last
// page).
func pageByAmount(t *testing.T, entries *quarry.Resource[entry], cursor string) ([]string, string) {
	t.Helper()
	q := url.Values{filter.ParamSort: {"amount"}, filter.ParamPageSize: {"2"}}
	if cursor != "" {
		q.Set(filter.ParamCursor, cursor)
	}
	req, err := entries.ParseList(q)
	require.NoError(t, err)
	page, err := entries.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err)
	ids := make([]string, 0, len(page.Items))
	for _, e := range page.Items {
		ids = append(ids, e.ID)
	}
	next := ""
	if page.PageInfo.HasNextPage {
		next = string(page.PageInfo.EndCursor)
	}
	return ids, next
}

// checkStoredResults checks that entries_amount on db holds what quarry's
// functions compute for the rows: integrity_check computes each row's
// index entry and compares it with the stored one, and a query the index
// alone answers (INDEXED BY) reads the stored entries.
func checkStoredResults(t *testing.T, db *sql.DB) {
	t.Helper()
	assert.Equal(t, []string{"ok"}, dbtest.QueryRows[string](t, db, `PRAGMA integrity_check`))
	assert.Equal(t, []string{"d", "b", "c"}, dbtest.QueryRows[string](t, db,
		`SELECT id FROM entries INDEXED BY entries_amount WHERE parse_decimal_key(amount) > parse_decimal_key('5') ORDER BY parse_decimal_key(amount), id`))
}

// A database file closed and opened again holds its rows, the stored
// results of quarry's functions in its indexes, and its journal mode, which
// WAL makes a setting of the file; a keyset cursor from before the close
// resumes on it.
func TestOnDisk_AReopenKeepsRowsStoredResultsAndCursors(t *testing.T) {
	path := databaseFile(t)
	db := openFile(t, path+"?_journal_mode=WAL", time.Second)
	createEntries(t, db.DB())
	entries := quarry.MustNew[entry](db.Provider(), "entries")
	first, cursor := pageByAmount(t, entries, "")
	assert.Equal(t, []string{"a", "d"}, first)
	require.NotEmpty(t, cursor)
	require.NoError(t, db.Close())

	db = openFile(t, path, time.Second)
	entries = quarry.MustNew[entry](db.Provider(), "entries")
	assert.Equal(t, []string{"wal"}, dbtest.QueryRows[string](t, db.DB(), `PRAGMA journal_mode`), "the file keeps its journal mode")
	checkStoredResults(t, db.DB())
	again, _ := pageByAmount(t, entries, "")
	assert.Equal(t, first, again)
	second, last := pageByAmount(t, entries, cursor)
	assert.Equal(t, []string{"b", "c"}, second, "the cursor resumes after the page it ended")
	assert.Empty(t, last)
}

// A reader's transaction holds a snapshot in WAL mode, beside which a
// writer commits without waiting: the provider's busy timeout is 0, so any
// wait would fail. In rollback-journal mode, SQLite's default, the
// reader's lock holds the writer's COMMIT until the reader ends, past the
// busy timeout here, and the update fails at its commit having kept
// nothing; the commit's failure leaves its connection, the provider's only
// one, outside any transaction, so the same update succeeds once the
// reader is done.
func TestOnDisk_AWriterBesideAReader(t *testing.T) {
	open := func(t *testing.T, journal string) (*quarry.Resource[entry], *sql.Tx, *sql.DB) {
		t.Helper()
		path := databaseFile(t)
		db := openFile(t, path+"?_journal_mode="+journal, 0)
		createEntries(t, db.DB())
		reader := otherHandle(t, path, "_busy_timeout=0")
		snapshot, err := reader.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = snapshot.Rollback() })
		assert.Empty(t, noteOf(t, snapshot, "a"), "the reader's first read takes its snapshot")
		resource := quarry.MustNew[entry](db.Provider(), "entries")
		return resource, snapshot, reader
	}

	t.Run("in WAL mode the writer commits while the reader keeps its snapshot", func(t *testing.T) {
		entries, snapshot, reader := open(t, "WAL")
		_, err := entries.Update(t.Context(), writeNote(t, entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
		require.NoError(t, err)
		assert.Empty(t, noteOf(t, snapshot, "a"), "the reader still reads its snapshot")
		require.NoError(t, snapshot.Commit())
		assert.Equal(t, "mine", noteOf(t, reader, "a"))
	})

	t.Run("in rollback-journal mode the writer's commit waits for the reader", func(t *testing.T) {
		entries, snapshot, reader := open(t, "DELETE")
		_, err := entries.Update(t.Context(), writeNote(t, entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
		require.ErrorContains(t, err, "quarry: entries: commit: database is locked")
		require.NoError(t, snapshot.Commit())
		assert.Empty(t, noteOf(t, reader, "a"), "the failed commit kept nothing")
		_, err = entries.Update(t.Context(), writeNote(t, entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
		require.NoError(t, err)
		assert.Equal(t, "mine", noteOf(t, reader, "a"))
	})
}

// A writer begins by taking SQLite's write lock, waiting for another
// writer to release it up to the connection's busy timeout (_busy_timeout,
// Open's busy_timeout): without one it fails at once, having written
// nothing; with one it writes once the other writer commits.
func TestOnDisk_AWriterWaitsForTheWriteLockUpToTheBusyTimeout(t *testing.T) {
	open := func(t *testing.T, busy string) (*quarry.Resource[entry], *sql.DB, *sql.Tx) {
		t.Helper()
		path := databaseFile(t)
		db := quarrysql.HookedFileDB(t, path+"?_journal_mode=WAL&_busy_timeout="+busy, 1)
		createEntries(t, db)
		p, err := quarrysql.New(t.Context(), db)
		require.NoError(t, err)
		holder := otherHandle(t, path, "_txlock=immediate&_busy_timeout=0")
		held, err := holder.BeginTx(t.Context(), nil)
		require.NoError(t, err, "the other writer takes the write lock")
		t.Cleanup(func() { _ = held.Rollback() })
		resource := quarry.MustNew[entry](p, "entries")
		return resource, db, held
	}

	t.Run("with no busy timeout the writer fails at once", func(t *testing.T) {
		entries, db, held := open(t, "0")
		_, err := entries.Update(t.Context(), writeNote(t, entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{})
		require.ErrorContains(t, err, "quarry: entries: begin: database is locked")
		require.NoError(t, held.Rollback())
		assert.Empty(t, noteOf(t, db, "a"))
	})

	t.Run("with a busy timeout the writer waits for the other to commit", func(t *testing.T) {
		entries, db, held := open(t, "60000")
		// The other writer commits once the update is about to begin, so
		// the update's BEGIN IMMEDIATE meets the lock held or just freed;
		// without the wait, the first fails.
		beginning := make(chan struct{})
		var once sync.Once
		ctx := dbtest.OnStatement(t.Context(), func(_ context.Context, query string) {
			if query == "BEGIN IMMEDIATE" {
				once.Do(func() { close(beginning) })
			}
		})
		mine := writeNote(t, entries, "mine").Patch
		done := make(chan error, 1)
		go func() {
			_, err := entries.Update(ctx, mine, quarry.ByID("a"), quarry.Scope{})
			done <- err
		}()
		select {
		case <-beginning:
		case err := <-done:
			t.Fatalf("the update returned before it began its transaction: %v", err)
		}
		_, err := held.ExecContext(t.Context(), `UPDATE entries SET note = 'other' WHERE id = 'b'`)
		require.NoError(t, err)
		require.NoError(t, held.Commit())
		require.NoError(t, <-done)
		assert.Equal(t, "mine", noteOf(t, db, "a"))
		assert.Equal(t, "other", noteOf(t, db, "b"))
	})
}

// lockFixture is the entries resource on a database file in WAL mode, its
// statements observable (dbtest.OnStatement), and a second writer on the
// same file with no busy timeout: a write while another connection holds
// the write lock fails at once with SQLITE_BUSY rather than waiting.
type lockFixture struct {
	db      *sql.DB
	p       *quarry.Provider
	entries *quarry.Resource[entry]
	other   *sql.DB
}

// newLockFixture opens the fixture on a file whose DSN begins the
// application's transactions in the mode txlock names, "" for the
// driver's default, DEFERRED.
func newLockFixture(t *testing.T, txlock string) lockFixture {
	t.Helper()
	path := databaseFile(t)
	dsn := path + "?_journal_mode=WAL&_busy_timeout=5000"
	if txlock != "" {
		dsn += "&_txlock=" + txlock
	}
	db := quarrysql.HookedFileDB(t, dsn, 2)
	createEntries(t, db)
	p, err := quarrysql.New(t.Context(), db)
	require.NoError(t, err)
	f := lockFixture{db: db, p: p, entries: quarry.MustNew[entry](p, "entries"), other: otherHandle(t, path, "_busy_timeout=0")}
	return f
}

// interleave is ctx with a hook that, at the first UPDATE an update sends
// — its write, after any read — runs the other writer's UPDATE of row a to
// its end, and the other writer's error.
func (f lockFixture) interleave(t *testing.T) (context.Context, *error) {
	t.Helper()
	var otherErr error
	var once sync.Once
	ctx := dbtest.OnStatement(t.Context(), func(ctx context.Context, query string) {
		if !strings.HasPrefix(query, "UPDATE") {
			return
		}
		once.Do(func() {
			_, otherErr = f.other.ExecContext(ctx, `UPDATE entries SET note = 'other' WHERE id = 'a'`)
		})
	})
	p := &otherErr
	return ctx, p
}

// An update that reads before it writes (SkipUnchanged's Current, a
// batch's preimages) holds SQLite's write lock from its read to its write,
// so no other writer commits between them: the other writer, with no busy
// timeout, fails with SQLITE_BUSY at the update's write, and the update
// completes. quarry's own transactions begin IMMEDIATE whatever _txlock the
// DSN gives (here none, so DEFERRED); a transaction of the application's
// own does when its connection begins transactions IMMEDIATE
// (_txlock=immediate).
func TestOnDisk_UpdatesHoldTheWriteLockFromTheirReadToTheirWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		txlock string
		update func(ctx context.Context, t *testing.T, f lockFixture) error
	}{
		{"an update skipping unchanged rows", "", func(ctx context.Context, t *testing.T, f lockFixture) error {
			_, err := f.entries.Update(ctx, writeNote(t, f.entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
			return err
		}},
		{"a batch", "", func(ctx context.Context, t *testing.T, f lockFixture) error {
			_, err := f.entries.UpdateBatch(ctx, []quarry.RowUpdate{*writeNote(t, f.entries, "mine")}, quarry.Scope{})
			return err
		}},
		{"an update in a transaction the provider began", "", func(ctx context.Context, t *testing.T, f lockFixture) error {
			tx, err := f.p.Begin(ctx)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(ctx)) }()
			scoped, err := f.entries.In(tx)
			require.NoError(t, err)
			_, err = scoped.Update(ctx, writeNote(t, f.entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
			if err != nil {
				return err
			}
			err = tx.Commit(ctx)
			return err
		}},
		{"an update in the application's transaction, begun IMMEDIATE", "immediate", func(ctx context.Context, t *testing.T, f lockFixture) error {
			sqlTx, err := f.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = sqlTx.Rollback() }()
			scoped, err := f.entries.In(quarrysql.Tx(sqlTx))
			require.NoError(t, err)
			_, err = scoped.Update(ctx, writeNote(t, f.entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
			if err != nil {
				return err
			}
			err = sqlTx.Commit()
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLockFixture(t, tc.txlock)
			ctx, otherErr := f.interleave(t)
			require.NoError(t, tc.update(ctx, t, f))
			require.ErrorContains(t, *otherErr, "database is locked", "the update held the write lock at its write")
			assert.Equal(t, "mine", noteOf(t, f.other, "a"))
		})
	}
}

// A transaction of the application's own begun DEFERRED, the driver's
// default, holds only a read snapshot once an update in it has read: in
// WAL mode another writer commits between the update's read and its write,
// and the write then fails with SQLITE_BUSY_SNAPSHOT at once, whatever the
// busy timeout, since SQLite does not write from a snapshot a later commit
// superseded. The update keeps nothing, and the application rolls the
// transaction back. An update that only writes reads nothing first: it
// waits for the lock and writes over the other writer's commit.
func TestOnDisk_AnUpdateInADeferredTransactionFailsWhenAnotherWriterCommitsBetweenItsReadAndWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []quarry.UpdateOption
		failed bool
	}{
		{"an update skipping unchanged rows, which reads first", []quarry.UpdateOption{quarry.SkipUnchanged()}, true},
		{"an update that only writes", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLockFixture(t, "")
			ctx, otherErr := f.interleave(t)
			sqlTx, err := f.db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = sqlTx.Rollback() }()
			scoped, err := f.entries.In(quarrysql.Tx(sqlTx))
			require.NoError(t, err)
			_, err = scoped.Update(ctx, writeNote(t, f.entries, "mine").Patch, quarry.ByID("a"), quarry.Scope{}, tc.opts...)
			require.NoError(t, *otherErr, "the other writer commits: the transaction holds no write lock")
			if tc.failed {
				require.ErrorContains(t, err, "quarry: entries: owner: database is locked (517)")
				require.NoError(t, sqlTx.Rollback())
				assert.Equal(t, "other", noteOf(t, f.other, "a"))
				return
			}
			require.NoError(t, err)
			require.NoError(t, sqlTx.Commit())
			assert.Equal(t, "mine", noteOf(t, f.other, "a"))
		})
	}
}

// shelved is a row of shelf, a table on a database file whose rows a list
// facets by kind and includes the tags of.
type shelved struct {
	ID   string   `json:"id"   db:"id"   quarry:"filter,sort"`
	Kind string   `json:"kind" db:"kind" quarry:"filter,facet" facet:"terms:10"`
	Tags []string `json:"tags" db:"-"    quarry:"filter,include" relation:"shelf_tags,item_id,tag_id,id"`
}

// A list that asks for one snapshot (quarry.OneSnapshot) reads in a read
// transaction on one connection: in WAL mode another writer commits
// between the list's page and its total, and the total, the facets and the
// includes read none of it; without it, each statement after the page reads
// the commit.
func TestOnDisk_OneSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		opts  []quarry.ListOption
		total int64
		kinds []filter.FacetBucket
		aTags []string
	}{
		{"one snapshot", []quarry.ListOption{quarry.OneSnapshot()}, 3, []filter.FacetBucket{{Key: "x", Count: 2}, {Key: "y", Count: 1}}, []string{"red"}},
		{"a snapshot per statement", nil, 4, []filter.FacetBucket{{Key: "x", Count: 2}, {Key: "y", Count: 2}}, []string{"blue", "red"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := databaseFile(t)
			db := quarrysql.HookedFileDB(t, path+"?_journal_mode=WAL&_busy_timeout=5000", 2)
			dbtest.Exec(t, db,
				`CREATE TABLE shelf (id TEXT PRIMARY KEY, kind TEXT NOT NULL)`,
				`CREATE TABLE shelf_tags (item_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (item_id, tag_id))`,
				`INSERT INTO shelf VALUES ('a', 'x'), ('b', 'x'), ('c', 'y')`,
				`INSERT INTO shelf_tags VALUES ('a', 'red')`,
			)
			p, err := quarrysql.New(t.Context(), db)
			require.NoError(t, err)
			shelf := quarry.MustNew[shelved](p, "shelf", quarry.PageSize(2, 10))
			other := otherHandle(t, path, "_busy_timeout=5000")
			// The list's second read is the one after its page.
			var reads int
			var otherErr error
			ctx := dbtest.OnStatement(t.Context(), func(ctx context.Context, query string) {
				if !strings.HasPrefix(query, "SELECT") {
					return
				}
				reads++
				if reads != 2 {
					return
				}
				for _, stmt := range []string{`INSERT INTO shelf VALUES ('d', 'y')`, `INSERT INTO shelf_tags VALUES ('a', 'blue')`} {
					_, err := other.ExecContext(ctx, stmt)
					otherErr = errors.Join(otherErr, err)
				}
			})
			req, err := shelf.ParseList(url.Values{filter.ParamSort: {"id"}, filter.ParamIncludeTotal: {"exact"}, filter.ParamFacets: {"kind"}, filter.ParamInclude: {"tags"}})
			require.NoError(t, err)
			page, err := shelf.List(ctx, req, quarry.Scope{}, tc.opts...)
			require.NoError(t, err)
			require.NoError(t, otherErr, "the other writer commits beside the list's read")

			ids := make([]string, len(page.Items))
			for i, item := range page.Items {
				ids[i] = item.ID
			}
			assert.Equal(t, []string{"a", "b"}, ids)
			assert.Equal(t, tc.total, *page.PageInfo.TotalCount)
			assert.Equal(t, tc.kinds, page.Facets["kind"])
			assert.Equal(t, tc.aTags, page.Relations["tags"]["a"])
		})
	}
}

// onlineBackup copies db's database to dst through SQLite's online backup
// API, which modernc.org/sqlite's connection offers (NewBackup), behind
// the wrappers Unwrap sees through (quarrysql.Connector).
func onlineBackup(t *testing.T, db *sql.DB, dst string) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	err = conn.Raw(func(driverConn any) error {
		own := driverOwn(driverConn)
		source, ok := own.(interface {
			NewBackup(dstURI string) (*sqlite.Backup, error)
		})
		if !ok {
			driverConnectionErr := fmt.Errorf("the driver's connection %T has no online backup", own)
			return driverConnectionErr
		}
		backup, err := source.NewBackup(dst)
		if err != nil {
			return err
		}
		more, err := backup.Step(-1)
		if err == nil && more {
			err = errors.New("pages left after a step that copies them all")
		}
		err = errors.Join(err, backup.Finish())
		return err
	})
	require.NoError(t, err)
}

// driverOwn is the connection the driver opened behind driverConn, the
// value sql.Conn.Raw passes, unwrapping each wrapper with an Unwrap method.
func driverOwn(driverConn any) any {
	for {
		wrapper, wraps := driverConn.(interface{ Unwrap() driver.Conn })
		if !wraps {
			return driverConn
		}
		driverConn = wrapper.Unwrap()
	}
}

// vacuumInto copies db's database to dst with VACUUM INTO.
func vacuumInto(t *testing.T, db *sql.DB, dst string) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `VACUUM INTO ?`, dst)
	require.NoError(t, err)
}

// withoutFunctions is a handle on the database file path through a
// modernc.org/sqlite driver of its own, which quarry's functions do not
// reach (Register registers them on the package's driver): the database as
// the sqlite3 shell or another tool opens it.
func withoutFunctions(t *testing.T, path string) *sql.DB {
	t.Helper()
	db := sql.OpenDB(connector{driver: &sqlite.Driver{}, dsn: path})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// A backup taken while another writer holds the write lock with a change
// not yet committed — VACUUM INTO, or the online backup API — reads beside
// it in WAL mode and copies what is committed: the rows, and index entries
// that agree with quarry's functions. Opened as the original was, the copy
// resumes a keyset cursor the original handed out. VACUUM INTO writes its
// copy in rollback-journal mode; the online backup copies the pages, WAL
// mode's mark included, and calls no function, so it runs on a connection
// without quarry's.
func TestOnDisk_ABackupCopiesRowsStoredResultsAndCursors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		backup    func(t *testing.T, db *sql.DB, dst string)
		functions bool
		journal   string
	}{
		{"VACUUM INTO, whose copy is in rollback-journal mode", vacuumInto, true, "delete"},
		{"the online backup API, whose copy keeps WAL mode", onlineBackup, true, "wal"},
		{"the online backup API on a connection without quarry's functions", onlineBackup, false, "wal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := databaseFile(t)
			source := openFile(t, path+"?_journal_mode=WAL", 0)
			createEntries(t, source.DB())
			_, cursor := pageByAmount(t, quarry.MustNew[entry](source.Provider(), "entries"), "")
			holder := otherHandle(t, path, "_txlock=immediate&_busy_timeout=0")
			held, err := holder.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer func() { _ = held.Rollback() }()
			_, err = held.ExecContext(t.Context(), `UPDATE entries SET note = 'uncommitted' WHERE id = 'a'`)
			require.NoError(t, err)

			from := source.DB()
			if !tc.functions {
				from = withoutFunctions(t, path)
			}
			dst := filepath.Join(t.TempDir(), "copy.db")
			tc.backup(t, from, dst)
			require.NoError(t, held.Rollback())

			copied := openFile(t, dst, 0)
			assert.Equal(t, []string{tc.journal}, dbtest.QueryRows[string](t, copied.DB(), `PRAGMA journal_mode`))
			checkStoredResults(t, copied.DB())
			assert.Empty(t, noteOf(t, copied.DB(), "a"), "the copy holds what was committed")
			second, _ := pageByAmount(t, quarry.MustNew[entry](copied.Provider(), "entries"), cursor)
			assert.Equal(t, []string{"b", "c"}, second, "the original's cursor resumes on the copy")
		})
	}
}

// VACUUM INTO rebuilds each index of its copy, so an index on quarry's
// functions needs them on the connection that runs it.
func TestOnDisk_VacuumIntoNeedsQuarrysFunctions(t *testing.T) {
	path := databaseFile(t)
	db := openFile(t, path, 0)
	createEntries(t, db.DB())
	_, err := withoutFunctions(t, path).ExecContext(t.Context(), `VACUUM INTO ?`, filepath.Join(t.TempDir(), "copy.db"))
	require.ErrorContains(t, err, "no such function: parse_decimal_key")
}
