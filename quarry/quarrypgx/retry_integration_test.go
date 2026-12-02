//go:build integration

package quarrypgx_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// A transaction PostgreSQL aborts to keep transactions serializable
// (40001) or to break a deadlock (40P01) kept nothing. By default the
// provider returns the abort at once; given a retry policy it runs a write
// in a transaction of its own, or a Transact function, again from its
// start, within the policy's attempts. A trigger raises each abort, the
// first budget times it fires: at the UPDATE (BEFORE UPDATE), or at the
// COMMIT (a deferred constraint trigger). A sequence counts the firings,
// which an aborted attempt's rollback does not undo, so on one row the
// count is the attempts that reached it.

// abortPlace is where an injected abort reaches a write: the head of the
// trigger that raises it, its table left to fill.
type abortPlace struct {
	name    string
	trigger string
}

func abortPlaces() []abortPlace {
	places := []abortPlace{
		{"at the update", "CREATE TRIGGER abort_first BEFORE UPDATE ON %s FOR EACH ROW"},
		{"at the commit", "CREATE CONSTRAINT TRIGGER abort_first AFTER UPDATE ON %s DEFERRABLE INITIALLY DEFERRED FOR EACH ROW"},
	}
	return places
}

// atTheUpdate is the abort raised by the UPDATE itself.
func atTheUpdate() abortPlace {
	place := abortPlaces()[0]
	return place
}

