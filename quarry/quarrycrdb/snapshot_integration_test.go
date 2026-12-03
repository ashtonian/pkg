//go:build integration

package quarrycrdb_test

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// labelsList lists the accounts with their total and their labels: the
// page and the total in a first batch, the labels in a second.
func labelsList(t *testing.T, r *quarry.Resource[account]) *quarry.ListRequest {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamSort: {"id"}, filter.ParamIncludeTotal: {"exact"}, filter.ParamInclude: {"labels"}})
	require.NoError(t, err)
	return req
}

// writeBetween gives account a the blue label and a balance of 11, in a
// transaction committed on pool, once: as the first attempt's page stage of
// a list ends, after the list's first batch has read and before its second,
// which holds the includes, is sent.
type writeBetween struct {
	pool  *pgxpool.Pool
	wrote bool
	err   error
}

func (w *writeBetween) ended(ctx context.Context, s quarry.Stage, end quarry.StageEnd) {
	if w.wrote || s.Name != quarry.StagePage || s.Attempt != 1 || end.Err != nil {
		return
	}
	w.wrote = true
	w.err = pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO account_labels VALUES ('a', 'blue')`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE accounts SET balance = 11 WHERE id = 'a'`)
		return err
	})
}

// requireWrote checks the write committed between the list's batches.
func (w *writeBetween) requireWrote(t *testing.T) {
	t.Helper()
	require.NoError(t, w.err)
	require.True(t, w.wrote, "the write committed between the list's batches")
}

// observedLedger is labelledAccounts on pool, observed by a trail whose
// writer writes between a list's batches.
func observedLedger(t *testing.T, l *ledger, pool *pgxpool.Pool, opts ...quarrycrdb.Option) (*quarry.Resource[account], *trail, *writeBetween) {
	t.Helper()
	writer := &writeBetween{pool: l.pool}
	tr := &trail{ended: writer.ended}
	r := labelledAccounts(t, pool, append(opts, quarrycrdb.Observer(tr))...)
	tr.checked(t)
	return r, tr, writer
}

