//go:build integration

package quarrypgx_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
)

// stageKey holds, in the context a stageLog's StageStart returns, the
// stage's name and its index in the order the stages started.
type stageKey struct{}

// startedStage is what a stageLog's StageStart puts in a stage's context.
type startedStage struct {
	index int
	name  quarry.StageName
}

// stageLog is an observer that keeps each stage and how it ended, and marks
// the context each stage runs under (stageKey).
type stageLog struct {
	mu     sync.Mutex
	stages []loggedStage
}

type loggedStage struct {
	quarry.Stage
	ends []quarry.StageEnd
}

func (l *stageLog) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stages = append(l.stages, loggedStage{Stage: s})
	stageStart := context.WithValue(ctx, stageKey{}, startedStage{index: len(l.stages) - 1, name: s.Name})
	return stageStart
}

func (l *stageLog) StageEnd(ctx context.Context, _ quarry.Stage, end quarry.StageEnd) {
	l.mu.Lock()
	defer l.mu.Unlock()
	started, ok := ctx.Value(stageKey{}).(startedStage)
	if !ok {
		panic("stageLog: a stage ended without the context its start returned")
	}
	l.stages[started.index].ends = append(l.stages[started.index].ends, end)
}

// take is every stage since the last take by name, each of which must have
// ended once, and how it ended.
func (l *stageLog) take(t *testing.T) ([]string, []quarry.StageEnd) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	names := make([]string, len(l.stages))
	ends := make([]quarry.StageEnd, len(l.stages))
	for i, s := range l.stages {
		names[i] = s.Statement()
		if assert.Len(t, s.ends, 1, "stage %q ends once", s.Name) {
			ends[i] = s.ends[0]
		}
	}
	l.stages = nil
	return names, ends
}

// stageTracer is a pgx tracer that keeps, for each connection the pool hands
// out and each statement or batch pgx sends, the stage named by the context
// pgx was given (stageKey), "" for none: "acquire acquire", "query begin
// begin", "batch 1 owner", "batch 2 ".
type stageTracer struct {
	mu    sync.Mutex
	on    bool
	calls []string
}

func (s *stageTracer) record(ctx context.Context, call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return
	}
	started, _ := ctx.Value(stageKey{}).(startedStage)
	s.calls = append(s.calls, call+" "+string(started.name))
}

// start records from now on; take returns what was recorded since.
func (s *stageTracer) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.on, s.calls = true, nil
}

