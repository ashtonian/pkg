// Package quarrysql is quarry's SQLite provider. Open opens a SQLite
// database from Config through modernc.org/sqlite, with the SQL functions
// quarry's SQLite plans call registered, and returns the provider on it
// (Database). New opens a quarry.Provider over a *sql.DB the application
// opened itself, on any SQLite driver that has the functions (Register,
// RegisterOn, Functions). Every resource built on the provider
// (quarry.New) compiles for filter.SQLiteDialect and runs its requests on
// that database, and its reads outside a transaction on a read-only pool
// of the same file when it was opened with one (Reader); Tx wraps a
// transaction of
// the application's own for a resource to run in (quarry.Resource.In). Rows
// scan through the resource's row contract (quarry.RowScanner), which
// decodes the JSON text SQLite stores documents and arrays in and parses
// its timestamp text. New refuses a database whose SQLite is older than
// MinSQLiteVersion, the oldest release the plans run on.
//
// SQLite has no exact decimal type: a NUMERIC column or a json_extract
// result holds a double, so filter.SQLiteDialect compares, orders and
// facets decimals, and bounds an int or float path's number members,
// through deterministic functions instead. It has no geometry either, so
// geo filters on a JSONB point call functions that decide them as PostGIS
// does.
//
//   - parse_decimal(x) is the canonical decimal text (core.DecimalText) of
//     x, or NULL: equality, sets and facet keys compare it.
//   - parse_decimal_key(x) is a BLOB that orders bytewise as the decimal x,
//     or NULL: ranges, ORDER BY and keyset seeks compare it.
//   - parse_decimal_float32(x) is the canonical decimal text of x rounded
//     to float32, or NULL: the facet key of a float32 field's REAL column.
//
// x is a decimal column's value (an INTEGER, a REAL, or TEXT holding a JSON
// number literal) or a document member as SQLite's `->` operator returns
// it: a JSON number literal as written, or a JSON string literal holding a
// decimal in plain notation, as filter.PathValue reads a decimal member.
// An int or float path reads a number member through parse_decimal when
// its literal has an exponent or runs past core.MaxDecimalDigits
// characters, so a plan that filters, sorts or facets such a path needs
// the functions too. Anything else is NULL, so a filter treats it as
// missing.
//
//   - parse_geo_near(point, latKey, lonKey, lat, lon, meters) is 1 when the
//     stored point lies within meters of (lat, lon) by the WGS 84 geodesic
//     distance, as PostGIS measures geography, else 0: $near.
//   - parse_geo_in_box(point, latKey, lonKey, south, north, west, east) is
//     1 when the stored point lies in the box or on its edge, else 0:
//     $within and $intersects a box.
//   - parse_geo_covered_by(point, latKey, lonKey, polygon) is 1 when the
//     stored point lies in the polygon (a WKB blob) or on its boundary, else
//     0: $within and $intersects a polygon.
//
// point is the stored point's JSON text; its latKey and lonKey members are
// read as PostgreSQL reads (doc->>'lat')::float8, a duplicated member by its
// last value. Each function is NULL when the point is: NULL, not an object,
// or a member missing, null or no number. An operand of the wrong type is
// an error on every row, one whose point is NULL included.
//
// Nor has it a network type, and an inet's or cidr's text does not order
// as PostgreSQL orders the values:
//
//   - parse_network_key(x) is a BLOB that orders bytewise as PostgreSQL
//     orders the inet or cidr value whose text x is (core.NetworkKey), or
//     NULL for NULL: a network key column's ORDER BY and keyset seeks
//     compare it. Anything else is an error, which fails the statement.
//
// Nor has it an interval type, and PostgreSQL compares intervals by value,
// a month as 30 days and a day as 24 hours, which no spelling's text does:
//
//   - parse_interval_key(x) is a BLOB equal exactly where PostgreSQL holds
//     the intervals equal and ordered bytewise as it orders them
//     (core.IntervalKey), for x an interval's ISO 8601 text, so P1M, P30D
//     and PT720H share one; NULL for NULL and for anything else, which
//     then equals no interval. An interval filter compares both sides
//     through it.
//
// SQLite stores what another writer wrote as it was written, where
// PostgreSQL's typed columns hold one text per value, so an update that
// skips unchanged rows compares a column whose text can spell one value
// more than one way by value too:
//
//   - parse_canonical(x, kind) is the form two stored values of one value
//     share — a document as jsonb's text compares it, each number exactly;
//     an array element by element by each element's value; a decimal,
//     UUID, timestamp or value type by its canonical text — NULL for NULL,
//     x itself where it is a scalar that holds no value of kind, and an
//     error where it is a document or array that holds no JSON value.
//     patch.ComposedPatch.Apply compares the same form.
//
// A statement on a connection without the functions fails with SQLite's
// "no such function: parse_decimal" rather than comparing a rounded double.
//
// SQLite has no row lock: a write that reads before it writes (a
// SkipUnchanged plan's Current, a batch's preimages) holds its targets only
// while it holds the write lock from its read to its write. The provider
// begins the transactions it settles itself, a write's own and
// Provider.Begin's, with BEGIN IMMEDIATE, which takes the lock as the
// transaction begins, waiting for it up to the connection's busy timeout,
// whatever mode the connection string names. database/sql begins an
// application's *sql.Tx in that mode, so one passed to Tx is begun on a
// connection with _txlock=immediate, as Open's are. A database the
// application opens for New also takes _busy_timeout, which
// modernc.org/sqlite leaves at 0, failing at once, and
// _pragma=foreign_keys(1), which SQLite leaves off: without it the catalog
// check refuses every has-many whose OnDelete is not Orphan. The README's SQLite
// configuration covers the journal mode, the busy timeout, the transaction
// mode and backups.
package quarrysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// Name is the provider's name in configuration (quarry.Provider.Name).
const Name = "sqlite"

