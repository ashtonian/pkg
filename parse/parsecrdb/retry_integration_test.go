//go:build integration

package parsecrdb_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/parsecrdb"
	"github.com/ashtonian/pkg/parse/parsecrdb/internal/crdbtest"
)

type account struct {
	ID      string `json:"id"      db:"id"      parse:"filter,sort"`
	Balance int64  `json:"balance" db:"balance" parse:"filter,patch"`
	Version int64  `json:"version" db:"version"`
}

// ledger is an accounts table on a fresh schema: a pool for the test's own
// statements, and the config a pool of the provider's takes a copy of.
type ledger struct {
	config *pgxpool.Config
	pool   *pgxpool.Pool
}

func newLedger(t *testing.T) *ledger {
	t.Helper()
	config := crdbtest.PoolConfig(t)
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config.Copy())
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(crdbtest.Context(t), `CREATE TABLE accounts (id STRING PRIMARY KEY, balance INT8 NOT NULL, version INT8 NOT NULL DEFAULT 1)`)
	require.NoError(t, err)
	_, err = pool.Exec(crdbtest.Context(t), `INSERT INTO accounts (id, balance) VALUES ('a', 10), ('b', 20)`)
	require.NoError(t, err)
	l := &ledger{config: config, pool: pool}
	return l
}

// injector sets one of CockroachDB's retry-error injections on each
// connection its pool hands out, while armed for the next failing
// acquisitions, and clears it on every other, counting the acquisitions it
// armed for and after. An update in a transaction of its own acquires a
// connection once per attempt.
type injector struct {
	setting   string
	armed     atomic.Bool
	remaining atomic.Int64
	acquired  atomic.Int64
}

// arm injects into the next failing acquisitions, and counts acquisitions
// from zero.
func (i *injector) arm(failing int64) {
	i.remaining.Store(failing)
	i.acquired.Store(0)
	i.armed.Store(true)
}

func (i *injector) prepare(ctx context.Context, conn *pgx.Conn) (bool, error) {
	inject := false
	if i.armed.Load() {
		i.acquired.Add(1)
		inject = i.remaining.Add(-1) >= 0
	}
	_, err := conn.Exec(ctx, "SET "+i.setting+" = "+strconv.FormatBool(inject))
	return err == nil, err
}

// injecting is a pool on l's schema whose connections inj prepares.
func (l *ledger) injecting(t *testing.T, setting string) (*pgxpool.Pool, *injector) {
	t.Helper()
	inj := &injector{setting: setting}
	config := l.config.Copy()
	config.PrepareConn = inj.prepare
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, inj
}

func (l *ledger) balance(t *testing.T, id string) (balance, version int64) {
	t.Helper()
	err := l.pool.QueryRow(crdbtest.Context(t), `SELECT balance, version FROM accounts WHERE id = $1`, id).Scan(&balance, &version)
	require.NoError(t, err)
	return balance, version
}

func accounts(t *testing.T, pool *pgxpool.Pool, opts ...parsecrdb.Option) *parse.Resource[account] {
	t.Helper()
	p, err := parsecrdb.New(crdbtest.Context(t), pool, opts...)
	require.NoError(t, err)
	return parse.MustResource[account](p, "accounts")
}

func balancePatch(t *testing.T, r *parse.Resource[account], balance int64) parse.RowUpdate {
	t.Helper()
	p, err := r.ParseMergePatch([]byte(`{"balance":` + strconv.FormatInt(balance, 10) + `}`))
	require.NoError(t, err)
	update := parse.RowUpdate{Patch: p}
	return update
}

// injections are the two places CockroachDB reports 40001 to an update in
// a transaction of its own, a statement and the COMMIT that refuses the
// transaction, as the session settings that inject one.
func injections() []struct{ name, setting string } {
	settings := []struct{ name, setting string }{
		{"at a statement", "inject_retry_errors_enabled"},
		{"at the commit", "inject_retry_errors_on_commit_enabled"},
	}
	return settings
}

// An update in a transaction of its own that CockroachDB aborts with 40001
// runs again from its start and succeeds within its attempts, keeping
// nothing of the aborted attempts: the counter moves once.
func TestUpdate_RetriesSerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			r := accounts(t, pool, parsecrdb.Retries(parsecrdb.RetryPolicy{MaxAttempts: 3, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}))
			injected.arm(2)

			res, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, parse.ByID("a"), parse.Scope{}, parse.Increment("version"))
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
			assert.Equal(t, account{ID: "a", Balance: 5, Version: 2}, res.Changed[0], "the result is the attempt that committed")
			assert.Equal(t, int64(3), injected.acquired.Load(), "two aborted attempts, then the one that committed")
			balance, version := l.balance(t, "a")
			assert.Equal(t, int64(5), balance)
			assert.Equal(t, int64(2), version, "the aborted attempts kept nothing")
		})
	}
}

