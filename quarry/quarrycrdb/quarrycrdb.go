// Package quarrycrdb is quarry's CockroachDB provider. New opens a
// quarry.Provider over a pgx pool on a CockroachDB cluster, and every
// resource built on it (quarry.New) compiles for
// filter.CockroachDialect and runs its requests on that pool, and its reads
// outside a transaction on another's when it was opened with one (Reader),
// over the pgx transport it shares with quarrypgx
// (internal/pgxconn); Tx wraps a transaction of the application's own for a
// resource to run in (quarry.Resource.In), and FollowerRead begins one that
// reads a consistent snapshot a little in the past, which the replicas
// nearest the client can serve.
//
// The provider's transactions run at the session's isolation level
// (default_transaction_isolation), as quarrypgx's do on PostgreSQL:
// SERIALIZABLE unless the application sets READ COMMITTED, under which an
// update keeps its guarantees too, its targets locked as it reads them.
// CockroachDB aborts a transaction that conflicts with another (SQLSTATE
// 40001, quarry.ErrSerialization), which READ COMMITTED makes rare by
// retrying the statement itself. A write in a transaction of its own runs
// again from its start on 40001 alone, under a bounded, jittered backoff
// (RetryPolicy), until it commits, fails otherwise or runs out of attempts;
// a COMMIT whose outcome is unknown (quarry.ErrCommitUnknown) is never run
// again, as the write may have been applied. A list that reads one
// snapshot in a transaction of its own (quarry.OneSnapshot) runs again under
// the same policy on 40001 at any of its statements, its COMMIT included,
// and on a COMMIT whose outcome is unknown: a SERIALIZABLE read holds only
// once its COMMIT succeeds, and a read-only transaction has nothing to
// apply twice, so each attempt's rows are discarded and the next reads
// afresh. A transaction of the caller's is never run again: once it has
// read or written, CockroachDB aborts it whole, which no savepoint
// recovers, so the error reaches the caller to roll back and run its
// transaction again.
package quarrycrdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// Name is the provider's name in configuration (quarry.Provider.Name).
const Name = "cockroachdb"

// savepoint names the savepoint a write takes in a caller's transaction.
const savepoint = "quarrycrdb_update"

// The default retry policy (RetryPolicy).
const (
	DefaultMaxAttempts     = 5
	DefaultRetryBackoff    = 10 * time.Millisecond
	DefaultRetryBackoffMax = time.Second
)

// RetryPolicy bounds how a transaction of the provider's own, a write's
// or a one-snapshot list's, or an application's run by
// quarry.Provider.Transact, runs again after CockroachDB aborted it to keep
// transactions serializable (quarry.ErrSerialization), or, for a list, after
// a COMMIT whose outcome is unknown. Before the second attempt it waits a
// random time from zero to Backoff, and each later bound doubles up to
// MaxBackoff (full jitter), so transactions that conflicted spread out
// instead of meeting again. A request whose context has ended runs no
// further attempt, and a wait ends early when the context does.
type RetryPolicy struct {
	// MaxAttempts is the most times a transaction runs, its first included:
	// 1 never runs it again.
	MaxAttempts int
	// Backoff bounds the first wait and MaxBackoff every wait; both
	// positive, MaxBackoff at least Backoff.
	Backoff    time.Duration
	MaxBackoff time.Duration
	// Jitter picks each wait from zero to the bound it is given; nil is
	// math/rand/v2's N, uniform. A wait outside that range is held to it.
	// Concurrent updates call it at once.
	Jitter func(bound time.Duration) time.Duration
	// Sleep waits d, positive, or until ctx ends, returning ctx's cause; nil
	// waits on a timer. A wait of zero sleeps not at all.
	Sleep func(ctx context.Context, d time.Duration) error
}

// check refuses a policy out of range, naming the field.
func (p RetryPolicy) check() error {
	switch {
	case p.MaxAttempts < 1:
		err := fmt.Errorf("quarrycrdb: retry max attempts %d: must be at least 1", p.MaxAttempts)
		return err
	case p.Backoff <= 0:
		err := fmt.Errorf("quarrycrdb: retry backoff %s: must be positive", p.Backoff)
		return err
	case p.MaxBackoff < p.Backoff:
		err := fmt.Errorf("quarrycrdb: retry backoff max %s: must be at least the backoff (%s)", p.MaxBackoff, p.Backoff)
		return err
	}
	return nil
}

// run runs attempt, a transaction of the provider's own, until it
// succeeds, fails in a way the transport says another attempt cannot mend
// (pgxconn.Attempt), or has run MaxAttempts times, waiting out the backoff
// between attempts (pause) (pgxconn.Retry). Each attempt is op's copy with
// its number as Attempt, so its stages report it and the executor discards
// what the aborted one kept. A run that ran out of attempts, or whose
// context ended before another, says how many attempts ran.
func (p RetryPolicy) run(ctx context.Context, op backend.Request, attempt pgxconn.Attempt) error {
	for n := 1; ; n++ {
		op.Attempt = n
		again, err := attempt(op)
		if !again {
			return err
		}
		if n >= p.MaxAttempts {
			if n == 1 {
				return err
			}
			err = fmt.Errorf("quarrycrdb: %d attempts: %w", n, err)
			return err
		}
		paused := p.pause(ctx, n)
		if paused != nil {
			err = fmt.Errorf("quarrycrdb: waiting to retry after attempt %d: %w: %w", n, paused, err)
			return err
		}
	}
}

