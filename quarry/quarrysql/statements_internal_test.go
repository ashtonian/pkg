//go:build unit || concurrency

package quarrysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// A statement run again on its connection runs on the statement the
// connection kept, and closing the connection finalizes what it kept.
func TestConnector_RunsTheStatementItKeptAgain(t *testing.T) {
	ctx := t.Context()
	db, connector, open := countedDB(t, ":memory:", 4, 1)
	createSeries(t, db, 3)
	for i := 1; i <= 3; i++ {
		var n int
		err := db.QueryRowContext(ctx, `SELECT n FROM series WHERE n = ?`, i).Scan(&n)
		require.NoError(t, err)
		assert.Equal(t, i, n)
	}

	assert.Equal(t, StatementStats{Hits: 2, Misses: 3}, connector.Statements(), "the create, the insert and the select each prepared once")
	assert.Equal(t, int64(3), open.Load())
	require.NoError(t, db.Close())
	assert.Zero(t, open.Load(), "closing the connection finalized the statements it kept")
}

// The same SQL run while the kept statement's rows are open gets a
// statement of its own, finalized when its rows close, and neither run
// sees the other's rows.
func TestConnector_RunsTheSameSQLBesideItsOpenRows(t *testing.T) {
	ctx := t.Context()
	db, connector, open := countedDB(t, ":memory:", 4, 1)
	createSeries(t, db, 3)
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	const query = `SELECT n FROM series ORDER BY n`

	outer, err := conn.QueryContext(ctx, query)
	require.NoError(t, err)
	require.True(t, outer.Next())
	var first int
	require.NoError(t, outer.Scan(&first))
	nested := readInts(t, conn, query)
	assert.Equal(t, []int{1, 2, 3}, nested)
	assert.Equal(t, uint64(1), connector.Statements().Busy)
	assert.Equal(t, int64(3), open.Load(), "the nested run's statement was finalized as its rows closed")
	rest := drainInts(t, outer)
	assert.Equal(t, 1, first)
	assert.Equal(t, []int{2, 3}, rest, "the outer run's rows are its own")

	again := readInts(t, conn, query)
	assert.Equal(t, []int{1, 2, 3}, again)
	assert.Equal(t, StatementStats{Hits: 1, Misses: 3, Busy: 1}, connector.Statements(), "the outer run's statement serves the next run")
}

// A statement evicted while it runs keeps serving its rows and is
// finalized when they close; one evicted while idle is finalized at once.
func TestConnector_EvictsAStatementInUseOnceItsRowsClose(t *testing.T) {
	ctx := t.Context()
	db, connector, open := countedDB(t, ":memory:", 1, 1)
	createSeries(t, db, 3)
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	outer, err := conn.QueryContext(ctx, `SELECT n FROM series ORDER BY n`)
	require.NoError(t, err)
	require.True(t, outer.Next())
	descending := readInts(t, conn, `SELECT n FROM series ORDER BY n DESC`)
	assert.Equal(t, []int{3, 2, 1}, descending)
	assert.Equal(t, int64(2), open.Load(), "the evicted outer statement waits for its rows")
	rest := drainInts(t, outer)
	assert.Equal(t, []int{2, 3}, rest, "the evicted statement served the rest of its rows")
	assert.Equal(t, int64(1), open.Load(), "closing its rows finalized the evicted statement")

	// The create, the insert, the outer and the descending select each
	// evicted the one before; the last stays.
	assert.Equal(t, StatementStats{Misses: 4, Evictions: 3}, connector.Statements())
}

// A kept statement whose run fails is finalized instead of kept again, and
// the next run of its SQL prepares it again.
func TestConnector_FinalizesTheStatementOfAFailedRun(t *testing.T) {
	ctx := t.Context()
	db, connector, open := countedDB(t, ":memory:", 4, 1)
	createSeries(t, db, 1)

	const insert = `INSERT INTO series (n) VALUES (?)`
	_, err := db.ExecContext(ctx, insert, 2)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, insert, 2)
	require.ErrorContains(t, err, "UNIQUE constraint failed")
	assert.Equal(t, int64(2), open.Load(), "the failed insert's statement was finalized")
	_, err = db.ExecContext(ctx, insert, 3)
	require.NoError(t, err)

	const absolute = `SELECT abs(?)`
	assert.Equal(t, []int{2}, readInts(t, db, absolute, -2))
	var overflowed int
	err = db.QueryRowContext(ctx, absolute, int64(math.MinInt64)).Scan(&overflowed)
	require.ErrorContains(t, err, "integer overflow")
	assert.Equal(t, int64(3), open.Load(), "the failed select's statement was finalized")
	assert.Equal(t, []int{3}, readInts(t, db, absolute, -3))

	assert.Equal(t, StatementStats{Hits: 2, Misses: 6}, connector.Statements(), "each failed run's SQL was prepared again")
}

// More goroutines than the pool has connections share its connections'
// statements, each connection's only ever on one goroutine at a time.
func TestConnector_ServesMoreGoroutinesThanConnections(t *testing.T) {
	ctx := t.Context()
	dsn := filepath.Join(t.TempDir(), "workers.db") + "?_journal_mode=WAL&_busy_timeout=10000"
	const conns, workers, runs = 2, 16, 50
	db, connector, open := countedDB(t, dsn, 4, conns)
	_, err := db.ExecContext(ctx, `CREATE TABLE runs (worker INTEGER NOT NULL, n INTEGER NOT NULL)`)
	require.NoError(t, err)

	var group sync.WaitGroup
	errs := make([]error, workers)
	for worker := range workers {
		group.Go(func() { errs[worker] = runWorker(ctx, db, worker, runs) })
	}
	group.Wait()
	require.NoError(t, errors.Join(errs...))

	stats := connector.Statements()
	assert.Equal(t, uint64(1+2*workers*runs), stats.Hits+stats.Misses)
	assert.LessOrEqual(t, stats.Misses, uint64(1+2*conns), "each connection prepared each statement once")
	assert.Zero(t, stats.Busy)
	assert.Zero(t, stats.Evictions)
	require.NoError(t, db.Close())
	assert.Zero(t, open.Load())
}

