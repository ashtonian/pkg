//go:build integration

package quarrypgx_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
)

// A write whose first statement locks its targets reaches those rows alone
// afterwards. Under READ COMMITTED each statement reads its own snapshot,
// so a statement that read the target again would reach a row that came
// to match it in between, here one another transaction restored: it would
// lock that row after rows of higher keys, and deadlock with a write that
// locks the same rows in key order, or write a row its judge never read.
// Each case holds the write between its first statement and the next
// (pauseAt) while another transaction restores the row; nothing depends on
// timing.

// pauseAt holds the first stage named stage, at its start or, when atEnd,
// at its end, until resume.
type pauseAt struct {
	stage   quarry.StageName
	atEnd   bool
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
	resumed sync.Once
}

// newPauseAt is a pause at stage that resumes once the test ends, whatever
// failed first, so no write is left held.
func newPauseAt(t *testing.T, stage quarry.StageName, atEnd bool) *pauseAt {
	p := &pauseAt{stage: stage, atEnd: atEnd, reached: make(chan struct{}), release: make(chan struct{})}
	p.armed.Store(true)
	t.Cleanup(p.resume)
	return p
}

func (p *pauseAt) resume() {
	p.resumed.Do(func() { close(p.release) })
}

func (p *pauseAt) hold(s quarry.Stage, atEnd bool) {
	if s.Name != p.stage || atEnd != p.atEnd {
		return
	}
	if !p.armed.CompareAndSwap(true, false) {
		return
	}
	close(p.reached)
	<-p.release
}

func (p *pauseAt) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	p.hold(s, false)
	return ctx
}

func (p *pauseAt) StageEnd(_ context.Context, s quarry.Stage, _ quarry.StageEnd) {
	p.hold(s, true)
}

// await is the first value ch sends, or the test's failure once ctx ends.
func await[T any](t *testing.T, ctx context.Context, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatalf("%s: %v", what, ctx.Err())
		var zero T
		return zero
	}
}

// lockedTargets is the catalog with a provider over o's pool that holds
// the first write at pause, d and e of tenant A, d deleted and e live,
// and the filter target of both.
type lockedTargets struct {
	c      *catalog
	o      observed
	paused *quarry.Resource[product]
	d, e   uuid.UUID
	both   quarry.Target
}

func newLockedTargets(t *testing.T, pause *pauseAt) lockedTargets {
	t.Helper()
	c := newCatalog(t)
	o := c.observed(t, 4)
	paused := newProducts(provider(t, testContext(t), o.pool, quarrypgx.Observer(pause)))
	d, e := c.ids["d"], c.ids["e"]
	require.Less(t, d.String(), e.String(), "d's key orders before e's")
	filter, err := paused.ParseFilterMap(map[string]any{"id": map[string]any{"$in": []string{d.String(), e.String()}}})
	require.NoError(t, err)
	lt := lockedTargets{c: c, o: o, paused: paused, d: d, e: e, both: quarry.ByFilter(filter)}
	return lt
}

// restoreThenLockBoth restores d, then starts an update of d and e on o's
// pool that locks them in key order: it takes d and waits for e, which the
// held write locked. The update's outcome is sent on the channel returned.
func (lt lockedTargets) restoreThenLockBoth(t *testing.T, ctx context.Context) <-chan updated {
	t.Helper()
	_, err := lt.c.products.Restore(ctx, quarry.ByKey(quarry.Key{lt.d}), lt.c.scopeA)
	require.NoError(t, err)
	price, err := lt.o.products.ParseMergePatch([]byte(`{"price":2}`))
	require.NoError(t, err)
	done := make(chan updated, 1)
	go func() {
		res, err := lt.o.products.Update(ctx, price, quarry.ByKeys(quarry.Key{lt.d}, quarry.Key{lt.e}), lt.c.scopeA)
		done <- updated{res: res, err: err}
	}()
	lt.o.await(t, ctx, lt.c, "wait_event_type = 'Lock'", 1)
	return done
}

type updated struct {
	res quarry.UpdateResult[product]
	err error
}