// savepoint names the savepoint a write takes in a caller's transaction.
const savepoint = "quarrysql_update"

// Option configures New.
type Option func(*options)

type options struct {
	settle         time.Duration
	catalog        time.Duration
	skip           bool
	requireTenancy bool
	observer       quarry.Observer
	// reader is Reader's database, readerSet whether Reader was given.
	reader    *sql.DB
	readerSet bool
}

// SettleTimeout bounds each statement that settles a write in a
// transaction the resource is scoped to (quarry.Resource.In): RELEASE
// SAVEPOINT and ROLLBACK TO SAVEPOINT. It must be positive; the default is
// quarry.DefaultSettleTimeout. The COMMIT or ROLLBACK of a transaction the
// provider begins itself takes no deadline, since an interrupted COMMIT
// could have taken effect; SQLite runs it in process, and its wait for a
// lock is the busy timeout's.
func SettleTimeout(d time.Duration) Option {
	settleTimeout := func(o *options) { o.settle = d }
	return settleTimeout
}

// CatalogTimeout bounds each read of the database's catalog that checks
// the tables, unique constraints and has-many rules resources declare
// (quarry.Provider.Check, and a resource's first request): its only bound,
// since one read answers every caller waiting on it, whatever the context
// of the one that started it. It must be positive; the default is
// quarry.DefaultCatalogTimeout.
func CatalogTimeout(d time.Duration) Option {
	option := func(o *options) { o.catalog = d }
	return option
}

// SkipCatalogCheck reads no catalog, for a database whose schema the
// connection cannot inspect: the provider checks nothing and
// quarry.Provider.Check returns nil. A table or a column a resource names
// that the database lacks then fails the statements that name it, with
// SQLite's "no such table" or "no such column", where the check refuses
// the resource with quarry.ErrTableNotFound or quarry.ErrColumnNotFound;
// and a unique constraint a resource declares
// (quarry.Unique) that no index holds goes unnoticed until a write
// violates the index the database does hold; and no has-many's OnDelete
// is held to the schema's foreign keys. Violations are named alike either
// way: SQLite reports a violation's columns, by which the provider finds
// the declared constraint or the key.
func SkipCatalogCheck() Option {
	option := func(o *options) { o.skip = true }
	return option
}

// RequireTenancy holds every resource built on the provider to a tenancy
// decision: quarry.Definition.Bind, quarry.Model.Bind and quarry.New
// refuse one that declares neither quarry.TenantColumn nor quarry.Global
// with quarry.ErrTenancyUndeclared, so a multi-tenant application fails
// at startup rather than serve a table whose tenant column it forgot.
// Without it a resource may declare neither, as a single-tenant
// application's do.
func RequireTenancy() Option {
	option := func(o *options) { o.requireTenancy = true }
	return option
}

