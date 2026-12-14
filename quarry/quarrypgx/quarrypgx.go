// Package quarrypgx is quarry's PostgreSQL provider. New opens a
// quarry.Provider over a pgx pool, and every resource built on it
// (quarry.New) compiles for filter.PostgresDialect and runs its
// requests on that pool, and its reads outside a transaction on a
// replica's when it was opened with one (Reader); Tx wraps a transaction
// of the application's own for a resource to run in (quarry.Resource.In).
// The statements of one step go to the database in one pgx batch, one
// round trip, over the transport quarrycrdb shares (internal/pgxconn). Rows
// scan through the resource's row contract
// (quarry.RowScanner), and a column PostgreSQL reports as json or jsonb is
// decoded as a stored document whether or not the resource declares its
// type.
//
// A transaction PostgreSQL aborts to keep transactions serializable
// (SQLSTATE 40001, under REPEATABLE READ or SERIALIZABLE) or to break a
// deadlock (40P01) is quarry.ErrSerialization, and kept nothing. By default
// the provider returns it at once (DefaultMaxAttempts), so the caller
// decides whether to run the request again. Given a retry policy (Retries,
// Config.MaxAttempts) it runs a write or a one-snapshot list in a
// transaction of its own, and a quarry.Provider.Transact function, again
// from its start, as quarrycrdb does by default; a write whose COMMIT went
// unanswered (quarry.ErrCommitUnknown) is never run again, nor is one in a
// transaction the application holds (Tx).
package quarrypgx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// Name is the provider's name in configuration (quarry.Provider.Name).
const Name = "postgres"

// savepoint names the savepoint a write takes in a caller's transaction.
const savepoint = "quarrypgx_update"

// transportConfig is what every pgx handle of the provider's shares
// (pgxconn.Config): its name and the savepoint a write takes. It names no
// SQLSTATE beyond 40003 as leaving a COMMIT's outcome unknown: PostgreSQL
// lifts statement_timeout before it commits, and its 57014 at COMMIT is a
// cancel during the deferred triggers, which rolled the transaction back.
func transportConfig() pgxconn.Config {
	cfg := pgxconn.Config{Provider: Name, Savepoint: savepoint}
	return cfg
}

// DefaultMaxAttempts is the most times the provider runs a transaction of
// its own when it is given no retry policy (Retries): once, returning a
// serialization failure or a deadlock to the caller. Under READ COMMITTED,
// PostgreSQL's default, quarry's own writes lock their rows in key order
// and abort only beside a writer that locks in its own order.
const DefaultMaxAttempts = 1

// Option configures New.
type Option func(*config)

type config struct {
	dialect filter.PostgresDialect
	settle  time.Duration
	catalog time.Duration
	// skipConstraints is SkipCatalogCheck's.
	skipConstraints bool
	requireTenancy  bool
	retry           quarry.RetryPolicy
	observer        quarry.Observer
	// reader is Reader's pool, readerSet whether Reader was given.
	reader    *pgxpool.Pool
	readerSet bool
}

// Collation is the code-point collation string sorts, keyset seeks and
// string ranges compile under (filter.PostgresDialect.Collation): the
// default, filter.CollationPgCUTF8, needs PostgreSQL 17; filter.CollationC
// serves PostgreSQL 14 to 16. New refuses a collation the server lacks.
func Collation(c filter.PostgresCollation) Option {
	collation := func(cfg *config) { cfg.dialect.Collation = c }
	return collation
}

// ContainmentMaxValues bounds the `$in` sets a jsonb path compares by
// containment (filter.PostgresDialect.ContainmentMaxValues): 0, the
// default, is filter.DefaultContainmentMaxValues, and a negative value
// compares no set by containment.
func ContainmentMaxValues(n int) Option {
	containmentMaxValues := func(cfg *config) { cfg.dialect.ContainmentMaxValues = n }
	return containmentMaxValues
}

// SettleTimeout bounds each statement that settles a transaction past the
// caller's cancellation: a write's COMMIT, ROLLBACK, RELEASE SAVEPOINT
// and ROLLBACK TO SAVEPOINT, the COMMIT and ROLLBACK of a transaction the
// provider began (quarry.Provider.Begin, quarry.Provider.Transact), and the
// ROLLBACK of a one-snapshot list that failed. The COMMIT and ROLLBACK of
// the application's transaction (Tx) run under the context it gives. It
// must be positive; the default is quarry.DefaultSettleTimeout.
func SettleTimeout(d time.Duration) Option {
	settleTimeout := func(cfg *config) { cfg.settle = d }
	return settleTimeout
}

// CatalogTimeout bounds each read of the database's catalog that checks
// what resources declare of their columns, unique constraints and
// has-many rules
// (quarry.Provider.Check, and a resource's first request): its only bound, since one read answers every
// caller waiting on it, whatever the context of the one that started it.
// It must be positive; the default is quarry.DefaultCatalogTimeout.
func CatalogTimeout(d time.Duration) Option {
	option := func(cfg *config) { cfg.catalog = d }
	return option
}

