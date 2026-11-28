// Package parsecrdb is parse's CockroachDB provider. New opens a
// parse.Provider over a pgx pool on a CockroachDB cluster, and every
// resource built on it (parse.NewResource) compiles for
// filter.CockroachDialect and runs its lists, facets, queries and updates on
// that pool, over the pgx transport it shares with parsepgx
// (internal/pgxconn); Tx wraps a transaction of the application's own for a
// resource to run in (parse.Resource.In), and FollowerRead begins one that
// reads a consistent snapshot a little in the past, which the replicas
// nearest the client can serve.
//
// CockroachDB runs every transaction SERIALIZABLE and aborts one that
// conflicts with another (SQLSTATE 40001, parse.ErrSerialization). An update
// in a transaction of its own runs again from its start, under a bounded,
// jittered backoff (RetryPolicy), until it commits, fails otherwise or runs
// out of attempts. An update in a caller's transaction is never run again:
// CockroachDB aborts the whole transaction, which no savepoint recovers, so
// the error reaches the caller to roll back and run its transaction again.
package parsecrdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/backend"
	"github.com/ashtonian/pkg/parse/internal/pgxconn"
	"github.com/ashtonian/pkg/parse/internal/sqlexec"
)

// Name is the provider's name in configuration (parse.Provider.Name).
const Name = "cockroachdb"

// savepoint names the savepoint an update takes in a caller's transaction.
const savepoint = "parsecrdb_update"

// The default retry policy (RetryPolicy).
const (
	DefaultMaxAttempts     = 5
	DefaultRetryBackoff    = 10 * time.Millisecond
	DefaultRetryBackoffMax = time.Second
)

// RetryPolicy bounds how an update in a transaction of its own runs again
// after CockroachDB aborted its transaction to keep transactions
// serializable (parse.ErrSerialization). Before the second attempt it waits
// a random time from zero to Backoff, and each later bound doubles up to
// MaxBackoff (full jitter), so updates that conflicted spread out instead of
// meeting again; a wait ends early when the update's context does.
type RetryPolicy struct {
	// MaxAttempts is the most times an update runs, its first included: 1
	// never runs it again.
	MaxAttempts int
	// Backoff bounds the first wait and MaxBackoff every wait; both
	// positive, MaxBackoff at least Backoff.
	Backoff    time.Duration
	MaxBackoff time.Duration
}

// check refuses a policy out of range, naming the field.
func (p RetryPolicy) check() error {
	switch {
	case p.MaxAttempts < 1:
		return fmt.Errorf("parsecrdb: retry max attempts %d: must be at least 1", p.MaxAttempts)
	case p.Backoff <= 0:
		return fmt.Errorf("parsecrdb: retry backoff %s: must be positive", p.Backoff)
	case p.MaxBackoff < p.Backoff:
		return fmt.Errorf("parsecrdb: retry backoff max %s: must be at least the backoff (%s)", p.MaxBackoff, p.Backoff)
	}
	return nil
}