func (s *stageTracer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

func (s *stageTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	s.record(ctx, "acquire")
	return ctx
}

func (s *stageTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

func (s *stageTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.record(ctx, "query "+strings.ToLower(data.SQL))
	return ctx
}

func (s *stageTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *stageTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.record(ctx, fmt.Sprintf("batch %d", data.Batch.Len()))
	return ctx
}

func (s *stageTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *stageTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// logged is the catalog's products on a pool of maxConns connections, each
// with its own application name (observed), configured by configure, on a
// provider that reports its stages to log, checked against the catalog
// (quarry.Provider.Check) as an application's main checks it, so log holds
// the requests' stages alone.
func (c *catalog) logged(t *testing.T, maxConns int32, log *stageLog, configure ...func(*pgxpool.Config)) observed {
	t.Helper()
	app := "quarrypgx_" + strings.ToLower(rand.Text())
	ctx := testContext(t)
	pool := c.open(t, ctx, pgx.QueryExecModeCacheStatement, append([]func(*pgxpool.Config){func(cfg *pgxpool.Config) {
		cfg.MaxConns = maxConns
		cfg.ConnConfig.RuntimeParams["application_name"] = app
	}}, configure...)...)
	p := provider(t, ctx, pool, quarrypgx.Observer(log))
	o := observed{pool: pool, app: app, products: newProducts(p)}
	require.NoError(t, p.Check(ctx))
	names, _ := log.take(t)
	require.Equal(t, []string{"acquire", "catalog", "constraints"}, names, "the check reads the catalog once")
	return o
}

// The pool's wait for a connection runs under the acquire stage's context,
// a statement sent alone (a transaction's BEGIN and COMMIT, a batch of
// one) under its own stage's, and a batch of several, whose stages
// overlap, under the request's: a span the observer starts for a stage is
// the parent of whatever a pgx tracer records for it.
func TestObserver_StageContextReachesPgx(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	tracer := &stageTracer{}
	log := &stageLog{}
	o := c.logged(t, 1, log, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = tracer })
	tracer.start()

	_, err := o.products.Update(ctx, mergePatch(t, o.products, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	names, _ := log.take(t)
	assert.Equal(t, []string{"acquire", "begin", "owner", "commit"}, names)
	assert.Equal(t, []string{"acquire acquire", "query begin begin", "batch 1 owner", "query commit commit"}, tracer.take())

	_, err = listProducts(t, ctx, o.products, `include_total=exact`, c.scopeA)
	require.NoError(t, err)
	names, _ = log.take(t)
	assert.Equal(t, []string{"acquire", "page", "count"}, names)
	assert.Equal(t, []string{"acquire acquire", "batch 2 "}, tracer.take())
}

// An estimated total sends its estimate with the page, in the count's
// place. Below the threshold the count follows, with the includes, on a
// second batch; at or above it the estimate is the total and no count runs.
// In one snapshot both batches run in its transaction.
func TestObserver_EstimatedTotalStages(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	log := &stageLog{}
	o := c.logged(t, 1, log)
	exact, err := listProducts(t, ctx, o.products, `include_total=exact&include=labels`, c.scopeA)
	require.NoError(t, err)
	log.take(t)
	req := listRequest(t, o.products, `include_total=estimated&include=labels`)
	for _, tt := range []struct {
		name      string
		opts      []quarry.ListOption
		stages    []string
		estimated bool
	}{
		{name: "below the threshold", stages: []string{"acquire", "page", "estimate", "acquire", "count", "include labels"}},
		{name: "at the threshold", opts: []quarry.ListOption{quarry.ExactBelow(0)}, stages: []string{"acquire", "page", "estimate", "acquire", "include labels"}, estimated: true},
		{
			name:   "one snapshot",
			opts:   []quarry.ListOption{quarry.OneSnapshot()},
			stages: []string{"acquire", "begin", "page", "estimate", "count", "include labels", "commit"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page, err := o.products.List(ctx, req, c.scopeA, tt.opts...)
			require.NoError(t, err)
			names, _ := log.take(t)
			assert.Equal(t, tt.stages, names)
			require.NotNil(t, page.PageInfo.TotalCount)
			assert.Equal(t, tt.estimated, page.PageInfo.TotalCountEstimated)
			if !tt.estimated {
				assert.Equal(t, exact.PageInfo.TotalCount, page.PageInfo.TotalCount, "tenant A's products, counted")
			}
		})
	}
}

// A list cancelled while the first statement of its batch waits ends that
// statement's stage with the cancellation, which the list's error wraps,
// and every later stage of the batch as not run, each once; the pool's one
// connection serves the next list.
func TestObserver_CancelledMidBatch(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	log := &stageLog{}
	o := c.logged(t, 1, log)
	release := c.hold(t, ctx, `LOCK TABLE products IN ACCESS EXCLUSIVE MODE`)

	req := listRequest(t, o.products, `include_total=exact`)
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := o.products.List(listCtx, req, c.scopeA)
		done <- err
	}()
	o.await(t, ctx, c, "wait_event_type = 'Lock'", 1)
	cancel()
	err := result(t, ctx, done)
	require.ErrorIs(t, err, context.Canceled)
	names, ends := log.take(t)
	require.Equal(t, []string{"acquire", "page", "count"}, names)
	require.NoError(t, ends[0].Err)
	require.Error(t, ends[1].Err)
	require.ErrorIs(t, err, ends[1].Err, "the list's error wraps the page stage's end")
	_, named := errors.AsType[*quarry.StatementError](ends[1].Err)
	assert.False(t, named, "the stage ends with the cause: %v", ends[1].Err)
	require.ErrorIs(t, ends[2].Err, quarry.ErrStageNotRun)
	o.ended(t, ctx, c)
	release()

	_, err = listProducts(t, ctx, o.products, `include_total=exact`, c.scopeA)
	require.NoError(t, err)
}

// A batch pgx refuses before sending any of it, as one of its statements
// does not prepare, fails at the statement whose SQL the failure names
// rather than at the batch's first: here the facets, whose column is gone,
// while the page, which the pool's one connection prepared before, is not
// prepared again. The request's error names the same stage, and the
// batch's other stages end as not run.
func TestObserver_BatchRefusedAtTheStatementThatDidNotPrepare(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	log := &stageLog{}
	o := c.logged(t, 1, log)
	_, err := listProducts(t, ctx, o.products, "", c.scopeA)
	require.NoError(t, err)
	log.take(t)
	rename(t, ctx, c, "products", "category", "kind")

	_, err = listProducts(t, ctx, o.products, `include_total=exact&facets=category`, c.scopeA)
	var refused pgx.ErrPreprocessingBatch
	require.ErrorAs(t, err, &refused)
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "facets", failed.Statement)
	names, ends := log.take(t)
	require.Equal(t, []string{"acquire", "page", "count", "facets"}, names)
	require.ErrorIs(t, ends[1].Err, quarry.ErrStageNotRun)
	require.ErrorIs(t, ends[2].Err, quarry.ErrStageNotRun)
	require.Error(t, ends[3].Err)
	require.ErrorIs(t, err, ends[3].Err, "the list's error wraps the facets stage's end")
}

// sendPanicked is what a panickingSend panics with.
const sendPanicked = "panickingSend: a panic as pgx sends a batch"

// panickingSend is a pgx tracer that, once armed, panics as pgx starts to
// send a batch, as a parameter's driver.Valuer would as pgx encodes it:
// inside SendBatch, before it returns the batch's results.
type panickingSend struct {
	stageTracer
	armed sync.Mutex
	arm   bool
}

func (p *panickingSend) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	p.armed.Lock()
	fire := p.arm
	p.arm = false
	p.armed.Unlock()
	if fire {
		panic(sendPanicked)
	}
	traceBatchStart := p.stageTracer.TraceBatchStart(ctx, conn, data)
	return traceBatchStart
}

// A panic inside SendBatch, before any of the batch's results exists, ends
// every stage of the batch as panicked, and the update's transaction is
// rolled back: every stage ends once, and the pool's one connection serves
// the next request.
func TestObserver_PanicAsTheBatchIsSent(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	log := &stageLog{}
	tracer := &panickingSend{}
	o := c.logged(t, 1, log, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = tracer })
	renaming := mergePatch(t, o.products, `{"name":"renamed"}`)

	tracer.armed.Lock()
	tracer.arm = true
	tracer.armed.Unlock()
	assert.PanicsWithValue(t, sendPanicked, func() {
		_, _ = o.products.Update(ctx, renaming, quarry.ByID(c.ids["a"]), c.scopeA)
	})
	names, ends := log.take(t)
	require.Equal(t, []string{"acquire", "begin", "owner", "rollback"}, names)
	require.NoError(t, ends[0].Err)
	require.NoError(t, ends[1].Err)
	require.ErrorIs(t, ends[2].Err, quarry.ErrStagePanicked)
	require.NoError(t, ends[3].Err)
	assert.Equal(t, "a", c.name(t, ctx, "a"))

	_, err := o.products.Update(ctx, renaming, quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err, "the pool's one connection serves the next request")
	assert.Equal(t, "renamed", c.name(t, ctx, "a"))
}

