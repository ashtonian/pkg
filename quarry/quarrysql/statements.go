package quarrysql

import (
	"container/list"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync/atomic"

	"modernc.org/sqlite"
)

// DefaultStatementCacheSize is how many statements each connection Open
// opens keeps unless Config.StatementCacheSize says otherwise.
const DefaultStatementCacheSize = 128

// Connector opens SQLite connections through modernc.org/sqlite, with
// quarry's SQL functions registered (Register), each keeping the statements
// it prepares for the next run of the same SQL on it.
//
// modernc.org/sqlite prepares, runs and finalizes a statement for every
// QueryContext and ExecContext, so SQLite compiles a statement's text every
// time it runs. A connection the Connector opens keeps up to its size of
// the statements those calls prepare, by their SQL, finalizing the least
// recently used to keep another, and runs a statement it keeps again by
// binding the new arguments. SQLite still compiles a kept statement again
// at its first step when its plan was estimated (STAT4) from a text
// parameter, or from an integer bound to a value other than its last run's
// (one whose plan turns only on 0 or 1: a value moving to or from those).
//
// A statement belongs to its connection: nothing is shared between
// connections, and closing a connection finalizes what it keeps. A kept
// statement serves one run at a time: the same SQL run on the connection
// while the kept statement's rows are still open gets a statement of its
// own, finalized when its rows close. A run that fails finalizes its
// statement rather than keep it.
//
// Open opens its database through a Connector; an application that opens
// its own for New does so with sql.OpenDB. A connection a Connector opens
// with a size above zero wraps the driver's own, which the driver's
// interfaces beyond database/sql's (sqlite.Limit, NewBackup, Serialize)
// reach through its Unwrap method.
type Connector struct {
	driver   driver.Connector
	size     int
	counters *statementCounters
}

// NewConnector returns a Connector over the SQLite database dsn names, in
// modernc.org/sqlite's syntax, each of whose connections keeps up to size
// statements. With size 0 they keep none and are the driver's own
// connections.
func NewConnector(dsn string, size int) (*Connector, error) {
	if size < 0 {
		err := fmt.Errorf("quarrysql: statement cache size: %d: must not be negative", size)
		return nil, err
	}
	err := Register()
	if err != nil {
		return nil, err
	}
	inner, err := sqlite.NewConnector(dsn)
	if err != nil {
		err = fmt.Errorf("quarrysql: opening the database: %w", err)
		return nil, err
	}
	connector := &Connector{driver: inner, size: size, counters: &statementCounters{}}
	return connector, nil
}

// Connect opens a connection (driver.Connector).
func (c *Connector) Connect(ctx context.Context) (driver.Conn, error) {
	opened, err := c.driver.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if c.size == 0 {
		return opened, nil
	}
	inner, forwards := opened.(driverConn)
	if !forwards {
		closeErr := opened.Close()
		err = fmt.Errorf("quarrysql: connection %T lacks an interface every modernc.org/sqlite connection implements", opened)
		err = errors.Join(err, closeErr)
		return nil, err
	}
	conn := &cachingConn{driverConn: inner, statements: newStatementCache(c.size, c.counters)}
	return conn, nil
}

// Driver is the driver the connections come from (driver.Connector).
func (c *Connector) Driver() driver.Driver {
	d := c.driver.Driver()
	return d
}

// Statements counts how the statements run on the Connector's connections
// since it was made were served.
func (c *Connector) Statements() StatementStats {
	stats := StatementStats{
		Hits:      c.counters.hits.Load(),
		Misses:    c.counters.misses.Load(),
		Busy:      c.counters.busy.Load(),
		Evictions: c.counters.evictions.Load(),
	}
	return stats
}

// StatementStats counts the statements run on a Connector's connections
// through QueryContext and ExecContext (Connector.Statements).
type StatementStats struct {
	// Hits ran a statement their connection kept.
	Hits uint64
	// Misses prepared a statement their connection then kept.
	Misses uint64
	// Busy prepared a statement of their own, finalized when they ended,
	// because the one their connection kept for the same SQL was running.
	Busy uint64
	// Evictions stopped keeping a connection's least recently used
	// statement to keep another.
	Evictions uint64
}