// Observer reports every stage the provider runs to o: each statement of
// a resource's requests, and each that begins or settles a transaction or
// savepoint (quarry.Observer). The commit and rollback of a transaction the
// application began and wrapped (Tx) are its own, and not reported.
// Without it nothing is reported, at the cost of one check a stage. A
// typed nil pointer is an observer, not none (quarry.Observer).
func Observer(o quarry.Observer) Option {
	observer := func(opts *options) { opts.observer = o }
	return observer
}

// Reader runs the reads outside a transaction on db, a pool of read-only
// connections to New's database file: lists, facets and gets, and the
// deferred read transaction of a one-snapshot read (quarry.OneSnapshot).
// Every write, every read in a transaction (quarry.Resource.In), and every
// read that asks for the writer (quarry.Primary) runs on New's database,
// as do the catalog check and the application's own statements
// (quarry.Resource.QueryStatement). In WAL mode (journal_mode=WAL) a read never
// waits for the writer, nor the writer for a read, so several readers read
// beside the one writer connection (max_open_conns 1) while it writes, and
// see every write it committed; in the default rollback journal a read
// holds off the writer's commit until it ends. Open db with the quarry
// functions (Register) and _pragma=query_only(1), so that no statement
// writes on it. New reads sqlite_version() on db as on its own, and
// refuses a nil database, New's own, and one whose main database is not
// New's file: another file, or an in-memory database, which no other pool
// shares as a file. db is the application's, and stays open and owned by
// it. The stages that run on it report quarry.Stage.Reader.
func Reader(db *sql.DB) Option {
	reader := func(o *options) { o.reader, o.readerSet = db, true }
	return reader
}

// New opens the SQLite provider over db: it reads sqlite_version() once
// under ctx and refuses a release older than MinSQLiteVersion with a
// *VersionError, so no statement meets a library that misreads it. db is
// the application's, and stays open and owned by it; the provider runs
// every resource's statements on it.
func New(ctx context.Context, db *sql.DB, opts ...Option) (*quarry.Provider, error) {
	provider, err := newProvider(ctx, db, MinSQLiteVersion, opts)
	return provider, err
}

// newProvider is New requiring SQLite need.
func newProvider(ctx context.Context, db *sql.DB, need string, opts []Option) (*quarry.Provider, error) {
	p, err := newBackend(ctx, db, need, opts)
	if err != nil {
		return nil, err
	}
	provider, err := quarry.NewProvider(p)
	return provider, err
}

