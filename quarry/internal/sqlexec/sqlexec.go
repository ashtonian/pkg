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
	"sync"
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
	// Reader, when set, is the handle the reads outside a transaction run
	// on (backend.Provider.Reader): lists, facets and gets, each statement
	// in a snapshot of its own or in a read-only transaction of the
	// reader's (Conn.Snapshot). Nothing is written on it.
	Reader Conn
	// Settle bounds each statement that settles an update (Settle); it
	// must be positive.
	Settle time.Duration
	// Observer is told of every stage; nil for none.
	Observer core.Observer
	// Catalog reads the database's catalog for the root package's check
	// (backend.CatalogReader); nil for a provider that reads none
	// (quarrysql.SkipCatalogCheck).
	Catalog Catalog
	// TxCatalog, when set, is the catalog read in tx, a transaction a
	// resource joins, which a request in it reads its check in rather than
	// on DB (backend.CatalogReader): set by a provider whose transaction
	// may hold the one connection a read on DB would wait for, and which a
	// failed read leaves as it was (quarrysql). Nil, or a nil Catalog for
	// tx, reads on DB.
	TxCatalog func(tx Tx) Catalog
}

// Catalog reads the catalog of a provider's database: the columns of
// tables and, unless the provider skips them, their constraints, a stage
// of op (core.StageCatalog), bounded by the provider's catalog timeout
// (backend.CatalogReader).
type Catalog interface {
	ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error)
}

// Provider is the backend.Provider of the SQL provider cfg describes. A
// SQL provider supports every capability its dialect compiles: all but
// stemmed full-text search on SQLite (filter.SearchesLanguage).
func Provider(cfg Config) backend.Provider {
	observing := backend.NewObserving(cfg.Name, cfg.Observer)
	keys := &keyConstraints{}
	e := executor{observing: observing, conn: cfg.DB, dialect: cfg.Dialect, settle: cfg.Settle, keys: keys, attempt: 1}
	capabilities := backend.AllCapabilities
	if !filter.SearchesLanguage(cfg.Dialect) {
		capabilities &^= backend.LanguageSearch
	}
	db := database{executor: e, db: cfg.DB}
	if cfg.Catalog != nil {
		db.txCatalog = cfg.TxCatalog
	}
	p := backend.Provider{Name: cfg.Name, Dialect: cfg.Dialect, DB: db, Capabilities: capabilities}
	if cfg.Reader != nil {
		reader := e
		reader.observing = observing.OnReader()
		reader.conn = cfg.Reader
		p.Reader = reader
	}
	if cfg.Catalog != nil {
		p.Catalog = catalogReader{observing: observing, catalog: cfg.Catalog, keys: keys}
	}
	return p
}

// catalogReader reads a database's catalog for the root package
// (backend.CatalogReader): each read a request of operation check,
// reported to the provider's observer as its other requests are. It keeps
// the name of each table's key constraint the read finds (keys).
type catalogReader struct {
	// observing is nil for a provider without an observer.
	observing *backend.Observing
	catalog   Catalog
	keys      *keyConstraints
}

func (c catalogReader) ReadCatalog(ctx context.Context, table string, tables []string) (backend.CatalogRead, error) {
	op := c.observing.Request(table, core.OperationCheck)
	read, err := c.catalog.ReadCatalog(ctx, op, tables)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	c.keys.keep(read.Constraints)
	return read, nil
}

// keyConstraints are the names of the tables' key constraints, by table,
// as the provider's catalog reads found them: a database that reports the
// name of the constraint a write violated and not its columns
// (PostgreSQL, CockroachDB) tells a violation of the key from one of
// another unique constraint by it (backend.Resource.ConstraintError). It
// holds an entry per table a read found a key of, so it grows no larger
// than the schema; a table never read, as under SkipCatalogCheck, has
// none.
type keyConstraints struct {
	names sync.Map // table → string
}

// keep records the key constraint of each table of constraints that has
// a named one.
func (k *keyConstraints) keep(constraints map[string]backend.TableConstraints) {
	for table, c := range constraints {
		for _, index := range c.Unique {
			if index.Primary && index.Name != "" {
				k.names.Store(table, index.Name)
			}
		}
	}
}

// of is the name of table's key constraint, "" when no read found one.
func (k *keyConstraints) of(table string) string {
	name, ok := k.names.Load(table)
	if !ok {
		return ""
	}
	held := name.(string)
	return held
}

