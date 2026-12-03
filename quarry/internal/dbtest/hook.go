//go:build unit || integration

package dbtest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
)

// statementHookKey is the context key OnStatement keeps its hook under.
type statementHookKey struct{}

// OnStatement returns ctx carrying hook. A database Hooked opened
// calls hook with each statement it is about to run under that context, or
// under one derived from it (context.WithoutCancel keeps it), then refuses
// the statement with the context's error if the context has ended by then,
// as database/sql refuses a statement whose context ended before the call.
// A test ends or stalls an executor's context at a statement of its choice
// this way, inside a transaction the executor holds as it would any other.
func OnStatement(ctx context.Context, hook func(ctx context.Context, query string)) context.Context {
	valueCtx := context.WithValue(ctx, statementHookKey{}, hook)
	return valueCtx
}

// SQLiteDSN is one in-memory SQLite database whose transactions begin
// IMMEDIATE, as quarrysql documents for its updates, and whose
// connections enforce foreign keys, as quarrysql documents for a
// has-many's OnDelete.
const SQLiteDSN = ":memory:?_txlock=immediate&_pragma=foreign_keys(1)"

// Hooked opens the connections of inner, a connector whose connections
// have quarry's SQLite functions, wrapping each so it calls the hook
// OnStatement put in a statement's context; one connection, so every
// statement sees the same in-memory database, closed at test cleanup.
// Statements run through ExecContext and QueryContext reach the hook;
// prepared statements do not.
func Hooked(t testing.TB, inner driver.Connector) *sql.DB {
	t.Helper()
	hooked := HookedPool(t, inner, 1)
	return hooked
}

// HookedPool is Hooked on up to conns connections, all kept open, for a
// database file several connections share: a writer beside a reader, two
// writers contending for the write lock.
func HookedPool(t testing.TB, inner driver.Connector, conns int) *sql.DB {
	t.Helper()
	db := sql.OpenDB(hookedConnector{inner: inner})
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// hookedConnector opens inner's connections, each wrapped in a hookedConn.
type hookedConnector struct {
	inner driver.Connector
}

func (c hookedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	inner, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	conn := hookedConn{Conn: inner}
	return conn, nil
}

func (c hookedConnector) Driver() driver.Driver {
	d := c.inner.Driver()
	return d
}

// hookedConn is a driver connection that reports each statement to its
// context's hook before running it, and otherwise is the connection it
// wraps: every optional interface database/sql looks for is forwarded, and
// Unwrap reaches the wrapped connection for the driver's own interfaces.
type hookedConn struct{ driver.Conn }

func (c hookedConn) Unwrap() driver.Conn { return c.Conn }

// errNoBeginTx is a wrapped connection whose driver cannot begin a
// transaction with options.
var errNoBeginTx = errors.New("dbtest: the driver's connection has no BeginTx")

func (c hookedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	err := Announce(ctx, query)
	if err != nil {
		return nil, err
	}
	execer, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	execContext, err := execer.ExecContext(ctx, query, args)
	return execContext, err
}

func (c hookedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	err := Announce(ctx, query)
	if err != nil {
		return nil, err
	}
	queryer, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	queryerContext, err := queryer.QueryContext(ctx, query, args)
	return queryerContext, err
}

func (c hookedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	preparer, ok := c.Conn.(driver.ConnPrepareContext)
	if !ok {
		prepareContext, err := c.Prepare(query)
		return prepareContext, err
	}
	prepareContext, err := preparer.PrepareContext(ctx, query)
	return prepareContext, err
}

func (c hookedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	beginner, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, errNoBeginTx
	}
	beginTx, err := beginner.BeginTx(ctx, opts)
	return beginTx, err
}

func (c hookedConn) Ping(ctx context.Context) error {
	pinger, ok := c.Conn.(driver.Pinger)
	if !ok {
		return nil
	}
	err := pinger.Ping(ctx)
	return err
}

func (c hookedConn) ResetSession(ctx context.Context) error {
	resetter, ok := c.Conn.(driver.SessionResetter)
	if !ok {
		return nil
	}
	err := resetter.ResetSession(ctx)
	return err
}

func (c hookedConn) IsValid() bool {
	validator, ok := c.Conn.(driver.Validator)
	isValid := !ok || validator.IsValid()
	return isValid
}

// Announce calls the hook OnStatement put in ctx, if it has one, with query,
// and returns ctx's error if the hook left ctx ended: a statement about to
// be sent reports itself so. Hooked's connections announce every
// statement; a test's own wrapper of another driver's connection does the
// same.
func Announce(ctx context.Context, query string) error {
	hook, ok := ctx.Value(statementHookKey{}).(func(context.Context, string))
	if !ok {
		return nil
	}
	hook(ctx, query)
	err := ctx.Err()
	return err
}
