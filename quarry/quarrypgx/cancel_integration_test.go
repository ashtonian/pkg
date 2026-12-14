//go:build integration

package quarrypgx_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
)

// These tests hold a statement where the test decides, in a lock or a
// sleep the database reports, and act once pg_stat_activity shows it there:
// no outcome depends on how long anything takes.

// observed is a pool whose connections carry their own application name, so
// the test sees its backends in pg_stat_activity apart from every other
// test's on the shared server, and the products resource on a provider over
// it.
type observed struct {
	pool     *pgxpool.Pool
	app      string
	products *quarry.Resource[product]
}

func (c *catalog) observed(t *testing.T, maxConns int32, configure ...func(*pgxpool.Config)) observed {
	t.Helper()
	app := "quarrypgx_" + strings.ToLower(rand.Text())
	ctx := testContext(t)
	pool := c.open(t, ctx, pgx.QueryExecModeCacheStatement, append([]func(*pgxpool.Config){func(cfg *pgxpool.Config) {
		cfg.MaxConns = maxConns
		cfg.ConnConfig.RuntimeParams["application_name"] = app
	}}, configure...)...)
	o := observed{pool: pool, app: app, products: newProducts(provider(t, ctx, pool))}
	return o
}

// checked reads the catalog of o's resource, as an application's startup
// check does, before a test's transaction takes the pool's one connection:
// a resource's first request reads the catalog on a connection of its own.
func (o observed) checked(t *testing.T, ctx context.Context) {
	t.Helper()
	err := o.products.Provider().Check(ctx)
	require.NoError(t, err)
}

// await returns the pids of o's backends that match where, a condition on
// pg_stat_activity, once exactly want of them do.
func (o observed) await(t *testing.T, ctx context.Context, c *catalog, where string, want int) []int32 {
	t.Helper()
	for {
		rows, err := c.pool.Query(ctx, `SELECT pid FROM pg_stat_activity WHERE application_name = $1 AND (`+where+`) ORDER BY pid`, o.app)
		require.NoError(t, err)
		pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		require.NoError(t, err)
		if len(pids) == want {
			return pids
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%d of the pool's backends match %s, not %d: %v", len(pids), where, want, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// ended returns once none of o's backends is in a statement or a
// transaction: whatever a cancelled call left on the server has ended.
func (o observed) ended(t *testing.T, ctx context.Context, c *catalog) {
	t.Helper()
	o.await(t, ctx, c, "state <> 'idle'", 0)
}

// hold runs stmt in a transaction on the catalog's own pool and keeps its
// locks until release commits it.
func (c *catalog) hold(t *testing.T, ctx context.Context, stmt string, args ...any) (release func()) {
	t.Helper()
	tx, err := c.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	_, err = tx.Exec(ctx, stmt, args...)
	require.NoError(t, err, stmt)
	release = func() { require.NoError(t, tx.Commit(ctx)) }
	return release
}

// result waits for a call running on another goroutine.
func result(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatalf("the call did not return: %v", ctx.Err())
		return nil
	}
}

func (c *catalog) name(t *testing.T, ctx context.Context, product string) string {
	t.Helper()
	var name string
	require.NoError(t, c.pool.QueryRow(ctx, `SELECT name FROM products WHERE id = $1`, c.ids[product]).Scan(&name))
	return name
}

// expiringContext is a context whose deadline passes when the test calls
// expire, not on the clock, so the statement it bounds is seen running
// first.
type expiringContext struct {
	context.Context
	done    chan struct{}
	expired atomic.Bool
}

func withExpiry(t *testing.T, parent context.Context) (ctx *expiringContext, expire func()) {
	c := &expiringContext{Context: parent, done: make(chan struct{})}
	finish := sync.OnceFunc(func() { close(c.done) })
	stop := context.AfterFunc(parent, finish)
	t.Cleanup(func() { stop() })
	expire = func() {
		c.expired.Store(true)
		finish()
	}
	return c, expire
}

func (c *expiringContext) Done() <-chan struct{} { return c.done }

func (c *expiringContext) Err() error {
	select {
	case <-c.done:
	default:
		return nil
	}
	if c.expired.Load() {
		return context.DeadlineExceeded
	}
	err := c.Context.Err()
	return err
}

// Two updates that replace one owner's labels at once serialize on the
// owner's row lock: neither deadlocks, and the labels end as one of them set
// them, never a mix of both.
func TestUpdate_ConcurrentRelationReplacesOfOneOwner(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 2)
	release := c.hold(t, ctx, `SELECT 1 FROM products WHERE id = $1 FOR UPDATE`, c.ids["a"])

	sets := [][]string{{"x1", "x2"}, {"y1", "y2", "y3"}}
	errs := make([]error, len(sets))
	var wg sync.WaitGroup
	for i, set := range sets {
		body, err := json.Marshal(map[string][]string{"labels": set})
		require.NoError(t, err)
		p := mergePatch(t, o.products, string(body))
		wg.Go(func() {
			_, errs[i] = o.products.Update(ctx, p, quarry.ByID(c.ids["a"]), c.scopeA)
		})
	}
	o.await(t, ctx, c, "wait_event_type = 'Lock'", len(sets))
	release()
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "update %d", i)
	}
	got := labels(t, c, "a", c.tenantA)
	assert.True(t, slices.ContainsFunc(sets, func(set []string) bool {
		equal := slices.Equal(set, got)
		return equal
	}),
		"a's labels are %v, not exactly one update's set", got)
}