// NewTx is tx, a transaction of the application's own a provider package
// wraps (quarrysql.Tx, quarrypgx.Tx), as a backend.Tx. A resource runs in it
// through its provider's database (backend.DB.Join), under that database's
// dialect, settle timeout and observer; the transaction's own commit and
// rollback, which no provider began, are reported to none.
func NewTx(tx Tx) backend.Tx {
	wrapped := transaction{tx: tx, attempt: 1}
	return wrapped
}

// executor runs composed requests on conn, compiled for dialect, each
// write settling within settle (execute.go), and reports their stages to
// observer as provider's. keys are the tables' key constraints its catalog
// reads found, which name a violation of the key.
type executor struct {
	// observing is nil for a provider without an observer.
	observing *backend.Observing
	conn      Conn
	dialect   filter.Dialect
	settle    time.Duration
	keys      *keyConstraints
	// attempt is the attempt of the transaction conn is (Begin), which
	// every request reports; 1 outside one.
	attempt int
}

// violation is how a statement of a write of res reports a constraint it
// violates (Step.Violation): as res's *core.ConstraintError, of the batch
// row index, -1 when the statement wrote several.
func (e executor) violation(res *backend.Resource, index int) func(backend.Violation) error {
	violation := func(v backend.Violation) error {
		err := res.ConstraintError(v, e.keys.of(res.Table), index)
		return err
	}
	return violation
}

// request is the executor's request of operation name on table.
func (e executor) request(table string, name core.Operation) backend.Request {
	request := e.observing.Request(table, name)
	request.Attempt = e.attempt
	return request
}

// in is the executor, as configured, sending its statements on conn.
func (e executor) in(conn Conn, attempt int) executor {
	e.conn = conn
	e.attempt = attempt
	return e
}

// database is a SQL provider's database as a backend.DB. txCatalog is
// Config.TxCatalog, nil for a provider that reads no catalog.
type database struct {
	executor
	db        DB
	txCatalog func(tx Tx) Catalog
}

func (d database) Begin(ctx context.Context, attempt int) (backend.Tx, error) {
	op := d.request("", core.OperationTransaction)
	op.Attempt = attempt
	tx, err := d.db.Begin(ctx, op)
	if err != nil {
		return nil, err
	}
	begun := transaction{tx: tx, attempt: attempt}
	if d.observing != nil {
		begun.observing = d.observing
		begun.settled = new(atomic.Bool)
	}
	return begun, nil
}

// Attempts runs attempt as the database runs its own transactions again
// (DB.Attempts), its stages and attempts reported as a transaction's.
func (d database) Attempts(ctx context.Context, attempt func(n int) (again bool, err error)) error {
	op := d.request("", core.OperationTransaction)
	err := d.db.Attempts(ctx, op, func(op backend.Request) (bool, error) {
		again, err := attempt(op.Attempt)
		return again, err
	})
	return err
}

// Join runs requests in tx, a transaction of a SQL provider (Begin, NewTx),
// under d's dialect, settle timeout and observer: a transaction the
// application wrapped names no provider's configuration, so the resource's
// provider supplies it. Where the provider reads the catalog in tx
// (Config.TxCatalog), the executor reads it there.
func (d database) Join(tx backend.Tx) (backend.Executor, error) {
	t, ok := tx.(transaction)
	if !ok {
		return nil, errNotJoinable
	}
	joined := d.in(t.tx, t.attempt)
	if d.txCatalog == nil {
		return joined, nil
	}
	inTx := d.txCatalog(t.tx)
	if inTx == nil {
		return joined, nil
	}
	reader := catalogReader{observing: d.observing, catalog: inTx, keys: d.keys}
	reading := catalogTx{executor: joined, catalogReader: reader}
	return reading, nil
}

// catalogTx is a joined transaction's executor that reads the catalog in
// the transaction (Config.TxCatalog, backend.CatalogReader).
type catalogTx struct {
	executor
	catalogReader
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
	// attempt is the run of the application's transaction this is
	// (backend.DB.Begin).
	attempt int
}

// request is the transaction's own request, whose stages are its commit
// and rollback.
func (t transaction) request() backend.Request {
	request := t.observing.Request("", core.OperationTransaction)
	request.Attempt = t.attempt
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