// pause waits after attempt n for a time Jitter picks within its bound
// (bound), and refuses to wait, with ctx's cause, once ctx has ended, so no
// attempt starts on an ended context.
func (p RetryPolicy) pause(ctx context.Context, n int) error {
	err := ctx.Err()
	if err != nil {
		err = context.Cause(ctx)
		return err
	}
	limit := p.bound(n)
	jitter := p.Jitter
	if jitter == nil {
		jitter = rand.N[time.Duration]
	}
	d := min(max(jitter(limit), 0), limit)
	if d == 0 {
		return nil
	}
	sleep := p.Sleep
	if sleep == nil {
		sleep = sleepOnTimer
	}
	err = sleep(ctx, d)
	return err
}

// sleepOnTimer waits d, or until ctx ends, returning ctx's cause.
func sleepOnTimer(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		err := context.Cause(ctx)
		return err
	case <-timer.C:
		return nil
	}
}

// bound bounds the random wait after attempt n: Backoff after the first,
// doubled after each one since, at most MaxBackoff. The doubling stops at
// MaxBackoff, so no bound overflows.
func (p RetryPolicy) bound(n int) time.Duration {
	bound := p.Backoff
	for range n - 1 {
		if bound >= p.MaxBackoff/2 {
			return p.MaxBackoff
		}
		bound *= 2
	}
	duration := min(bound, p.MaxBackoff)
	return duration
}

// Option configures New.
type Option func(*config)

type config struct {
	dialect filter.CockroachDialect
	settle  time.Duration
	catalog time.Duration
	// skipConstraints is SkipCatalogCheck's.
	skipConstraints bool
	requireTenancy  bool
	retry           RetryPolicy
	observer        quarry.Observer
	// reader is Reader's pool, readerSet whether Reader was given.
	reader    *pgxpool.Pool
	readerSet bool
}

// ContainmentMaxValues bounds the `$in` sets a JSONB path, or a `$some` of
// its array's elements, compares in a form an inverted index serves
// (filter.CockroachDialect.ContainmentMaxValues): 0, the default, is
// filter.DefaultContainmentMaxValues, and a negative value compares no set
// so.
func ContainmentMaxValues(n int) Option {
	containmentMaxValues := func(cfg *config) { cfg.dialect.ContainmentMaxValues = n }
	return containmentMaxValues
}

// SettleTimeout bounds each statement that settles a transaction past the
// caller's cancellation: a write's COMMIT, ROLLBACK, RELEASE SAVEPOINT
// and ROLLBACK TO SAVEPOINT, and the ROLLBACK of a one-snapshot list that
// failed. It must be positive; the default is quarry.DefaultSettleTimeout.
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