// SkipCatalogCheck reads no constraint from the database's catalog, for a
// role that cannot inspect the schema's indexes. The check then judges no
// unique constraint a resource declares (quarry.Unique), so one the
// migrations do not hold goes unnoticed until a write violates the index
// the database does hold, nor any has-many's OnDelete against the
// schema's foreign keys; and a violation of the key is not told from one
// of another unique constraint: its *quarry.ConstraintError has Key unset
// and the database's name of the key's constraint. A violation of a
// declared constraint is still named by it. The check still reads the
// columns and judges the enums resources declare.
func SkipCatalogCheck() Option {
	option := func(cfg *config) { cfg.skipConstraints = true }
	return option
}

// Retries sets how a write, or a one-snapshot list, in a transaction of
// its own, and a quarry.Provider.Transact function, runs again after
// PostgreSQL aborts it with a serialization failure (40001) or a deadlock
// (40P01), and a list after a COMMIT whose outcome is unknown too
// (quarry.RetryPolicy). A database whose transactions run at REPEATABLE
// READ or SERIALIZABLE (default_transaction_isolation) meets 40001 as a
// matter of course, and wants more than one attempt. The default,
// DefaultMaxAttempts, runs each once, backing off from
// quarry.DefaultRetryBackoff to quarry.DefaultRetryBackoffMax when the
// policy allows more.
func Retries(p quarry.RetryPolicy) Option {
	retries := func(cfg *config) { cfg.retry = p }
	return retries
}

// RequireTenancy holds every resource built on the provider to a tenancy
// decision: quarry.Definition.Bind, quarry.Model.Bind and quarry.New
// refuse one that declares neither quarry.TenantColumn nor quarry.Global
// with quarry.ErrTenancyUndeclared, so a multi-tenant application fails
// at startup rather than serve a table whose tenant column it forgot.
// Without it a resource may declare neither, as a single-tenant
// application's do.
func RequireTenancy() Option {
	option := func(cfg *config) { cfg.requireTenancy = true }
	return option
}

// Observer reports every stage the provider runs to o: each statement of
// a resource's requests, each that begins or settles a transaction or
// savepoint, and each wait for a pool's connection (quarry.StageAcquire)
// (quarry.Observer). The statements of one batch are sent together, so
// their stages start together and each ends as its result is read. Each
// attempt of a transaction the provider runs again (Retries) reports its
// stages anew, its number as quarry.Stage.Attempt. The commit and rollback
// of a transaction the application began and wrapped (Tx) are its own, and
// not reported. Without it nothing is reported, at
// the cost of one check a stage. A typed nil pointer is an observer, not
// none (quarry.Observer).
func Observer(o quarry.Observer) Option {
	observer := func(cfg *config) { cfg.observer = o }
	return observer
}

// Reader runs the reads outside a transaction on pool, the pool of a read
// replica or of a pooler that routes to one: lists, facets and gets, and
// the read-only transaction of a one-snapshot read (quarry.OneSnapshot),
// which a hot standby holds at REPEATABLE READ. Every write, every read in
// a transaction (quarry.Resource.In), and every read that asks for the
// writer (quarry.Primary) runs on New's pool, as do the catalog check and
// the application's own statements (quarry.Resource.QueryStatement). A replica
// applies the primary's commits after they return, so a read there may
// miss the caller's own last write: read that one with quarry.Primary.
// New checks pool's server as it checks its own, and refuses a nil pool
// and New's own. pool is the application's, and stays open and owned by
// it. The stages that run on it report quarry.Stage.Reader.
func Reader(pool *pgxpool.Pool) Option {
	reader := func(cfg *config) { cfg.reader, cfg.readerSet = pool, true }
	return reader
}