// newBackend is the backend.Provider New opens over db, requiring SQLite
// need.
func newBackend(ctx context.Context, db *sql.DB, need string, opts []Option) (backend.Provider, error) {
	if db == nil {
		err := errors.New("quarrysql: nil database")
		return backend.Provider{}, err
	}
	o := options{settle: quarry.DefaultSettleTimeout, catalog: quarry.DefaultCatalogTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	switch {
	case o.settle <= 0:
		err := fmt.Errorf("quarrysql: settle timeout %s: must be positive", o.settle)
		return backend.Provider{}, err
	case o.catalog <= 0:
		err := fmt.Errorf("quarrysql: catalog timeout %s: must be positive", o.catalog)
		return backend.Provider{}, err
	case o.readerSet && o.reader == nil:
		err := errors.New("quarrysql: reader: nil database")
		return backend.Provider{}, err
	case o.readerSet && o.reader == db:
		err := errors.New("quarrysql: reader: the writer's database; pass a read-only pool of its file, or no reader")
		return backend.Provider{}, err
	}
	version, err := libraryVersion(ctx, db, false)
	if err != nil {
		return backend.Provider{}, err
	}
	err = checkVersion(version, need, false)
	if err != nil {
		return backend.Provider{}, err
	}
	cfg := sqlexec.Config{Name: Name, Dialect: filter.SQLiteDialect{}, DB: database{db: db}, Settle: o.settle, Observer: o.observer}
	if o.readerSet {
		err = checkReader(ctx, db, o.reader, need)
		if err != nil {
			return backend.Provider{}, err
		}
		cfg.Reader = database{db: o.reader}
	}
	if !o.skip {
		cfg.Catalog = catalog{on: database{db: db}, timeout: o.catalog}
		// A transaction holding a pool's only connection (max_open_conns
		// 1, the default) would wait out a read on the database, so a
		// request in it reads its check there, which a failed read leaves
		// as it was. On a larger pool the read takes another connection,
		// and a deferred transaction's snapshot begins at its own first
		// statement, not at quarry's read.
		cfg.TxCatalog = func(tx sqlexec.Tx) sqlexec.Catalog {
			stats := db.Stats()
			if stats.MaxOpenConnections != 1 {
				return nil
			}
			c := catalog{on: tx, timeout: o.catalog}
			return c
		}
	}
	p := sqlexec.Provider(cfg)
	p.RequireTenancy = o.requireTenancy
	return p, nil
}

// checkReader refuses reader as a reader handle beside db (Reader): a
// SQLite older than need, or a pool whose main database is not db's file.
func checkReader(ctx context.Context, db, reader *sql.DB, need string) error {
	version, err := libraryVersion(ctx, reader, true)
	if err != nil {
		return err
	}
	err = checkVersion(version, need, true)
	if err != nil {
		return err
	}
	file, err := mainFile(ctx, db, false)
	if err != nil {
		return err
	}
	if file == "" {
		err = errors.New("quarrysql: reader: the writer's database is in memory, which no other pool shares as a file; open no reader")
		return err
	}
	readerFile, err := mainFile(ctx, reader, true)
	if err != nil {
		return err
	}
	if readerFile != file {
		err = errors.New("quarrysql: reader: its main database is not the writer's file")
		return err
	}
	return nil
}

// mainFile is the file of db's main database, "" for one in memory or
// temporary (pragma_database_list); reader marks the reader handle's
// database (handlePrefix).
func mainFile(ctx context.Context, db *sql.DB, reader bool) (string, error) {
	var file string
	err := db.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file)
	if err != nil {
		err = fmt.Errorf("%sreading the main database's file: %w", handlePrefix(reader), err)
		return "", err
	}
	return file, nil
}

// Tx is tx, a transaction the application began on the provider's
// database, as one a resource runs in (quarry.Resource.In), so that the
// application's statements and quarry's commit together. A write in it
// runs under a savepoint. Commit or roll back tx itself, or through the
// returned Tx. database/sql begins tx in the mode the connection string
// names: an update that reads before it writes holds its targets only if
// that mode is IMMEDIATE (_txlock=immediate), as it is on Open's database.
func Tx(tx *sql.Tx) *quarry.Tx {
	joinable := sqlexec.NewTx(transaction{openTx: openTx{q: tx}, tx: tx})
	wrapped := quarry.NewTx(backend.Transaction{Provider: Name, Tx: joinable})
	return wrapped
}

// database is the provider's *sql.DB.
type database struct {
	db *sql.DB
}

func (d database) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, d.db, steps)
	return err
}

// Transact runs apply in a write transaction (beginWrite, inTransaction)
// on a connection taken under ctx, so the wait for one keeps ctx's
// deadline.
func (d database) Transact(ctx context.Context, op backend.Request, _ time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	conn, err := d.begin(ctx, op, beginWrite)
	if err != nil {
		return err
	}
	// Close fails only on a second close. It runs after inTransaction's
	// own deferred settle, which ends the transaction holding conn.
	defer func() { _ = conn.Close() }()
	err = inTransaction(ctx, op, conn, func() error {
		applyErr := apply(openTx{q: conn}, op)
		return applyErr
	})
	return err
}

// Snapshot runs read in a read transaction (beginRead, inTransaction) on a
// connection taken under ctx, so the wait for one keeps ctx's deadline.
func (d database) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	conn, err := d.begin(ctx, op, beginRead)
	if err != nil {
		return err
	}
	// Close fails only on a second close. It runs after inTransaction's
	// own deferred settle, which ends the transaction holding conn.
	defer func() { _ = conn.Close() }()
	err = inTransaction(ctx, op, conn, func() error {
		readThroughErr := sqlexec.ReadThrough(ctx, openTx{q: conn}, op, read)
		return readThroughErr
	})
	return err
}