// add is s with other's counts added, for a database's two pools.
func (s StatementStats) add(other StatementStats) StatementStats {
	sum := StatementStats{
		Hits:      s.Hits + other.Hits,
		Misses:    s.Misses + other.Misses,
		Busy:      s.Busy + other.Busy,
		Evictions: s.Evictions + other.Evictions,
	}
	return sum
}

// statementCounters are a Connector's StatementStats, counted by each of
// its connections on whichever goroutine database/sql runs it.
type statementCounters struct {
	hits, misses, busy, evictions atomic.Uint64
}

// driverConn is what every connection modernc.org/sqlite opens implements,
// and so what a cachingConn forwards: database/sql falls back to the
// context-free methods on a connection that hides one
// (sqlite.NewConnector).
type driverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// driverStmt is what every statement modernc.org/sqlite prepares
// implements.
type driverStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// driverRows is what every result modernc.org/sqlite returns implements,
// and so what a statementRows forwards: database/sql scans a column
// through RowsColumnScanner, without boxing it in a driver.Value, only on
// a result that implements it.
type driverRows interface {
	driver.Rows
	driver.RowsColumnScanner
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

// cachingConn is a driver connection that runs QueryContext and
// ExecContext through the statements it keeps, and is otherwise the
// connection it wraps. database/sql calls a driver connection, and closes
// its results, from one goroutine at a time (driver.Conn), which is what
// keeps its statementCache, and each statement it holds, to one goroutine
// at a time.
type cachingConn struct {
	driverConn
	statements *statementCache
}

// Unwrap is the driver's own connection, for the driver's interfaces
// beyond database/sql's.
func (c *cachingConn) Unwrap() driver.Conn { return c.driverConn }

func (c *cachingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	held, err := c.statements.acquire(ctx, c.driverConn, query)
	if err != nil {
		return nil, err
	}
	rows, err := held.stmt.QueryContext(ctx, args)
	if err != nil {
		releaseErr := c.statements.release(held, false)
		err = errors.Join(err, releaseErr)
		return nil, err
	}
	forwarded, forwards := rows.(driverRows)
	if !forwards {
		closeErr := rows.Close()
		releaseErr := c.statements.release(held, false)
		err = fmt.Errorf("quarrysql: rows %T lack an interface every modernc.org/sqlite result implements", rows)
		err = errors.Join(err, closeErr, releaseErr)
		return nil, err
	}
	wrapped := &statementRows{driverRows: forwarded, statements: c.statements, held: held}
	return wrapped, nil
}

func (c *cachingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	held, err := c.statements.acquire(ctx, c.driverConn, query)
	if err != nil {
		return nil, err
	}
	result, err := held.stmt.ExecContext(ctx, args)
	succeeded := err == nil
	releaseErr := c.statements.release(held, succeeded)
	err = errors.Join(err, releaseErr)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Close finalizes the statements the connection keeps, then closes it.
func (c *cachingConn) Close() error {
	finalizeErr := c.statements.close()
	closeErr := c.driverConn.Close()
	err := errors.Join(finalizeErr, closeErr)
	return err
}

// statementRows is the result of a statement a cachingConn ran; closing
// it ends the statement's run (statementCache.release).
type statementRows struct {
	driverRows
	statements *statementCache
	// held is the statement until Close; a second Close must not reach
	// it, since another run may hold it by then.
	held *cachedStatement
}

func (r *statementRows) Close() error {
	held := r.held
	if held == nil {
		return nil
	}
	r.held = nil
	closeErr := r.driverRows.Close()
	succeeded := closeErr == nil
	releaseErr := r.statements.release(held, succeeded)
	err := errors.Join(closeErr, releaseErr)
	return err
}

// statementCache is the statements one connection keeps, at most size of
// them, by their SQL.
type statementCache struct {
	size     int
	counters *statementCounters
	byQuery  map[string]*cachedStatement
	// recent holds the kept statements, the most recently run first.
	recent list.List
}

// cachedStatement is a prepared statement, kept or not.
type cachedStatement struct {
	query string
	stmt  driverStmt
	// running is set from the start of a run (acquire) to its end
	// (release).
	running bool
	// element is the statement's place in its cache's recent list while
	// the cache keeps it, and nil once it does not: the statement is then
	// finalized at the end of its run.
	element *list.Element
}

func newStatementCache(size int, counters *statementCounters) *statementCache {
	cache := &statementCache{size: size, counters: counters, byQuery: make(map[string]*cachedStatement, size+1)}
	return cache
}

// acquire starts a run of query on conn, the cache's connection: on the
// statement the cache keeps for query if that is not running, else on one
// prepared now, which the cache keeps unless it keeps one already.
func (c *statementCache) acquire(ctx context.Context, conn driver.ConnPrepareContext, query string) (*cachedStatement, error) {
	kept, found := c.byQuery[query]
	if found && !kept.running {
		kept.running = true
		c.recent.MoveToFront(kept.element)
		c.counters.hits.Add(1)
		return kept, nil
	}
	stmt, err := prepare(ctx, conn, query)
	if err != nil {
		return nil, err
	}
	held := &cachedStatement{query: query, stmt: stmt, running: true}
	if found {
		c.counters.busy.Add(1)
		return held, nil
	}
	c.counters.misses.Add(1)
	c.byQuery[query] = held
	held.element = c.recent.PushFront(held)
	err = c.evict()
	if err != nil {
		releaseErr := c.release(held, false)
		err = errors.Join(err, releaseErr)
		return nil, err
	}
	return held, nil
}

// prepare prepares query on conn.
func prepare(ctx context.Context, conn driver.ConnPrepareContext, query string) (driverStmt, error) {
	prepared, err := conn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	stmt, forwards := prepared.(driverStmt)
	if !forwards {
		closeErr := prepared.Close()
		err = fmt.Errorf("quarrysql: statement %T lacks an interface every modernc.org/sqlite statement implements", prepared)
		err = errors.Join(err, closeErr)
		return nil, err
	}
	return stmt, nil
}

// evict stops keeping the least recently run statement once the cache
// keeps more than size, and finalizes it unless it is running: a running
// one is finalized when its run ends.
func (c *statementCache) evict() error {
	kept := c.recent.Len()
	if kept <= c.size {
		return nil
	}
	oldest := c.recent.Back()
	least := oldest.Value.(*cachedStatement)
	c.forget(least)
	c.counters.evictions.Add(1)
	if least.running {
		return nil
	}
	err := least.stmt.Close()
	if err != nil {
		err = fmt.Errorf("quarrysql: finalizing an evicted statement: %w", err)
		return err
	}
	return nil
}

// forget stops keeping held.
func (c *statementCache) forget(held *cachedStatement) {
	c.recent.Remove(held.element)
	delete(c.byQuery, held.query)
	held.element = nil
}

// release ends held's run. The cache keeps held for the next run if it
// still keeps it and the run succeeded, and finalizes it otherwise.
func (c *statementCache) release(held *cachedStatement, succeeded bool) error {
	held.running = false
	kept := held.element != nil
	if kept && succeeded {
		return nil
	}
	if kept {
		c.forget(held)
	}
	err := held.stmt.Close()
	if err != nil {
		err = fmt.Errorf("quarrysql: finalizing a statement: %w", err)
		return err
	}
	return nil
}

// close finalizes every statement the cache keeps, for its connection's
// close; database/sql closes a connection only once its results are
// closed, so none is running.
func (c *statementCache) close() error {
	var errs []error
	for c.recent.Len() > 0 {
		newest := c.recent.Front()
		held := newest.Value.(*cachedStatement)
		c.forget(held)
		err := held.stmt.Close()
		if err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		err = fmt.Errorf("quarrysql: finalizing the connection's statements: %w", err)
		return err
	}
	return nil
}