// New opens the PostgreSQL provider over pool: it checks under ctx that the
// server is PostgreSQL, not CockroachDB (quarrycrdb), and has the provider's
// collation, so no string comparison meets one it lacks. pool is the
// application's, and stays open and owned by it; the
// provider runs every resource's statements on it.
func New(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (*quarry.Provider, error) {
	p, err := newBackend(ctx, pool, opts)
	if err != nil {
		return nil, err
	}
	provider, err := quarry.NewProvider(p)
	return provider, err
}

// newBackend is the backend.Provider New opens over pool.
func newBackend(ctx context.Context, pool *pgxpool.Pool, opts []Option) (backend.Provider, error) {
	if pool == nil {
		err := errors.New("quarrypgx: nil pool")
		return backend.Provider{}, err
	}
	cfg := config{
		settle:  quarry.DefaultSettleTimeout,
		catalog: quarry.DefaultCatalogTimeout,
		retry:   quarry.RetryPolicy{MaxAttempts: DefaultMaxAttempts, Backoff: quarry.DefaultRetryBackoff, MaxBackoff: quarry.DefaultRetryBackoffMax},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	switch {
	case cfg.settle <= 0:
		err := fmt.Errorf("quarrypgx: settle timeout %s: must be positive", cfg.settle)
		return backend.Provider{}, err
	case cfg.catalog <= 0:
		err := fmt.Errorf("quarrypgx: catalog timeout %s: must be positive", cfg.catalog)
		return backend.Provider{}, err
	case cfg.dialect.Collation != filter.CollationPgCUTF8 && cfg.dialect.Collation != filter.CollationC:
		err := fmt.Errorf("quarrypgx: collation %d: no such collation", cfg.dialect.Collation)
		return backend.Provider{}, err
	}
	retryErr := cfg.retry.Check()
	if retryErr != nil {
		err := fmt.Errorf("quarrypgx: %w", retryErr)
		return backend.Provider{}, err
	}
	if cfg.readerSet {
		err := pgxconn.ReaderPool("quarrypgx", pool, cfg.reader)
		if err != nil {
			return backend.Provider{}, err
		}
	}
	// A product quarry does not know is left to the collation check.
	_, err := pgxconn.CheckServer(ctx, pool, "quarrypgx", pgxconn.ProductPostgreSQL)
	if err != nil {
		return backend.Provider{}, err
	}
	err = checkCollation(ctx, "quarrypgx", pool, cfg.dialect.Collation)
	if err != nil {
		return backend.Provider{}, err
	}
	dbConfig := transportConfig()
	dbConfig.Retry = pgxconn.Retrying("quarrypgx", cfg.retry)
	dbConfig.CatalogTimeout = cfg.catalog
	dbConfig.SkipConstraints = cfg.skipConstraints
	db := pgxconn.NewDB(pool, dbConfig)
	sqlConfig := sqlexec.Config{
		Name: Name, Dialect: cfg.dialect, DB: db, Settle: cfg.settle, Observer: cfg.observer, Catalog: db,
	}
	if cfg.readerSet {
		var reader pgxconn.DB
		reader, err = openReader(ctx, cfg)
		if err != nil {
			return backend.Provider{}, err
		}
		sqlConfig.Reader = reader
	}
	p := sqlexec.Provider(sqlConfig)
	p.RequireTenancy = cfg.requireTenancy
	return p, nil
}

// openReader checks the server of cfg's reader handle, as New checks its
// own, and returns it as the database reads run on, under cfg's retry
// policy.
func openReader(ctx context.Context, cfg config) (pgxconn.DB, error) {
	_, err := pgxconn.CheckServer(ctx, cfg.reader, "quarrypgx: reader", pgxconn.ProductPostgreSQL)
	if err != nil {
		return pgxconn.DB{}, err
	}
	err = checkCollation(ctx, "quarrypgx: reader", cfg.reader, cfg.dialect.Collation)
	if err != nil {
		return pgxconn.DB{}, err
	}
	readerConfig := transportConfig()
	readerConfig.Retry = pgxconn.Retrying("quarrypgx", cfg.retry)
	reader := pgxconn.NewDB(cfg.reader, readerConfig)
	return reader, nil
}

// checkCollation refuses a collation the database cannot compare its
// strings under, by comparing two strings under it as the plans' SQL does:
// pg_c_utf8 is missing before PostgreSQL 17 and in a database not encoded
// UTF8 (undefined_object, 42704). Its refusals start with name.
func checkCollation(ctx context.Context, name string, pool *pgxpool.Pool, c filter.PostgresCollation) error {
	const undefinedObject = "42704"
	var ok bool
	err := pool.QueryRow(ctx, "SELECT 'a' COLLATE "+c.String()+" < 'b'").Scan(&ok)
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	if answered && pgErr.Code == undefinedObject {
		err = fmt.Errorf("%s: collation %s: %s; on PostgreSQL 14 to 16 open the provider with Collation(filter.CollationC)", name, c, pgErr.Message)
		return err
	}
	if err != nil {
		err = fmt.Errorf("%s: checking collation %s: %w", name, c, err)
		return err
	}
	return nil
}

// Tx is tx, a transaction the application began on the provider's pool, as
// one a resource runs in (quarry.Resource.In), so that the application's
// statements and quarry's commit together. A write in it runs under a
// savepoint and is never run again (Retries): its quarry.ErrSerialization
// reaches the application, whose transaction is the unit to run again.
// Commit through the returned Tx, whose Commit reports a COMMIT that went
// unanswered as quarry.ErrCommitUnknown, as the provider's own transactions
// do; tx's own Commit returns pgx's error alone. Roll back through either.
func Tx(tx pgx.Tx) *quarry.Tx {
	joinable := sqlexec.NewTx(pgxconn.NewTx(tx, transportConfig()))
	wrapped := quarry.NewTx(backend.Transaction{Provider: Name, Tx: joinable})
	return wrapped
}
