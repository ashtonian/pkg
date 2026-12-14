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
	"errors"
	"fmt"
	"time"

	"github.com/ashtonian/pkg/quarry"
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