// A list cancelled while its page statement waits returns context.Canceled,
// its statement ends on the server, and the pool's one connection slot
// serves the next list.
func TestList_Cancelled(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	release := c.hold(t, ctx, `LOCK TABLE products IN ACCESS EXCLUSIVE MODE`)

	req := listRequest(t, o.products, walkQuery)
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := o.products.List(listCtx, req, c.scopeA)
		done <- err
	}()
	o.await(t, ctx, c, "wait_event_type = 'Lock'", 1)
	cancel()
	require.ErrorIs(t, result(t, ctx, done), context.Canceled)
	o.ended(t, ctx, c)
	release()

	page, err := listProducts(t, ctx, o.products, walkQuery, c.scopeA)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
}

// An update cancelled after its owner statement, while its membership
// changes wait, returns context.Canceled and its transaction rolls back on
// the server: the owner row and its labels are as they were, and the pool's
// one connection slot serves the next update.
func TestUpdate_CancelledBetweenStatements(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	release := c.hold(t, ctx, `LOCK TABLE product_labels IN SHARE MODE`)

	p := mergePatch(t, o.products, `{"name":"renamed","labels":["new"]}`)
	updateCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := o.products.Update(updateCtx, p, quarry.ByID(c.ids["a"]), c.scopeA)
		done <- err
	}()
	pid := o.await(t, ctx, c, "wait_event_type = 'Lock'", 1)[0]
	var ownerRan, waiting bool
	require.NoError(t, c.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1 AND granted AND relation = 'products'::regclass AND mode = 'RowExclusiveLock'),
		EXISTS (SELECT 1 FROM pg_locks WHERE pid = $1 AND NOT granted AND relation = 'product_labels'::regclass)`, pid).Scan(&ownerRan, &waiting))
	require.True(t, ownerRan, "the owner statement has run in the update's transaction")
	require.True(t, waiting, "the membership changes wait on the held lock")

	cancel()
	require.ErrorIs(t, result(t, ctx, done), context.Canceled)
	o.ended(t, ctx, c)
	release()
	assert.Equal(t, "a", c.name(t, ctx, "a"))
	assert.Equal(t, []string{"blue", "red"}, labels(t, c, "a", c.tenantA))

	_, err := o.products.Update(ctx, mergePatch(t, o.products, `{"labels":["after"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	assert.Equal(t, []string{"after"}, labels(t, c, "a", c.tenantA))
}

// A list in one snapshot whose context is cancelled while its includes
// wait, its transaction open, ends that transaction whichever way pgx
// handles the cancellation: closing the connection (pgx's default), which
// the pool discards and whose backend ends, and which returns ctx's error;
// or a cancel request (CancelRequestContextWatcherHandler), which returns
// the statement the server cancelled (57014), after which the transaction
// is rolled back and the connection kept. Either way the pool's one
// connection slot serves the next list.
func TestList_OneSnapshotCancelledMidList(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure []func(*pgxpool.Config)
		kept      bool
	}{
		{name: "closing the connection"},
		{name: "by a cancel request", kept: true, configure: []func(*pgxpool.Config){func(cfg *pgxpool.Config) {
			cfg.ConnConfig.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
				handler := &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: time.Minute}
				return handler
			}
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalog(t)
			ctx := testContext(t)
			o := c.observed(t, 1, tc.configure...)
			req := listRequest(t, o.products, walkQuery)
			// The pool's one connection prepares the list's statements now,
			// so the includes wait at their execution, after the page's
			// batch has begun the transaction.
			_, err := o.products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			require.NoError(t, err)
			before := o.await(t, ctx, c, "true", 1)

			release := c.hold(t, ctx, `LOCK TABLE product_labels IN ACCESS EXCLUSIVE MODE`)
			listCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			var page *filter.Page[product]
			done := make(chan error, 1)
			go func() {
				var err error
				page, err = o.products.List(listCtx, req, c.scopeA, quarry.OneSnapshot())
				done <- err
			}()
			o.await(t, ctx, c, "wait_event_type = 'Lock' AND state = 'active'", 1)
			cancel()
			err = result(t, ctx, done)
			if tc.kept {
				failed, ok := errors.AsType[*quarry.StatementError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "include labels", failed.Statement)
				pgErr, ok := errors.AsType[*pgconn.PgError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "57014", pgErr.Code)
			} else {
				require.ErrorIs(t, err, context.Canceled)
			}
			assert.Nil(t, page)
			o.ended(t, ctx, c)
			release()

			page, err = o.products.List(ctx, req, c.scopeA, quarry.OneSnapshot())
			require.NoError(t, err)
			assert.Equal(t, []string{"a", "b"}, c.names(pageIDs(page)...))
			after := o.await(t, ctx, c, "true", 1)
			if tc.kept {
				assert.Equal(t, before, after, "the connection was rolled back and kept")
			} else {
				assert.NotEqual(t, before, after, "the closed connection was discarded")
			}
		})
	}
}