// begin takes a connection under ctx and begins a transaction on it with
// start, together op's begin stage. A connection whose BEGIN failed began
// nothing, and goes back to the pool as it came; one a panic keeps from the
// caller, the observer's as the stage ends included, is rolled back first,
// so it goes back outside any transaction.
func (d database) begin(ctx context.Context, op backend.Request, start func(context.Context, *sql.Conn) error) (*sql.Conn, error) {
	var conn *sql.Conn
	handed := false
	defer func() {
		if conn != nil && !handed {
			_ = rollback(ctx, conn)
			_ = conn.Close()
		}
	}()
	err := op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		conn, err = d.db.Conn(ctx)
		if err != nil {
			return err
		}
		err = start(ctx, conn)
		if err != nil {
			err = joinClose(err, conn)
			conn = nil
		}
		return err
	})
	if err != nil {
		err = quarry.StatementFailed(op.Table, core.StageBegin, "", err)
		return nil, err
	}
	handed = true
	return conn, nil
}

// joinClose is err, a BEGIN's failure on conn, with conn returned to the
// pool, joined with that failure too if it fails.
func joinClose(err error, conn *sql.Conn) error {
	closed := conn.Close()
	if closed != nil {
		err = errors.Join(err, closed)
		return err
	}
	return err
}

// Begin begins a write transaction (beginWrite) on a connection taken
// under ctx, so the wait for one keeps ctx's deadline, as op's begin stage
// (begin). The transaction is not bound to ctx's cancellation: it holds the
// connection until Commit or Rollback.
func (d database) Begin(ctx context.Context, op backend.Request) (sqlexec.Tx, error) {
	conn, err := d.begin(ctx, op, beginWrite)
	if err != nil {
		return nil, err
	}
	begun := &ownTransaction{conn: conn}
	return begun, nil
}

// Attempts runs attempt once: SQLite's writer transaction holds every
// other writer off, so no transaction is aborted to keep them
// serializable (sqlexec.DB.Attempts).
func (d database) Attempts(_ context.Context, op backend.Request, attempt func(op backend.Request) (again bool, err error)) error {
	_, err := attempt(op)
	return err
}

// ownTransaction is a transaction the provider began on a connection of
// its database (database.Begin), which it holds until settled and then
// returns to the pool.
type ownTransaction struct {
	// conn is nil once the transaction is settled.
	conn *sql.Conn
}

// statements is what the transaction's statements run on: its connection,
// or, once it is settled, a querier that refuses them.
func (t *ownTransaction) statements() querier {
	if t.conn == nil {
		return settled{}
	}
	return t.conn
}

func (t *ownTransaction) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := openTx{q: t.statements()}.Send(ctx, op, steps...)
	return err
}

func (t *ownTransaction) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	err := openTx{q: t.statements()}.Transact(ctx, op, settle, apply)
	return err
}

func (t *ownTransaction) Snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := openTx{q: t.statements()}.Snapshot(ctx, op, settle, read)
	return err
}

func (t *ownTransaction) Commit(ctx context.Context) error {
	if t.conn == nil {
		return sql.ErrTxDone
	}
	conn := t.conn
	t.conn = nil
	// Close fails only on a second close: commit discarded conn.
	defer func() { _ = conn.Close() }()
	err := commit(ctx, conn)
	return err
}

func (t *ownTransaction) Rollback(ctx context.Context) error {
	if t.conn == nil {
		return nil
	}
	conn := t.conn
	t.conn = nil
	// Close fails only on a second close: rollback discarded conn.
	defer func() { _ = conn.Close() }()
	err := rollback(ctx, conn)
	return err
}

// settled is the querier of a settled transaction: it refuses every
// statement with sql.ErrTxDone, as a settled *sql.Tx does.
type settled struct{}

func (settled) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, sql.ErrTxDone
}

func (settled) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, sql.ErrTxDone
}

// transaction is the application's transaction on the provider's database
// (Tx), settled through database/sql.
type transaction struct {
	openTx
	tx *sql.Tx
}

func (t transaction) Commit(context.Context) error {
	err := t.tx.Commit()
	return err
}

func (t transaction) Rollback(context.Context) error {
	err := t.tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// openTx sends statements in a transaction already open on q: a
// connection the provider began one on, or the application's *sql.Tx.
// Transact takes a savepoint of it.
type openTx struct {
	q querier
}

func (o openTx) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, o.q, steps)
	return err
}

func (o openTx) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	err := underSavepoint(ctx, op, settle, o.q, apply)
	return err
}

