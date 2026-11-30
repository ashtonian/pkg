// Package sqlexec is the executor quarry's SQL providers share (quarrysql,
// quarrypgx): it compiles each composed request (internal/backend) for the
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

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Config is a SQL provider's parts (Provider).
type Config struct {
	// Name is the provider's name (quarry.Provider.Name), the one its
	// stages are reported under.
	Name string
	// Dialect is the one the provider's statements compile for, and DB
	// the database they run on.
	Dialect filter.Dialect
	DB      DB
	// Settle bounds each statement that settles an update (Settle); it
	// must be positive.
	Settle time.Duration
	// Observer is told of every stage; nil for none.
	Observer core.Observer
	// Catalog reads the database's catalog for the root package's check
	// (backend.CatalogReader); nil for a database quarry reads none of
	// (SQLite).
	Catalog Catalog
}

// Catalog reads the catalog of a provider's database: the columns of
// tables, in one statement, a stage of op (core.StageCatalog), bounded by
// the provider's catalog timeout (backend.CatalogReader).
type Catalog interface {
	ReadCatalog(ctx context.Context, op backend.Request, tables []string) (core.Catalog, error)
}

// Provider is the backend.Provider of the SQL provider cfg describes. A
// SQL provider supports every capability its dialect compiles: all but
// stemmed full-text search on SQLite (filter.SearchesLanguage).
func Provider(cfg Config) backend.Provider {
	observing := backend.NewObserving(cfg.Name, cfg.Observer)
	e := executor{observing: observing, conn: cfg.DB, dialect: cfg.Dialect, settle: cfg.Settle}
	capabilities := backend.AllCapabilities
	if !filter.SearchesLanguage(cfg.Dialect) {
		capabilities &^= backend.LanguageSearch
	}
	p := backend.Provider{Name: cfg.Name, Dialect: cfg.Dialect, DB: database{executor: e, db: cfg.DB}, Capabilities: capabilities}
	if cfg.Catalog != nil {
		p.Catalog = catalogReader{observing: observing, catalog: cfg.Catalog}
	}
	return p
}

// catalogReader reads a database's catalog for the root package
// (backend.CatalogReader): each read a request of operation check,
// reported to the provider's observer as its other requests are.
type catalogReader struct {
	// observing is nil for a provider without an observer.
	observing *backend.Observing
	catalog   Catalog
}

func (c catalogReader) ReadCatalog(ctx context.Context, table string, tables []string) (core.Catalog, error) {
	op := c.observing.Request(table, core.OperationCheck)
	read, err := c.catalog.ReadCatalog(ctx, op, tables)
	return read, err
}

// NewTx is tx, a transaction of the application's own a provider package
// wraps (quarrysql.Tx, quarrypgx.Tx), as a backend.Tx. A resource runs in it
// through its provider's database (backend.DB.Join), under that database's
// dialect, settle timeout and observer; the transaction's own commit and
// rollback, which no provider began, are reported to none.
func NewTx(tx Tx) backend.Tx {
	wrapped := transaction{tx: tx}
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
	begun := transaction{tx: tx}
	if d.observing != nil {
		begun.observing = d.observing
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
	tx Tx
	// observing is the observer of the database that began the
	// transaction; nil for one no observer watches, or the application's
	// own (NewTx).
	observing *backend.Observing
	// settled is set once the transaction commits or rolls back; nil when
	// observing is, so an unobserved transaction allocates nothing for it.
	settled *atomic.Bool
}

// request is the transaction's own request, whose stages are its commit
// and rollback.
func (t transaction) request() backend.Request {
	request := t.observing.Request("", core.OperationTransaction)
	return request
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
	err := t.request().Settle(ctx, core.StageCommit, commit, t.rollback)
	return err
}

func (t transaction) Rollback(ctx context.Context) error {
	if t.settled == nil || t.settled.Load() {
		err := t.tx.Rollback(ctx)
		return err
	}
	err := t.request().Settle(ctx, core.StageRollback, t.rollback, t.rollback)
	return err
}

// rollback rolls an observed transaction back; it is settled from then on,
// whether the ROLLBACK succeeds or not.
func (t transaction) rollback(ctx context.Context) error {
	t.settled.Store(true)
	err := t.tx.Rollback(ctx)
	return err
}