// Retries sets how a write, or a one-snapshot list, in a transaction of
// its own, and a quarry.Provider.Transact function, runs again after a
// serialization failure, and a list after a COMMIT whose outcome is unknown
// too (RetryPolicy). The default is
// DefaultMaxAttempts attempts, backing off from DefaultRetryBackoff to
// DefaultRetryBackoffMax.
func Retries(p RetryPolicy) Option {
	retries := func(cfg *config) { cfg.retry = p }
	return retries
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
// columns, which type the parameters CockroachDB cannot type itself, and judges the enums resources declare.
func SkipCatalogCheck() Option {
	option := func(cfg *config) { cfg.skipConstraints = true }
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
// of a transaction the application began and wrapped (Tx, FollowerRead)
// are its own, and not reported. Without it nothing is reported, at the
// cost of one check a stage. A typed nil pointer is an observer, not none
// (quarry.Observer).
func Observer(o quarry.Observer) Option {
	observer := func(cfg *config) { cfg.observer = o }
	return observer
}

// Reader runs the reads outside a transaction on pool, the pool of another
// cluster serving this one's data for reads, such as a physical cluster
// replication standby, or of a gateway the application reads through:
// lists, facets and gets, and the read-only transaction of a one-snapshot
// read (quarry.OneSnapshot), run again under the provider's Retries as on
// the writer. Every write, every read in a transaction
// (quarry.Resource.In), and every read that asks for the writer
// (quarry.Primary) runs on New's pool, as do the catalog check and the
// application's own statements (quarry.Resource.QueryStatement). A standby applies
// the primary's commits after they return, so a read there may miss the
// caller's own last write: read that one with quarry.Primary. A follower
// read of the writer's cluster needs no reader (FollowerRead). New checks
// pool's server as it checks its own, and refuses a nil pool and New's own.
// pool is the application's, and stays open and owned by it. The stages
// that run on it report quarry.Stage.Reader.
func Reader(pool *pgxpool.Pool) Option {
	reader := func(cfg *config) { cfg.reader, cfg.readerSet = pool, true }
	return reader
}

// New opens the CockroachDB provider over pool: it checks under ctx that the
// server is CockroachDB, whose SQL the provider compiles. pool is the
// application's, and stays open and owned by it; the provider runs every
// resource's statements on it.
func New(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (*quarry.Provider, error) {
	p, err := newBackend(ctx, pool, opts)
	if err != nil {
		return nil, err
	}
	provider := quarry.NewProvider(p)
	return provider, nil
}

// newBackend is the backend.Provider New opens over pool.
func newBackend(ctx context.Context, pool *pgxpool.Pool, opts []Option) (backend.Provider, error) {
	if pool == nil {
		err := errors.New("quarrycrdb: nil pool")
		return backend.Provider{}, err
	}
	cfg := config{
		settle:  quarry.DefaultSettleTimeout,
		catalog: quarry.DefaultCatalogTimeout,
		retry:   RetryPolicy{MaxAttempts: DefaultMaxAttempts, Backoff: DefaultRetryBackoff, MaxBackoff: DefaultRetryBackoffMax},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.settle <= 0 {
		err := fmt.Errorf("quarrycrdb: settle timeout %s: must be positive", cfg.settle)
		return backend.Provider{}, err
	}
	if cfg.catalog <= 0 {
		err := fmt.Errorf("quarrycrdb: catalog timeout %s: must be positive", cfg.catalog)
		return backend.Provider{}, err
	}
	err := cfg.retry.check()
	if err != nil {
		return backend.Provider{}, err
	}
	if cfg.readerSet {
		err = pgxconn.ReaderPool("quarrycrdb", pool, cfg.reader)
		if err != nil {
			return backend.Provider{}, err
		}
	}
	product, err := pgxconn.CheckServer(ctx, pool, "quarrycrdb", pgxconn.ProductCockroachDB)
	if err != nil {
		return backend.Provider{}, err
	}
	err = onlyCockroachDB("quarrycrdb", product)
	if err != nil {
		return backend.Provider{}, err
	}
	db := pgxconn.NewDB(pool, pgxconn.Config{Provider: Name, Savepoint: savepoint, Retry: cfg.retry.run, CatalogTimeout: cfg.catalog, SkipConstraints: cfg.skipConstraints})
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
	p.DB = database{DB: p.DB}
	p.RequireTenancy = cfg.requireTenancy
	return p, nil
}

// openReader checks the server of cfg's reader handle, as New checks its
// own, and returns it as the database reads run on, under cfg's retry
// policy.
func openReader(ctx context.Context, cfg config) (pgxconn.DB, error) {
	product, err := pgxconn.CheckServer(ctx, cfg.reader, "quarrycrdb: reader", pgxconn.ProductCockroachDB)
	if err != nil {
		return pgxconn.DB{}, err
	}
	err = onlyCockroachDB("quarrycrdb: reader", product)
	if err != nil {
		return pgxconn.DB{}, err
	}
	reader := pgxconn.NewDB(cfg.reader, pgxconn.Config{Provider: Name, Savepoint: savepoint, Retry: cfg.retry.run})
	return reader, nil
}

// onlyCockroachDB refuses a server product other than CockroachDB, beyond
// the PostgreSQL pgxconn.CheckServer refuses: the provider's SQL gives
// CockroachDB's results on CockroachDB alone. Its refusal starts with
// name.
func onlyCockroachDB(name, product string) error {
	if product == pgxconn.ProductCockroachDB {
		return nil
	}
	err := fmt.Errorf("%s: the server is %q, not CockroachDB", name, product)
	return err
}

// Tx is tx, a transaction the application began on the provider's pool, as
// one a resource runs in (quarry.Resource.In), so that the application's
// statements and quarry's commit together. An update in it runs under a
// savepoint and is never retried: when it fails with quarry.ErrSerialization
// after tx has read or written, CockroachDB has aborted tx, which must be
// rolled back and run again from its start; when it was tx's first
// statement, the savepoint recovers tx, which stays usable. Commit or roll
// back tx itself, or through the returned Tx.
func Tx(tx pgx.Tx) *quarry.Tx {
	joinable := sqlexec.NewTx(pgxconn.NewTx(tx, savepoint))
	wrapped := quarry.NewTx(backend.Transaction{Provider: Name, Tx: joinable})
	return wrapped
}

// database is the provider's database: sqlexec's executor over the pool,
// whose transactions of its own the transport runs again under the retry
// policy (pgxconn.Config.Retry), and which runs nothing in a follower read
// that writes. Begin's and Tx's transactions join the executor as sqlexec
// does, without retries.
type database struct {
	backend.DB
}

func (d database) Join(tx backend.Tx) (backend.Executor, error) {
	follower, isFollower := tx.(followerTx)
	if !isFollower {
		db, err := d.DB.Join(tx)
		return db, err
	}
	exec, err := d.DB.Join(follower.Tx)
	if err != nil {
		return nil, err
	}
	refusing := readOnly{Executor: exec}
	return refusing, nil
}