// A list that asks for one snapshot (quarry.OneSnapshot) reads its page, its
// total and its includes at one timestamp, so a label committed between
// its two batches is not included. On the pool its BEGIN ISOLATION LEVEL
// REPEATABLE READ READ ONLY, which CockroachDB runs SERIALIZABLE, rides in
// its first batch and its COMMIT in its last, whatever isolation the
// session defaults to. In a SERIALIZABLE transaction, a follower read's
// included, the isolation check leads its first batch and passes. A list
// without it reads each batch at a timestamp of its own and includes the
// label.
func TestList_OneSnapshot(t *testing.T) {
	inThe := func(begin func(ctx context.Context, p *quarry.Provider, pool *pgxpool.Pool) (*quarry.Tx, error)) func(*testing.T, context.Context, *quarry.Resource[account], *pgxpool.Pool) *quarry.Resource[account] {
		fn := func(t *testing.T, ctx context.Context, r *quarry.Resource[account], pool *pgxpool.Pool) *quarry.Resource[account] {
			t.Helper()
			tx, err := begin(ctx, r.Provider(), pool)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
			scoped, err := r.In(tx)
			require.NoError(t, err)
			return scoped
		}
		return fn
	}
	callers := func(iso pgx.TxIsoLevel) func(context.Context, *quarry.Provider, *pgxpool.Pool) (*quarry.Tx, error) {
		callers := func(ctx context.Context, _ *quarry.Provider, pool *pgxpool.Pool) (*quarry.Tx, error) {
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: iso})
			if err != nil {
				return nil, err
			}
			callers := quarrycrdb.Tx(tx)
			return callers, nil
		}
		return callers
	}
	onThePool := []string{"1 acquire", "1 begin", "1 page", "1 count", "1 include labels", "1 commit"}
	inATransaction := []string{"1 snapshot", "1 page", "1 count", "1 include labels"}
	for _, tc := range []struct {
		name string
		// readCommitted opens the provider on sessions that default to READ
		// COMMITTED.
		readCommitted bool
		// in scopes the resource to the transaction the list runs in; nil
		// lists on the pool.
		in    func(*testing.T, context.Context, *quarry.Resource[account], *pgxpool.Pool) *quarry.Resource[account]
		opts  []quarry.ListOption
		steps []string
		// labels are a's included labels.
		labels []string
	}{
		{name: "on the pool", opts: []quarry.ListOption{quarry.OneSnapshot()}, steps: onThePool, labels: []string{"red"}},
		{name: "on the pool, sessions at READ COMMITTED", readCommitted: true, opts: []quarry.ListOption{quarry.OneSnapshot()}, steps: onThePool, labels: []string{"red"}},
		{
			name:   "a snapshot per batch",
			steps:  []string{"1 acquire", "1 page", "1 count", "1 acquire", "1 include labels"},
			labels: []string{"blue", "red"},
		},
		{
			name: "in a transaction the provider began",
			in: inThe(func(ctx context.Context, p *quarry.Provider, _ *pgxpool.Pool) (*quarry.Tx, error) {
				begin, err := p.Begin(ctx)
				return begin, err
			}),
			opts:   []quarry.ListOption{quarry.OneSnapshot()},
			steps:  append([]string{"1 acquire", "1 begin"}, inATransaction...),
			labels: []string{"red"},
		},
		{name: "in the application's transaction at SERIALIZABLE", in: inThe(callers(pgx.Serializable)), opts: []quarry.ListOption{quarry.OneSnapshot()}, steps: inATransaction, labels: []string{"red"}},
		{
			name: "in a follower read",
			in: inThe(func(ctx context.Context, _ *quarry.Provider, pool *pgxpool.Pool) (*quarry.Tx, error) {
				// A microsecond: the ledger's rows were committed before the
				// read began, so its snapshot holds them.
				begin, err := quarrycrdb.FollowerRead(ctx, pool, time.Microsecond)
				return begin, err
			}),
			opts:   []quarry.ListOption{quarry.OneSnapshot()},
			steps:  inATransaction,
			labels: []string{"red"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			ctx := crdbtest.Context(t)
			pool := l.pool
			if tc.readCommitted {
				pool = l.readCommitted(t)
			}
			r, tr, writer := observedLedger(t, l, pool)
			if tc.in != nil {
				r = tc.in(t, ctx, r, pool)
			}

			page, err := r.List(ctx, labelsList(t, r), quarry.Scope{}, tc.opts...)
			require.NoError(t, err)
			writer.requireWrote(t)
			assert.Equal(t, []account{{ID: "a", Balance: 10, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items)
			assert.EqualValues(t, 2, *page.PageInfo.TotalCount)
			assert.Equal(t, tc.labels, page.Relations["labels"]["a"])
			steps, stages := tr.take(t)
			assert.Equal(t, tc.steps, steps)
			for _, s := range stages {
				require.NoError(t, s.Err, "stage %s", s.Statement())
			}
		})
	}
}

// A list that asks for one snapshot in a transaction at READ COMMITTED,
// the application's or one the provider began on sessions that default to
// it, is refused with quarry.ErrSnapshotIsolation by the isolation check
// that leads its first batch, before any row reaches the page; the rest of
// that batch ends not run. The transaction stays usable, and a list without
// it there reads each statement at a snapshot of its own, including a label
// committed between its batches.
func TestList_OneSnapshotRefusedAtReadCommitted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		begin func(t *testing.T, ctx context.Context, l *ledger, r *quarry.Resource[account]) *quarry.Tx
		// began are the stages of the transaction's begin.
		began []string
	}{
		{name: "the application's", begin: func(t *testing.T, ctx context.Context, l *ledger, _ *quarry.Resource[account]) *quarry.Tx {
			t.Helper()
			tx, err := l.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
			require.NoError(t, err)
			begin := quarrycrdb.Tx(tx)
			return begin
		}},
		{name: "begun by the provider", began: []string{"1 acquire", "1 begin"}, begin: func(t *testing.T, ctx context.Context, _ *ledger, r *quarry.Resource[account]) *quarry.Tx {
			t.Helper()
			tx, err := r.Provider().Begin(ctx)
			require.NoError(t, err)
			return tx
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			ctx := crdbtest.Context(t)
			r, tr, writer := observedLedger(t, l, l.readCommitted(t))
			tx := tc.begin(t, ctx, l, r)
			t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
			scoped, err := r.In(tx)
			require.NoError(t, err)
			req := labelsList(t, scoped)

			page, err := scoped.List(ctx, req, quarry.Scope{}, quarry.OneSnapshot())
			require.ErrorIs(t, err, quarry.ErrSnapshotIsolation)
			require.ErrorContains(t, err, "quarry: accounts: snapshot: ")
			require.ErrorContains(t, err, "(READ COMMITTED)")
			assert.Nil(t, page)
			steps, stages := tr.take(t)
			assert.Equal(t, append(tc.began, "1 snapshot", "1 page", "1 count"), steps)
			ended := stages[len(tc.began):]
			require.ErrorIs(t, ended[0].Err, quarry.ErrSnapshotIsolation)
			_, named := errors.AsType[*quarry.StatementError](ended[0].Err)
			assert.False(t, named, "a stage's end is its cause")
			for _, s := range ended[1:] {
				require.ErrorIs(t, s.Err, quarry.ErrStageNotRun, "stage %s", s.Statement())
			}

			page, err = scoped.List(ctx, req, quarry.Scope{})
			require.NoError(t, err, "the transaction is usable")
			writer.requireWrote(t)
			assert.Equal(t, []string{"blue", "red"}, page.Relations["labels"]["a"], "the includes read after the label committed")
			steps, _ = tr.take(t)
			assert.Equal(t, []string{"1 page", "1 count", "1 include labels"}, steps)
		})
	}
}