// An update's statements run in one transaction on one connection, so the
// row locks its Current statement takes hold through every later send: a
// guarded update whose membership changes wait still holds the target its
// owner statement left unchanged, and another transaction cannot take it,
// until its relation statements have moved that target's memberships and
// its touch has written it. This is what keeps the changed and unchanged
// split exact, and why a pooler that cannot hold a transaction (PgBouncer's
// statement mode) refuses the update's BEGIN.
func TestUpdate_CurrentLocksHoldAcrossItsSends(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	release := c.hold(t, ctx, `LOCK TABLE product_labels IN SHARE MODE`)

	p := mergePatch(t, o.products, `{"name":"a","labels":["new"]}`)
	var res quarry.UpdateResult[product]
	done := make(chan error, 1)
	go func() {
		var err error
		res, err = o.products.Update(ctx, p, quarry.ByIDs(c.ids["a"], c.ids["b"]), c.scopeA, quarry.SkipUnchanged())
		done <- err
	}()
	o.await(t, ctx, c, "wait_event_type = 'Lock'", 1)
	other, err := c.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = other.Rollback(context.WithoutCancel(ctx)) }()
	_, err = other.Exec(ctx, `SELECT id FROM products WHERE id = $1 FOR UPDATE NOWAIT`, c.ids["a"])
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "55P03", pgErr.Code, "a, which the update leaves unchanged, is still locked")

	release()
	require.NoError(t, result(t, ctx, done))
	assert.ElementsMatch(t, []string{"a", "b"}, c.names(productIDs(res.Changed)...), "b's name and a's labels moved")
	assert.Empty(t, res.Unchanged)
	assert.Equal(t, []string{"new"}, labels(t, c, "a", c.tenantA))
	assert.Equal(t, []string{"new"}, labels(t, c, "b", c.tenantA))
}