// An update of a filter target locks it first (Lock), in key order; a row
// restored once Lock ran is not the update's.
func TestLockedTargets_AnUpdateWritesTheRowsItsLockLocked(t *testing.T) {
	ctx := testContext(t)
	pause := newPauseAt(t, quarry.StageOwner, false)
	lt := newLockedTargets(t, pause)
	price, err := lt.paused.ParseMergePatch([]byte(`{"price":1}`))
	require.NoError(t, err)
	first := make(chan updated, 1)
	go func() {
		res, err := lt.paused.Update(ctx, price, lt.both, lt.c.scopeA)
		first <- updated{res: res, err: err}
	}()
	await(t, ctx, pause.reached, "the update's owner statement")

	second := lt.restoreThenLockBoth(t, ctx)
	pause.resume()
	got := await(t, ctx, first, "the held update")
	require.NoError(t, got.err, "the held update")
	assert.Equal(t, []uuid.UUID{lt.e}, productIDs(got.res.Changed), "the row its Lock locked, not the one restored since")
	then := await(t, ctx, second, "the update of both")
	require.NoError(t, then.err, "the update of both")
	assert.ElementsMatch(t, []uuid.UUID{lt.d, lt.e}, productIDs(then.res.Changed))
}

// A replace that holds members to the stored row reads it first (Current)
// and judges what it read: a row restored once Current found none is not
// the replace's, which writes nothing.
func TestLockedTargets_AJudgedReplaceWritesNoRowItsJudgeDidNotRead(t *testing.T) {
	ctx := testContext(t)
	pause := newPauseAt(t, quarry.StageCurrent, true)
	lt := newLockedTargets(t, pause)
	body := fmt.Sprintf(`{"id":%q,"name":"replaced","category":"toys","price":3,"sizes":["m"]}`, lt.d)
	req, err := lt.paused.ParseReplace([]byte(body))
	require.NoError(t, err)
	plan, err := lt.paused.BuildReplace(ctx, req, quarry.Key{lt.d}, lt.c.scopeA)
	require.NoError(t, err)
	require.True(t, plan.Judges(), "the body holds its id to the stored row")
	first := make(chan error, 1)
	go func() {
		_, err := lt.paused.Replace(ctx, req, quarry.Key{lt.d}, lt.c.scopeA)
		first <- err
	}()
	await(t, ctx, pause.reached, "the replace's current statement")

	_, err = lt.c.products.Restore(ctx, quarry.ByKey(quarry.Key{lt.d}), lt.c.scopeA)
	require.NoError(t, err)
	pause.resume()
	err = await(t, ctx, first, "the held replace")
	require.ErrorIs(t, err, quarry.ErrNotFound, "Current read no live row")
	var name string
	err = lt.c.pool.QueryRow(ctx, `SELECT name FROM products WHERE id = $1`, lt.d).Scan(&name)
	require.NoError(t, err)
	assert.Equal(t, "d", name, "the restored row stands as restored")
}

// A hard delete of a filter target locks it first (Lock), then removes
// its pairs and its rows; a row restored once Lock ran is not the
// delete's.
func TestLockedTargets_AHardDeleteRemovesTheRowsItsLockLocked(t *testing.T) {
	ctx := testContext(t)
	pause := newPauseAt(t, quarry.StageRelations, false)
	lt := newLockedTargets(t, pause)
	type deleted struct {
		res quarry.DeleteResult[product]
		err error
	}
	first := make(chan deleted, 1)
	go func() {
		res, err := lt.paused.Delete(ctx, lt.both, lt.c.scopeA, quarry.Hard())
		first <- deleted{res: res, err: err}
	}()
	await(t, ctx, pause.reached, "the delete's pair removal")

	second := lt.restoreThenLockBoth(t, ctx)
	pause.resume()
	got := await(t, ctx, first, "the held delete")
	require.NoError(t, got.err, "the held delete")
	assert.Equal(t, []uuid.UUID{lt.e}, productIDs(got.res.Deleted), "the row its Lock locked, not the one restored since")
	then := await(t, ctx, second, "the update of both")
	require.NoError(t, then.err, "the update of both")
	assert.Equal(t, []uuid.UUID{lt.d}, productIDs(then.res.Changed), "e is gone")
}