// run runs attempt until it succeeds, fails with an error other than
// parse.ErrSerialization, or has run MaxAttempts times, waiting out the
// backoff between attempts. retry is called before each attempt after the
// first, to discard what the aborted one kept. A run that ran out of
// attempts or whose context ended during a wait says how many attempts
// ran.
func (p RetryPolicy) run(ctx context.Context, retry func(), attempt func() error) error {
	for n := 1; ; n++ {
		err := attempt()
		if err == nil || !errors.Is(err, parse.ErrSerialization) {
			return err
		}
		if n >= p.MaxAttempts {
			if n == 1 {
				return err
			}
			return fmt.Errorf("parsecrdb: %d attempts: %w", n, err)
		}
		timer := time.NewTimer(rand.N(p.wait(n)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("parsecrdb: waiting to retry after attempt %d: %w: %w", n, context.Cause(ctx), err)
		case <-timer.C:
		}
		retry()
	}
}

// wait bounds the random wait after attempt n: Backoff after the first,
// doubled after each one since, at most MaxBackoff. The doubling stops at
// MaxBackoff, so no bound overflows.
func (p RetryPolicy) wait(n int) time.Duration {
	bound := p.Backoff
	for range n - 1 {
		if bound >= p.MaxBackoff/2 {
			return p.MaxBackoff
		}
		bound *= 2
	}
	return min(bound, p.MaxBackoff)
}

// Option configures New.
type Option func(*config)

type config struct {
	dialect filter.CockroachDialect
	settle  time.Duration
	retry   RetryPolicy
}

// ContainmentMaxValues bounds the `$in` sets a JSONB path, or a `$some` of
// its array's elements, compares in a form an inverted index serves
// (filter.CockroachDialect.ContainmentMaxValues): 0, the default, is
// filter.DefaultContainmentMaxValues, and a negative value compares no set
// so.
func ContainmentMaxValues(n int) Option {
	return func(cfg *config) { cfg.dialect.ContainmentMaxValues = n }
}

// SettleTimeout bounds each statement that settles an update's
// transaction: COMMIT, ROLLBACK, RELEASE SAVEPOINT and ROLLBACK TO
// SAVEPOINT. It must be positive; the default is
// parse.DefaultSettleTimeout.
func SettleTimeout(d time.Duration) Option {
	return func(cfg *config) { cfg.settle = d }
}

// Retries sets how an update in a transaction of its own runs again after a
// serialization failure. The default is DefaultMaxAttempts attempts,
// backing off from DefaultRetryBackoff to DefaultRetryBackoffMax.
func Retries(p RetryPolicy) Option {
	return func(cfg *config) { cfg.retry = p }
}

// New opens the CockroachDB provider over pool: it checks under ctx that the
// server is CockroachDB, whose SQL the provider compiles. pool is the
// application's, and stays open and owned by it; the provider runs every
// resource's statements on it.
func New(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (*parse.Provider, error) {
	if pool == nil {
		return nil, errors.New("parsecrdb: nil pool")
	}
	cfg := config{
		settle: parse.DefaultSettleTimeout,
		retry:  RetryPolicy{MaxAttempts: DefaultMaxAttempts, Backoff: DefaultRetryBackoff, MaxBackoff: DefaultRetryBackoffMax},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.settle <= 0 {
		return nil, fmt.Errorf("parsecrdb: settle timeout %s: must be positive", cfg.settle)
	}
	err := cfg.retry.check()
	if err != nil {
		return nil, err
	}
	err = checkServer(ctx, pool)
	if err != nil {
		return nil, err
	}
	p := sqlexec.Provider(Name, cfg.dialect, pgxconn.NewDB(pool, savepoint), cfg.settle)
	p.DB = database{DB: p.DB, retry: cfg.retry}
	return parse.NewProvider(p), nil
}

// checkServer refuses a server that is not CockroachDB: PostgreSQL answers
// the same protocol, and the provider's SQL would run there with other
// results (pgxconn.ServerProduct).
func checkServer(ctx context.Context, pool *pgxpool.Pool) error {
	product, err := pgxconn.ServerProduct(ctx, pool)
	if err != nil {
		return fmt.Errorf("parsecrdb: %w", err)
	}
	return checkProduct(product)
}

// checkProduct refuses a server product other than CockroachDB.
func checkProduct(product string) error {
	switch product {
	case pgxconn.ProductCockroachDB:
		return nil
	case pgxconn.ProductPostgreSQL:
		return errors.New("parsecrdb: the server is PostgreSQL, not CockroachDB; open it with parsepgx")
	}
	return fmt.Errorf("parsecrdb: the server is %q, not CockroachDB", product)
}

// Tx is tx, a transaction the application began on the provider's pool, as
// one a resource runs in (parse.Resource.In), so that the application's
// statements and parse's commit together. An update in it runs under a
// savepoint and is never retried: when it fails with parse.ErrSerialization
// CockroachDB has aborted tx, which must be rolled back and run again from
// its start. Commit or roll back tx itself, or through the returned Tx.
func Tx(tx pgx.Tx) *parse.Tx {
	joinable := sqlexec.NewTx(pgxconn.NewTx(tx, savepoint), filter.CockroachDialect{}, parse.DefaultSettleTimeout)
	wrapped := parse.NewTx(backend.Transaction{Provider: Name, Tx: joinable})
	return wrapped
}

// database is the provider's database: sqlexec's executor over the pool,
// which retries updates and update batches in a transaction of their own
// under its policy, and runs nothing in a follower read that writes.
// Begin's and Tx's transactions join the executor as sqlexec does, without
// retries.
type database struct {
	backend.DB
	retry RetryPolicy
}

func (d database) Update(ctx context.Context, req backend.UpdateRequest, sink backend.UpdateSink) error {
	return d.retry.run(ctx, sink.Reset, func() error { return d.DB.Update(ctx, req, sink) })
}

func (d database) UpdateBatch(ctx context.Context, req backend.UpdateBatchRequest, sink backend.BatchSink) error {
	return d.retry.run(ctx, sink.Reset, func() error { return d.DB.UpdateBatch(ctx, req, sink) })
}

func (d database) Join(tx backend.Tx) (backend.Executor, error) {
	follower, isFollower := tx.(followerTx)
	if !isFollower {
		return d.DB.Join(tx)
	}
	exec, err := d.DB.Join(follower.Tx)
	if err != nil {
		return nil, err
	}
	refusing := readOnly{Executor: exec}
	return refusing, nil
}