// A deadline that passes while a policy's subquery sleeps ends the update
// with context.DeadlineExceeded the same way: the sleep ends on the server,
// nothing is written, and the pool's one connection slot serves the next
// update.
func TestUpdate_DeadlineInAPolicySubquery(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	slow := c.scopeA
	slow.Policy = &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{RawSQL: `EXISTS (SELECT 1 FROM pg_sleep(3600))`}}}

	p := mergePatch(t, o.products, `{"name":"renamed","labels":["new"]}`)
	updateCtx, expire := withExpiry(t, ctx)
	done := make(chan error, 1)
	go func() {
		_, err := o.products.Update(updateCtx, p, quarry.ByID(c.ids["a"]), slow)
		done <- err
	}()
	o.await(t, ctx, c, "wait_event = 'PgSleep'", 1)
	expire()
	require.ErrorIs(t, result(t, ctx, done), context.DeadlineExceeded)
	o.ended(t, ctx, c)
	assert.Equal(t, "a", c.name(t, ctx, "a"))
	assert.Equal(t, []string{"blue", "red"}, labels(t, c, "a", c.tenantA))

	_, err := o.products.Update(ctx, mergePatch(t, o.products, `{"labels":["after"]}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	assert.Equal(t, []string{"after"}, labels(t, c, "a", c.tenantA))
}

// A COMMIT cancelled while its deferred triggers run fails with 57014,
// and PostgreSQL rolls the transaction back before it commits: the
// caller's transaction gets that refusal as it is, not
// quarry.ErrCommitUnknown, and the update is not kept.
func TestTx_CommitCancelledInADeferredTriggerIsRefused(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	for _, stmt := range []string{
		`CREATE FUNCTION sleep_at_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				PERFORM pg_sleep(3600);
				RETURN NULL;
			END $$`,
		`CREATE CONSTRAINT TRIGGER sleep_at_commit AFTER UPDATE ON products DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION sleep_at_commit()`,
	} {
		_, err := c.pool.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	o.checked(t, ctx)
	appTx, err := o.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = appTx.Rollback(context.WithoutCancel(ctx)) })
	tx := quarrypgx.Tx(appTx)
	scoped, err := o.products.In(tx)
	require.NoError(t, err)
	_, err = scoped.Update(ctx, mergePatch(t, o.products, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- tx.Commit(ctx)
	}()
	sleeping := o.await(t, ctx, c, "wait_event = 'PgSleep'", 1)
	var cancelled bool
	require.NoError(t, c.pool.QueryRow(ctx, `SELECT pg_cancel_backend($1)`, sleeping[0]).Scan(&cancelled))
	require.True(t, cancelled)
	err = result(t, ctx, done)
	require.NotErrorIs(t, err, quarry.ErrCommitUnknown)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "the database's error is under the commit's: %v", err)
	assert.Equal(t, "57014", pgErr.Code)
	assert.Equal(t, "a", c.name(t, ctx, "a"), "the update is not kept")
}

// A transaction the provider began settles past its caller's cancellation,
// as a write's own transaction does: Commit and Rollback under a context
// that has ended still send their COMMIT and ROLLBACK, so the handler's
// decision stands and the connection goes back to the pool in use.
func TestBegin_SettlesPastTheCallersCancellation(t *testing.T) {
	tests := []struct {
		name   string
		settle func(*quarry.Tx, context.Context) error
		want   string
	}{
		{"commit", (*quarry.Tx).Commit, "renamed"},
		{"rollback", (*quarry.Tx).Rollback, "a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCatalog(t)
			ctx := testContext(t)
			o := c.observed(t, 1)
			o.checked(t, ctx)
			callerCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			tx, err := o.products.Provider().Begin(callerCtx)
			require.NoError(t, err)
			// A failure before the settle leaves the transaction holding the
			// connection the pool's Close waits for; a rollback after the
			// settle does nothing.
			t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
			scoped, err := o.products.In(tx)
			require.NoError(t, err)
			_, err = scoped.Update(callerCtx, mergePatch(t, o.products, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
			require.NoError(t, err)
			began := o.await(t, ctx, c, "true", 1)

			cancel()
			err = tt.settle(tx, callerCtx)
			require.NoError(t, err)
			assert.Equal(t, tt.want, c.name(t, ctx, "a"))
			assert.Equal(t, began, o.await(t, ctx, c, "state = 'idle'", 1), "the connection is kept")
		})
	}
}

// Provider.Transact commits once fn returns nil, whatever fn's context does
// since: a deadline that ends after fn's last write keeps what fn wrote.
func TestTransact_CommitsPastTheCallersCancellation(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	o.checked(t, ctx)
	callerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	err := o.products.Provider().Transact(callerCtx, func(ctx context.Context, tx *quarry.Tx) error {
		scoped, err := o.products.In(tx)
		if err != nil {
			return err
		}
		_, err = scoped.Update(ctx, mergePatch(t, o.products, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
		cancel()
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, "renamed", c.name(t, ctx, "a"))
}

// The settle timeout bounds the COMMIT of a transaction the provider began,
// here run out before the COMMIT is sent: the commit fails with the
// deadline, its outcome known since pgx sent nothing, and the pool discards
// the connection pgx closed.
func TestBegin_CommitBoundedBySettleTimeout(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	o := c.observed(t, 1)
	p := provider(t, ctx, o.pool, quarrypgx.SettleTimeout(time.Nanosecond))
	tx, err := p.Begin(ctx)
	require.NoError(t, err)
	began := o.await(t, ctx, c, "true", 1)

	err = tx.Commit(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the commit's settle timeout")
	require.NotErrorIs(t, err, quarry.ErrCommitUnknown)
	require.NoError(t, tx.Rollback(ctx), "a rollback after the commit does nothing")
	o.await(t, ctx, c, fmt.Sprintf("pid = %d", began[0]), 0)
}