// Snapshot runs read in the transaction, which holds one snapshot: a
// SQLite transaction reads one state of the database from its first
// statement to its end, beside its own writes.
func (o openTx) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := sqlexec.ReadThrough(ctx, o, op, read)
	return err
}

// inTransaction runs body in the transaction begun on conn, an update's
// write transaction (beginWrite) or a one-snapshot list's read one
// (beginRead), committed once body succeeds and rolled back otherwise, or
// as a panic unwinds, body's or the observer's as the commit or rollback
// stage starts, so conn goes back to the pool outside any transaction. The
// statements in it take ctx; the ones that begin and settle it take ctx's
// values without its cancellation. SQLite's commit never leaves its
// outcome unknown, so quarry.ErrCommitUnknown is not one of its errors.
func inTransaction(ctx context.Context, op backend.Request, conn *sql.Conn, body func() error) error {
	settled := false
	settle := func(end func(context.Context, *sql.Conn) error) func(context.Context) error {
		settle := func(ctx context.Context) error {
			settled = true
			err := end(ctx, conn)
			return err
		}
		return settle
	}
	undo := settle(rollback)
	defer func() {
		if !settled {
			// The panic goes on to the caller; the rollback's error has
			// nowhere to go.
			_ = op.Settle(ctx, core.StageRollback, undo, undo)
		}
	}()
	err := body()
	if err != nil {
		err = errors.Join(err, quarry.StatementFailed(op.Table, core.StageRollback, "", op.Settle(ctx, core.StageRollback, undo, undo)))
		return err
	}
	err = quarry.StatementFailed(op.Table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, settle(commit), undo))
	return err
}

// beginRead begins a read transaction on conn. BEGIN DEFERRED takes no
// lock until the first read, whose snapshot the transaction keeps to its
// end: in WAL mode beside a writer's commits, in rollback-journal mode by
// holding off a writer's commit until the read ends. It is DEFERRED
// whatever _txlock the DSN names, which sets the mode of database/sql's
// transactions alone, so a read never takes the write lock. It runs
// without ctx's cancellation, as a write's BEGIN does.
func beginRead(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "BEGIN DEFERRED")
	return err
}

// beginWrite begins a write transaction on conn. BEGIN IMMEDIATE takes
// SQLite's write lock as the transaction begins, waiting for it up to the
// busy timeout, so no other connection writes between an update's read and
// its write. A deferred transaction, the connection string's default,
// holds only a read snapshot until its first write, which fails with
// SQLITE_BUSY whatever the busy timeout once another connection has
// written since the read. The statement runs without ctx's cancellation:
// an interrupt could report a BEGIN that took effect as failed, and the
// connection would go back to the pool inside a transaction.
func beginWrite(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "BEGIN IMMEDIATE")
	return err
}

// commit commits the transaction open on conn, without ctx's cancellation,
// which could report a COMMIT that took effect as failed. A COMMIT that
// fails can leave the transaction open (SQLITE_BUSY while a reader holds
// the database in rollback-journal mode, a deferred foreign key it
// violates); it is rolled back then, so conn leaves no transaction open.
func commit(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "COMMIT")
	if err != nil {
		// The COMMIT's failure is the outcome; nothing is kept either way.
		_ = rollback(ctx, conn)
	}
	return err
}