// runWorker inserts runs rows for worker, counting its rows after each.
func runWorker(ctx context.Context, db *sql.DB, worker, runs int) error {
	for n := range runs {
		_, err := db.ExecContext(ctx, `INSERT INTO runs (worker, n) VALUES (?, ?)`, worker, n)
		if err != nil {
			err = fmt.Errorf("worker %d: inserting run %d: %w", worker, n, err)
			return err
		}
		var count int
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM runs WHERE worker = ?`, worker).Scan(&count)
		if err != nil {
			err = fmt.Errorf("worker %d: counting after run %d: %w", worker, n, err)
			return err
		}
		if count != n+1 {
			err = fmt.Errorf("worker %d: %d rows after run %d", worker, count, n)
			return err
		}
	}
	return nil
}

// The driver's interfaces beyond database/sql's reach its connection
// through the Connector's (Unwrap), whatever its size.
func TestConnector_ReachesTheDriversConnectionThroughUnwrap(t *testing.T) {
	for _, size := range []int{0, 4} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			connector, err := NewConnector(":memory:", size)
			require.NoError(t, err)
			db := sql.OpenDB(connector)
			t.Cleanup(func() { _ = db.Close() })
			conn, err := db.Conn(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = conn.Close() })

			length, err := sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_LENGTH, -1)
			require.NoError(t, err)
			assert.Positive(t, length)
		})
	}
}

func TestNewConnector_RefusesANegativeSize(t *testing.T) {
	connector, err := NewConnector(":memory:", -1)
	require.EqualError(t, err, "quarrysql: statement cache size: -1: must not be negative")
	assert.Nil(t, connector)
}

// countedDB is a database on dsn, up to conns connections kept open and
// closed at test cleanup, through a Connector of size whose statements open
// counts from their prepare to their finalize.
func countedDB(t *testing.T, dsn string, size, conns int) (*sql.DB, *Connector, *atomic.Int64) {
	t.Helper()
	require.NoError(t, Register())
	inner, err := sqlite.NewConnector(dsn)
	require.NoError(t, err)
	open := &atomic.Int64{}
	connector := &Connector{driver: countingConnector{inner: inner, open: open}, size: size, counters: &statementCounters{}}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	return db, connector, open
}

// createSeries creates series, a table of the integers 1 to n, in two
// statements: the create and one insert.
func createSeries(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `CREATE TABLE series (n INTEGER PRIMARY KEY)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `WITH RECURSIVE s(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM s WHERE n < ?) INSERT INTO series SELECT n FROM s`, n)
	require.NoError(t, err)
}

// readInts runs query on q and reads its rows' one integer column.
func readInts(t *testing.T, q querier, query string, args ...any) []int {
	t.Helper()
	rows, err := q.QueryContext(t.Context(), query, args...)
	require.NoError(t, err)
	ints := drainInts(t, rows)
	return ints
}

// drainInts reads the rest of rows' one integer column and closes them.
func drainInts(t *testing.T, rows *sql.Rows) []int {
	t.Helper()
	var ints []int
	for rows.Next() {
		var n int
		require.NoError(t, rows.Scan(&n))
		ints = append(ints, n)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())
	return ints
}

// countingConnector opens inner's connections, each counting the
// statements it prepares in open until they are finalized.
type countingConnector struct {
	inner driver.Connector
	open  *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	opened, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	inner, forwards := opened.(driverConn)
	if !forwards {
		closeErr := opened.Close()
		err = fmt.Errorf("connection %T lacks a driverConn interface", opened)
		joined := errors.Join(err, closeErr)
		return nil, joined
	}
	conn := countingConn{driverConn: inner, open: c.open}
	return conn, nil
}

func (c countingConnector) Driver() driver.Driver {
	d := c.inner.Driver()
	return d
}

// countingConn is a driver connection whose prepared statements count
// themselves in open until they are finalized.
type countingConn struct {
	driverConn
	open *atomic.Int64
}

func (c countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	prepared, err := c.driverConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	inner, forwards := prepared.(driverStmt)
	if !forwards {
		closeErr := prepared.Close()
		err = fmt.Errorf("statement %T lacks a driverStmt interface", prepared)
		joined := errors.Join(err, closeErr)
		return nil, joined
	}
	c.open.Add(1)
	stmt := &countingStmt{driverStmt: inner, open: c.open}
	return stmt, nil
}

// errFinalizedTwice is a statement finalized a second time.
var errFinalizedTwice = errors.New("statement finalized twice")

// countingStmt is a prepared statement counted in open until it is
// finalized, which it refuses to be twice.
type countingStmt struct {
	driverStmt
	open      *atomic.Int64
	finalized bool
}

func (s *countingStmt) Close() error {
	if s.finalized {
		return errFinalizedTwice
	}
	s.finalized = true
	s.open.Add(-1)
	err := s.driverStmt.Close()
	return err
}