// An update batch retries as an update does.
func TestUpdateBatch_RetriesSerializationFailuresToSuccess(t *testing.T) {
	for _, inj := range injections() {
		t.Run(inj.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, inj.setting)
			r := accounts(t, pool, parsecrdb.Retries(parsecrdb.RetryPolicy{MaxAttempts: 2, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}))
			a, b := balancePatch(t, r, 1), balancePatch(t, r, 2)
			a.Key, b.Key = parse.Key{"a"}, parse.Key{"b"}
			injected.arm(1)

			res, err := r.UpdateBatch(t.Context(), []parse.RowUpdate{a, b}, parse.Scope{}, parse.UpdateBatchLimits{}, parse.Increment("version"))
			require.NoError(t, err)
			assert.Len(t, res.Changed, 2)
			assert.Equal(t, int64(2), injected.acquired.Load(), "an aborted attempt, then the one that committed")
			for id, want := range map[string]int64{"a": 1, "b": 2} {
				balance, version := l.balance(t, id)
				assert.Equal(t, want, balance)
				assert.Equal(t, int64(2), version)
			}
		})
	}
}

// An update whose every attempt CockroachDB aborts fails after its last
// attempt with parse.ErrSerialization, saying how many ran, and writes
// nothing.
func TestUpdate_StopsAtItsAttempts(t *testing.T) {
	l := newLedger(t)
	pool, injected := l.injecting(t, "inject_retry_errors_enabled")
	r := accounts(t, pool, parsecrdb.Retries(parsecrdb.RetryPolicy{MaxAttempts: 3, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}))
	injected.arm(1000)

	_, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, parse.ByID("a"), parse.Scope{}, parse.Increment("version"))
	require.ErrorIs(t, err, parse.ErrSerialization)
	require.ErrorContains(t, err, "parsecrdb: 3 attempts: parse: accounts: ")
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "the database's error is under the sentinel: %v", err)
	assert.Equal(t, "40001", pgErr.Code)
	assert.Equal(t, int64(3), injected.acquired.Load())
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(10), balance)
	assert.Equal(t, int64(1), version)
}

// savepoints counts the SAVEPOINT statements sent on its pool: one per
// update run in a caller's transaction.
type savepoints struct{ n atomic.Int64 }

func (s *savepoints) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "SAVEPOINT ") {
		s.n.Add(1)
	}
	return ctx
}

func (*savepoints) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// An update in a caller's transaction that CockroachDB aborts with 40001
// is run once and returns parse.ErrSerialization. The savepoint recovers
// nothing: CockroachDB refuses ROLLBACK TO SAVEPOINT after a transaction
// restart, the error says so, and the transaction is aborted, its COMMIT a
// rollback. The caller runs the whole transaction again, which succeeds.
func TestUpdate_InTheCallersTransactionReturnsTheSentinel(t *testing.T) {
	l := newLedger(t)
	config := l.config.Copy()
	traced := &savepoints{}
	config.ConnConfig.Tracer = traced
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	r := accounts(t, pool)
	ctx := crdbtest.Context(t)

	// The caller reads the row, another transaction writes it and commits,
	// and the caller's update of it can no longer serialize after its read.
	transfer := func(conflict bool) (*parse.UpdateResult[account], pgx.Tx, error) {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		var before int64
		require.NoError(t, tx.QueryRow(ctx, `SELECT balance FROM accounts WHERE id = 'a'`).Scan(&before))
		if conflict {
			_, err = l.pool.Exec(ctx, `UPDATE accounts SET balance = 99 WHERE id = 'a'`)
			require.NoError(t, err)
		}
		scoped, err := r.In(parsecrdb.Tx(tx))
		require.NoError(t, err)
		res, err := scoped.Update(ctx, balancePatch(t, scoped, before+1).Patch, parse.ByID("a"), parse.Scope{}, parse.Increment("version"))
		return &res, tx, err
	}

	_, tx, err := transfer(true)
	require.ErrorIs(t, err, parse.ErrSerialization)
	require.ErrorContains(t, err, "parse: accounts: rollback to savepoint: ")
	require.ErrorContains(t, err, "cannot rollback to savepoint after a transaction restart")
	assert.Equal(t, int64(1), traced.n.Load(), "the update ran once")
	_, err = tx.Exec(ctx, `SELECT 1`)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "25P02", pgErr.Code, "the caller's transaction is aborted")
	require.ErrorIs(t, tx.Commit(ctx), pgx.ErrTxCommitRollback)

	res, tx, err := transfer(false)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	require.Len(t, res.Changed, 1)
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(100), balance, "the run again read the other transaction's write")
	assert.Equal(t, int64(2), version)
}