// A transaction whose connection the server closes before its COMMIT
// fails at the commit stage: the stage and the caller see the same outcome,
// unknown or not (quarry.ErrCommitUnknown), every stage ends once, and the
// pool discards the connection and serves the next request on a new one.
func TestObserver_ConnectionClosedMidTransaction(t *testing.T) {
	c := newCatalog(t)
	ctx := testContext(t)
	log := &stageLog{}
	o := c.logged(t, 1, log)

	tx, err := o.products.Provider().Begin(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback(ctx), "a failed commit settled the transaction") }()
	scoped, err := o.products.In(tx)
	require.NoError(t, err)
	_, err = scoped.Update(ctx, mergePatch(t, scoped, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err)
	pid := o.await(t, ctx, c, "state = 'idle in transaction'", 1)[0]
	_, err = c.pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, pid)
	require.NoError(t, err)
	o.await(t, ctx, c, "true", 0)

	err = tx.Commit(ctx)
	require.Error(t, err)
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "commit", failed.Statement)
	names, ends := log.take(t)
	require.Equal(t, []string{"acquire", "begin", "savepoint", "owner", "release savepoint", "commit"}, names)
	commit := ends[len(ends)-1]
	require.Error(t, commit.Err)
	require.ErrorIs(t, err, commit.Err, "the commit's error wraps the stage's end")
	assert.Equal(t, errors.Is(err, quarry.ErrCommitUnknown), errors.Is(commit.Err, quarry.ErrCommitUnknown), "the stage and the caller agree whether the commit may have taken")
	assert.Equal(t, "a", c.name(t, ctx, "a"), "the server rolled the transaction back as the connection closed")

	_, err = o.products.Update(ctx, mergePatch(t, o.products, `{"name":"after"}`), quarry.ByID(c.ids["a"]), c.scopeA)
	require.NoError(t, err, "the pool serves the next request on a new connection")
	assert.Equal(t, "after", c.name(t, ctx, "a"))
}
