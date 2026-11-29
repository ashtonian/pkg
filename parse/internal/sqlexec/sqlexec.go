// Package sqlexec is the executor parse's SQL providers share (parsesql,
// parsepgx): it compiles each composed request (internal/backend) for the
// provider's dialect through internal/sqlplan, sends the statements over
// the provider's connection in the order and round trips execute.go
// describes, and hands their rows to the request's sink. A provider package
// supplies only how statements are sent (Conn), how their rows are read
// (backend.Rows) and how a transaction is held (DB, Tx), and wraps them
// with Provider or NewTx. Every statement it sends is a stage of the
// request's backend.Request, which the provider reports to its observer.
package sqlexec

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/backend"
)

// Provider is the backend.Provider of a SQL provider named name, whose
// statements compile for d and run on db, each statement that settles an
// update bounded by settle (Settle), positive, and each stage reported to
// o as name's, nil for none. A SQL provider supports every capability.
func Provider(name string, d filter.Dialect, db DB, settle time.Duration, o core.Observer) backend.Provider {
	e := executor{observing: backend.NewObserving(name, o), conn: db, dialect: d, settle: settle}
	p := backend.Provider{Name: name, Dialect: d, DB: database{executor: e, db: db}, Capabilities: backend.AllCapabilities}
	return p
}

// NewTx is tx, a transaction of the application's own a provider package
// wraps (parsesql.Tx, parsepgx.Tx), as a backend.Tx: its requests compile
// for d, and each statement that settles an update in it is bounded by
// settle. A resource runs in it through its provider's database
// (backend.DB.Join), as that database is configured, its observer
// included; the transaction's own commit and rollback, which no provider
// began, are reported to none.
func NewTx(tx Tx, d filter.Dialect, settle time.Duration) backend.Tx {
	wrapped := transaction{executor: executor{conn: tx, dialect: d, settle: settle}, tx: tx}
	return wrapped
}

// executor runs composed requests on conn, compiled for dialect, each
// update settling within settle (execute.go), and reports their stages to
// observer as provider's.
type executor struct {
	// observing is nil for a provider without an observer.
	observing *backend.Observing
	conn      Conn
	dialect   filter.Dialect
	settle    time.Duration
}

// request is the executor's request of operation name on table.
func (e executor) request(table string, name core.Operation) backend.Request {
	request := e.observing.Request(table, name)
	return request
}

// in is the executor, as configured, sending its statements on conn.
func (e executor) in(conn Conn) executor {
	e.conn = conn
	return e
}

// database is a SQL provider's database as a backend.DB.
type database struct {
	executor
	db DB
}

func (d database) Begin(ctx context.Context) (backend.Tx, error) {
	tx, err := d.db.Begin(ctx, d.request("", core.OperationTransaction))
	if err != nil {
		return nil, err
	}
	begun := transaction{executor: d.in(tx), tx: tx}
	if d.observing != nil {
		begun.settled = new(atomic.Bool)
	}
	return begun, nil
}

// Join runs requests in tx, a transaction of a SQL provider (Begin, NewTx),
// under d's dialect, settle timeout and observer: a transaction the
// application wrapped names no provider's configuration, so the resource's
// provider supplies it.
func (d database) Join(tx backend.Tx) (backend.Executor, error) {
	t, ok := tx.(transaction)
	if !ok {
		return nil, errNotJoinable
	}
	joined := d.in(t.tx)
	return joined, nil
}

// errNotJoinable is a transaction to join that no SQL provider began or
// wrapped.
var errNotJoinable = errors.New("not a SQL provider's transaction")

// transaction is a SQL provider's transaction as a backend.Tx. Its commit
// and rollback are stages of a transaction request, reported to the
// observer of the database that began it; a rollback after the
// transaction settled does nothing and reports nothing.
type transaction struct {
	executor
	tx Tx
	// settled is set once the transaction commits or rolls back; nil for
	// one no observer watches, whose settles report nothing, so an
	// unobserved transaction allocates nothing for it.
	settled *atomic.Bool
}

// Commit commits the transaction as its commit stage, or rolls it back
// when the observer panics before the COMMIT is sent.
func (t transaction) Commit(ctx context.Context) error {
	if t.settled == nil {
		err := t.tx.Commit(ctx)
		return err
	}
	commit := func(ctx context.Context) error {
		t.settled.Store(true)
		err := t.tx.Commit(ctx)
		return err
	}
	err := t.request("", core.OperationTransaction).Settle(ctx, core.StageCommit, commit, t.rollback)
	return err
}

func (t transaction) Rollback(ctx context.Context) error {
	if t.settled == nil || t.settled.Load() {
		err := t.tx.Rollback(ctx)
		return err
	}
	err := t.request("", core.OperationTransaction).Settle(ctx, core.StageRollback, t.rollback, t.rollback)
	return err
}

// rollback rolls an observed transaction back; it is settled from then on,
// whether the ROLLBACK succeeds or not.
func (t transaction) rollback(ctx context.Context) error {
	t.settled.Store(true)
	err := t.tx.Rollback(ctx)
	return err
}