// injectAborts makes every update of table, on pool's schema, abort with
// code at place the first budget times its trigger fires. The function
// returned reads how many times it has fired.
func injectAborts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string, place abortPlace, code string, budget int) func() int64 {
	t.Helper()
	trigger := fmt.Sprintf(place.trigger, table) + fmt.Sprintf(" EXECUTE FUNCTION abort_first('%s', '%d')", code, budget)
	for _, stmt := range []string{
		`CREATE SEQUENCE abort_firings`,
		`CREATE FUNCTION abort_first() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF nextval('abort_firings') <= TG_ARGV[1]::bigint THEN
					RAISE EXCEPTION 'aborted by the test' USING ERRCODE = TG_ARGV[0];
				END IF;
				RETURN NEW;
			END $$`,
		trigger,
	} {
		_, err := pool.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	fired := func() int64 {
		var n int64
		err := pool.QueryRow(ctx, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM abort_firings`).Scan(&n)
		require.NoError(t, err)
		return n
	}
	return fired
}

// attemptsSeen records the attempt each stage the provider reports belongs
// to (quarry.Stage.Attempt).
type attemptsSeen struct {
	mu       sync.Mutex
	attempts []int
}

func (a *attemptsSeen) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Contains(a.attempts, s.Attempt) {
		a.attempts = append(a.attempts, s.Attempt)
	}
	return ctx
}

func (*attemptsSeen) StageEnd(context.Context, quarry.Stage, quarry.StageEnd) {}

func (a *attemptsSeen) seen() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := slices.Sorted(slices.Values(a.attempts))
	return seen
}

// retrying is products on c's pool under a policy of attempts attempts
// that waits a millisecond at most, its stages recorded by seen.
func retrying(t *testing.T, c *catalog, attempts int, seen *attemptsSeen) (*quarry.Provider, *quarry.Resource[product]) {
	t.Helper()
	policy := quarry.RetryPolicy{MaxAttempts: attempts, Backoff: time.Millisecond, MaxBackoff: time.Millisecond}
	p := provider(t, testContext(t), c.pool, quarrypgx.Retries(policy), quarrypgx.Observer(seen))
	products := newProducts(p)
	return p, products
}

// priceOf is the stored price of c's product named name.
func priceOf(t *testing.T, ctx context.Context, c *catalog, name string) float64 {
	t.Helper()
	var price float64
	err := c.pool.QueryRow(ctx, `SELECT price FROM products WHERE id = $1`, c.ids[name]).Scan(&price)
	require.NoError(t, err)
	return price
}

// By default an aborted write, and an aborted Transact function, is
// returned at once: the caller decides whether to send it again, and a
// write sent again past the abort succeeds.
func TestRetries_ByDefaultAnAbortedTransactionRunsOnce(t *testing.T) {
	ctx := testContext(t)
	c := newCatalog(t)
	fired := injectAborts(t, ctx, c.pool, "products", atTheUpdate(), "40001", 2)
	price := mergePatch(t, c.products, `{"price":7}`)

	_, err := c.products.Update(ctx, price, quarry.ByID(c.ids["a"]), c.scopeA)
	require.ErrorIs(t, err, quarry.ErrSerialization)
	assert.NotContains(t, err.Error(), "attempts", "no attempt was run again")
	assert.Equal(t, int64(1), fired(), "one attempt")

	runs := 0
	err = c.provider.Transact(ctx, func(txCtx context.Context, tx *quarry.Tx) error {
		runs++
		scoped, scopeErr := c.products.In(tx)
		if scopeErr != nil {
			return scopeErr
		}
		_, updateErr := scoped.Update(txCtx, price, quarry.ByID(c.ids["a"]), c.scopeA)
		return updateErr
	})
	require.ErrorIs(t, err, quarry.ErrSerialization)
	assert.Equal(t, 1, runs, "Transact ran its function once")
	assert.Equal(t, int64(2), fired())
	assert.InDelta(t, 50.0, priceOf(t, ctx, c, "a"), 1e-9, "nothing was kept")

	_, err = c.products.Update(ctx, price, quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err, "sent again past the aborts")
	assert.InDelta(t, 7.0, priceOf(t, ctx, c, "a"), 1e-9)
}

// Given a retry policy, a write in a transaction of its own that
// PostgreSQL aborts with 40001 or 40P01, at the UPDATE or at the COMMIT,
// runs again from its start until an attempt commits: each attempt
// reports its stages under its number, and the row holds the write once.
func TestRetries_RunAnAbortedWriteAgainToSuccess(t *testing.T) {
	for _, code := range []string{"40001", "40P01"} {
		for _, place := range abortPlaces() {
			t.Run(code+" "+place.name, func(t *testing.T) {
				ctx := testContext(t)
				c := newCatalog(t)
				fired := injectAborts(t, ctx, c.pool, "products", place, code, 2)
				seen := &attemptsSeen{}
				_, products := retrying(t, c, 3, seen)

				res, err := products.Update(ctx, mergePatch(t, products, `{"price":7}`), quarry.ByID(c.ids["a"]), c.scopeA)
				require.NoError(t, err)
				assert.Equal(t, []string{"a"}, c.names(productIDs(res.Changed)...))
				assert.Equal(t, int64(3), fired(), "two aborted attempts, then the one that committed")
				assert.Equal(t, []int{1, 2, 3}, seen.seen(), "each attempt's stages carry its number")
				assert.InDelta(t, 7.0, priceOf(t, ctx, c, "a"), 1e-9)
			})
		}
	}
}

// An abort on every attempt the policy allows is returned once they run
// out, saying how many ran, and nothing is kept.
func TestRetries_StopAtTheirBound(t *testing.T) {
	ctx := testContext(t)
	c := newCatalog(t)
	fired := injectAborts(t, ctx, c.pool, "products", atTheUpdate(), "40P01", 5)
	_, products := retrying(t, c, 3, &attemptsSeen{})

	_, err := products.Update(ctx, mergePatch(t, products, `{"price":7}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.ErrorIs(t, err, quarry.ErrSerialization)
	require.ErrorContains(t, err, "quarrypgx: 3 attempts: ")
	assert.Equal(t, int64(3), fired())
	assert.InDelta(t, 50.0, priceOf(t, ctx, c, "a"), 1e-9, "nothing was kept")
}

// A write in a transaction the application holds is never run again, even
// under a retry policy: the transaction is the unit to run again. A
// Transact function is that unit, and runs again whole.
func TestRetries_RunTheApplicationsTransactionWholeOrNotAtAll(t *testing.T) {
	ctx := testContext(t)
	c := newCatalog(t)
	fired := injectAborts(t, ctx, c.pool, "products", atTheUpdate(), "40001", 1)
	p, products := retrying(t, c, 3, &attemptsSeen{})
	price := mergePatch(t, products, `{"price":7}`)

	appTx := beginTx(t, ctx, c, pgx.TxOptions{})
	held, err := products.In(quarrypgx.Tx(appTx))
	require.NoError(t, err)
	_, err = held.Update(ctx, price, quarry.ByID(c.ids["a"]), c.scopeA)
	require.ErrorIs(t, err, quarry.ErrSerialization)
	assert.Equal(t, int64(1), fired(), "the write in the application's transaction ran once")
	require.NoError(t, appTx.Rollback(ctx))

	_, err = c.pool.Exec(ctx, `ALTER SEQUENCE abort_firings RESTART`)
	require.NoError(t, err)
	runs := 0
	err = p.Transact(ctx, func(txCtx context.Context, tx *quarry.Tx) error {
		runs++
		scoped, scopeErr := products.In(tx)
		if scopeErr != nil {
			return scopeErr
		}
		_, updateErr := scoped.Update(txCtx, price, quarry.ByID(c.ids["a"]), c.scopeA)
		return updateErr
	})
	require.NoError(t, err)
	assert.Equal(t, 2, runs, "Transact ran its function again after the abort")
	assert.InDelta(t, 7.0, priceOf(t, ctx, c, "a"), 1e-9)
}

// Open takes the policy from its Config: max_attempts above one runs an
// aborted write again.
func TestOpen_TakesTheRetryPolicyFromItsConfig(t *testing.T) {
	ctx := pgtest.Context(t)
	cfg := configOn(t, serverDSN(t))
	cfg.MaxAttempts = 2
	cfg.RetryBackoff = time.Millisecond
	cfg.RetryBackoffMax = time.Millisecond
	opened, err := quarrypgx.Open(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	pool := opened.Pool()
	_, err = pool.Exec(ctx, `CREATE TABLE notes (id text PRIMARY KEY, body text NOT NULL)`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO notes VALUES ('n1', 'first')`)
	require.NoError(t, err)
	fired := injectAborts(t, ctx, pool, "notes", atTheUpdate(), "40001", 1)
	notes := quarry.MustNew[note](opened.Provider(), "notes")
	edit, err := notes.ParseMergePatch([]byte(`{"body":"edited"}`))
	require.NoError(t, err)

	res, err := notes.Update(ctx, edit, quarry.ByID("n1"), quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	assert.Equal(t, "edited", res.Changed[0].Body)
	assert.Equal(t, int64(2), fired(), "the aborted attempt, then the one that committed")
}