// rollback rolls back the transaction open on conn, without ctx's
// cancellation, so conn goes back to the pool outside any transaction. A
// statement that failed can have rolled the whole transaction back already
// (a trigger's RAISE(ROLLBACK), SQLITE_FULL, an interrupt), and ROLLBACK
// then fails with nothing kept. SQLite refuses BEGIN inside a transaction,
// so a BEGIN that succeeds after a failed ROLLBACK shows that none is open,
// and the transaction it began ends at once. A connection still in a
// transaction is discarded, which ends it, rather than returned to the pool
// holding the write lock.
func rollback(ctx context.Context, conn *sql.Conn) error {
	settle := context.WithoutCancel(ctx)
	_, err := conn.ExecContext(settle, "ROLLBACK")
	if err == nil {
		return nil
	}
	_, probe := conn.ExecContext(settle, "BEGIN")
	if probe == nil {
		_, probe = conn.ExecContext(settle, "ROLLBACK")
	}
	if probe == nil {
		return nil
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	return err
}

// underSavepoint runs apply in the transaction open on q after a
// savepoint, released once apply succeeds and rolled back to otherwise, or
// as a panic unwinds, apply's or the observer's at any of the savepoint's
// stages, so the transaction keeps nothing apply wrote when it fails and
// stays usable.
func underSavepoint(ctx context.Context, op backend.Request, settle time.Duration, q querier, apply func(sqlexec.Conn, backend.Request) error) error {
	taken, settled := false, false
	undo := func(ctx context.Context) error {
		settled = true
		rollback := settleExec(ctx, settle, q, "ROLLBACK TO SAVEPOINT "+savepoint)
		release := settleExec(ctx, settle, q, "RELEASE SAVEPOINT "+savepoint)
		err := errors.Join(rollback, release)
		return err
	}
	// undoSavepoint is the rollback to savepoint stage: together the
	// rollback to the savepoint and its release.
	undoSavepoint := func() error {
		err := op.Settle(ctx, core.StageRollbackToSavepoint, undo, undo)
		err = quarry.StatementFailed(op.Table, core.StageRollbackToSavepoint, "", err)
		return err
	}
	defer func() {
		if taken && !settled {
			// The panic goes on to the caller; the undo's error has nowhere
			// to go.
			_ = undoSavepoint()
		}
	}()
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		_, err := q.ExecContext(ctx, "SAVEPOINT "+savepoint)
		taken = err == nil
		return err
	})
	if err != nil {
		err = quarry.StatementFailed(op.Table, core.StageSavepoint, "", err)
		return err
	}
	err = apply(openTx{q: q}, op)
	if err != nil {
		err = errors.Join(err, undoSavepoint())
		return err
	}
	release := func(ctx context.Context) error {
		settled = true
		settleExecErr := settleExec(ctx, settle, q, "RELEASE SAVEPOINT "+savepoint)
		return settleExecErr
	}
	err = op.Settle(ctx, core.StageReleaseSavepoint, release, undo)
	if err != nil {
		err = errors.Join(quarry.StatementFailed(op.Table, core.StageReleaseSavepoint, "", err), undoSavepoint())
		return err
	}
	return nil
}

// settleExec runs statement, one that settles the update, on q under a
// settle context of its own (sqlexec.Settle).
func settleExec(ctx context.Context, settle time.Duration, q querier, statement string) error {
	err := sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
		_, err := q.ExecContext(ctx, statement)
		return err
	})
	return err
}

// querier runs statements: *sql.DB, *sql.Conn and *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// send runs steps one after another on q, each a stage of op
// (backend.Request.RunSpan), stopping at the first that fails, its
// failure named as the step, a constraint violation reported as the
// step's (violation).
func send(ctx context.Context, op backend.Request, q querier, steps []sqlexec.Step) error {
	for _, step := range steps {
		err := op.RunSpan(ctx, step.Name, step.Relation, step.Args, func(ctx context.Context, span backend.StageSpan) error {
			err := run(ctx, q, step, span)
			err = sqlexec.Violated(step.Violation, err, violation)
			return err
		})
		if err != nil {
			err = quarry.StatementFailed(op.Table, step.Name, step.Relation, err)
			return err
		}
	}
	return nil
}

// run runs one step: a query whose rows its Read reads, or a statement
// whose changed rows its Changed is given, either counted as span's.
func run(ctx context.Context, q querier, step sqlexec.Step, span backend.StageSpan) error {
	if step.Read != nil {
		err := query(ctx, q, step, span)
		return err
	}
	res, err := q.ExecContext(ctx, step.SQL, step.Args...)
	if err != nil || step.Changed == nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	span.SetRows(n)
	step.Changed(n)
	return nil
}

// query runs step's query and hands its rows to step.Read, counted as
// span's, closing them after, as a panic in Read unwinds too.
func query(ctx context.Context, q querier, step sqlexec.Step, span backend.StageSpan) (err error) {
	rs, err := q.QueryContext(ctx, step.SQL, step.Args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rs.Close()) }()
	err = step.Read(span.Rows(rows{rs}))
	if err != nil {
		return err
	}
	err = rs.Err()
	return err
}

// rows are a statement's rows; SQLite reports no column types.
type rows struct{ *sql.Rows }

func (rows) Documents() []string { return nil }