// A one-snapshot list on the pool that CockroachDB aborts with 40001, a
// read-only SERIALIZABLE transaction's failure too, runs again from its
// acquire, in a transaction of its own, up to its attempts, and returns the
// attempt that committed, nothing of the aborted one: aborted at its COMMIT,
// after a write committed between the first attempt's batches, which that
// attempt's snapshot does not hold, the page holds a's new balance and
// label, as the second attempt read them. Each attempt's stages carry its
// number, the aborted one's ending with its failure.
func TestList_OneSnapshotRetriesSerializationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		steps         []string
		// failed is the stage the injected 40001 ended, notRun those of its
		// batch it left unread.
		failed string
		notRun []string
		// balance and labels are a's, and included the rows each attempt's
		// include read.
		balance  int64
		labels   []string
		included map[string]int64
	}{
		{
			name:    "at a statement",
			setting: "inject_retry_errors_enabled",
			steps: []string{
				"1 acquire", "1 begin", "1 page", "1 count", "1 rollback",
				"2 acquire", "2 begin", "2 page", "2 count", "2 include labels", "2 commit",
			},
			failed:   "1 page",
			notRun:   []string{"1 count"},
			balance:  10,
			labels:   []string{"red"},
			included: map[string]int64{"2 include labels": 1},
		},
		{
			name:    "at the commit",
			setting: "inject_retry_errors_on_commit_enabled",
			steps: []string{
				"1 acquire", "1 begin", "1 page", "1 count", "1 include labels", "1 commit",
				"2 acquire", "2 begin", "2 page", "2 count", "2 include labels", "2 commit",
			},
			failed:   "1 commit",
			balance:  11,
			labels:   []string{"blue", "red"},
			included: map[string]int64{"1 include labels": 1, "2 include labels": 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, tc.setting)
			r, tr, _ := observedLedger(t, l, pool, retries(2))
			ctx := crdbtest.Context(t)
			injected.arm(1)

			page, err := r.List(ctx, labelsList(t, r), quarry.Scope{}, quarry.OneSnapshot())
			require.NoError(t, err)
			assert.Equal(t, []account{{ID: "a", Balance: tc.balance, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items, "one page, the committed attempt's")
			assert.EqualValues(t, 2, *page.PageInfo.TotalCount)
			assert.Equal(t, tc.labels, page.Relations["labels"]["a"], "the committed attempt's includes")
			steps, stages := tr.take(t)
			assert.Equal(t, tc.steps, steps)
			var notRun []string
			included := map[string]int64{}
			for i, s := range stages {
				if s.Name == quarry.StageInclude {
					included[steps[i]] = s.Rows
				}
				switch {
				case s.Err == nil:
				case errors.Is(s.Err, quarry.ErrStageNotRun):
					notRun = append(notRun, steps[i])
				default:
					assert.Equal(t, tc.failed, steps[i])
					require.ErrorIs(t, s.Err, quarry.ErrSerialization)
				}
			}
			assert.Equal(t, tc.notRun, notRun)
			assert.Equal(t, tc.included, included, "the first attempt's snapshot does not hold the label; the second's does")
		})
	}
}

// A one-snapshot list whose every attempt CockroachDB aborts, at a
// statement or at its COMMIT, fails after its last attempt with
// quarry.ErrSerialization and returns no page: each attempt's stages carry
// its number, and each ends at its own injected failure.
func TestList_OneSnapshotStopsAtItsAttempts(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		attempt       []string
		failed        string
	}{
		{"at a statement", "inject_retry_errors_enabled", []string{"acquire", "begin", "page", "count", "rollback"}, "page"},
		{"at the commit", "inject_retry_errors_on_commit_enabled", []string{"acquire", "begin", "page", "count", "include labels", "commit"}, "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			pool, injected := l.injecting(t, tc.setting)
			tr := &trail{}
			r := labelledAccounts(t, pool, retries(2), quarrycrdb.Observer(tr))
			tr.checked(t)
			injected.arm(1000)

			page, err := r.List(crdbtest.Context(t), labelsList(t, r), quarry.Scope{}, quarry.OneSnapshot())
			requireExhausted(t, err, 2)
			assert.Nil(t, page)
			steps, stages := tr.take(t)
			var want, failed []string
			for _, n := range []string{"1", "2"} {
				for _, stage := range tc.attempt {
					want = append(want, n+" "+stage)
				}
			}
			for i, s := range stages {
				if errors.Is(s.Err, quarry.ErrSerialization) {
					failed = append(failed, steps[i])
				}
			}
			assert.Equal(t, want, steps)
			assert.Equal(t, []string{"1 " + tc.failed, "2 " + tc.failed}, failed, "each attempt ends at its own failure")
		})
	}
}
