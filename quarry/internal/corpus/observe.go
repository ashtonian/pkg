//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// stageRecorder is an Observer that keeps each stage reported to it, in
// the order the stages started, with how each ended.
type stageRecorder struct {
	mu     sync.Mutex
	stages []recordedStage
	// strays counts the ends reported with a context no start returned.
	strays int
}

// recordedStage is a stage as it started, and each end reported for it
// with the context its start returned.
type recordedStage struct {
	quarry.Stage
	ends []recordedEnd
}

type recordedEnd struct {
	stage quarry.Stage
	end   quarry.StageEnd
}

// recordedKey holds, in the context a stage's start returned, the stage's
// index in the recorder.
type recordedKey struct{}

func (r *stageRecorder) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stages = append(r.stages, recordedStage{Stage: s})
	stageStart := context.WithValue(ctx, recordedKey{}, len(r.stages)-1)
	return stageStart
}

func (r *stageRecorder) StageEnd(ctx context.Context, s quarry.Stage, end quarry.StageEnd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := ctx.Value(recordedKey{}).(int)
	if !ok || i >= len(r.stages) {
		r.strays++
		return
	}
	r.stages[i].ends = append(r.stages[i].ends, recordedEnd{stage: s, end: end})
}

// observerPanicked is what a panickingObserver panics with.
const observerPanicked = "panickingObserver: an observer that panics"

// panickingObserver records stages as stageRecorder does and, once armed,
// panics with observerPanicked at the at'th stage reported from then: as
// it starts, before it is recorded, or, ending, as it ends, once its end
// is recorded. It panics once; the stages a request runs as the panic
// unwinds are recorded as any other.
type panickingObserver struct {
	stageRecorder
	at     int
	ending bool
	// mu guards armed, started and fired.
	mu      sync.Mutex
	armed   bool
	started int
	fired   bool
}

// arm clears what was recorded and arms the observer.
func (p *panickingObserver) arm(t *testing.T) {
	t.Helper()
	p.take(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed = true
}

// hasFired reports whether the observer has panicked.
func (p *panickingObserver) hasFired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fired
}

// fires reports whether the observer panics now, at the stage at index i
// as it starts or ends; it panics once.
func (p *panickingObserver) fires(i int, ending bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed || ending != p.ending || i != p.at {
		return false
	}
	p.armed, p.fired = false, true
	return true
}

func (p *panickingObserver) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	p.mu.Lock()
	i := p.started
	if p.armed {
		p.started++
	}
	p.mu.Unlock()
	if p.fires(i, false) {
		panic(observerPanicked)
	}
	stageStart := p.stageRecorder.StageStart(ctx, s)
	return stageStart
}

func (p *panickingObserver) StageEnd(ctx context.Context, s quarry.Stage, end quarry.StageEnd) {
	p.stageRecorder.StageEnd(ctx, s, end)
	i, ok := ctx.Value(recordedKey{}).(int)
	if ok && p.fires(i, true) {
		panic(observerPanicked)
	}
}

// retryInjector records stages as stageRecorder does, for a provider on a
// CockroachDB pool of one connection that opens with setting, one of
// CockroachDB's retry-error injections, on: every explicit transaction on
// it then fails with 40001, at its first statement after BEGIN
// (inject_retry_errors_enabled) or at its COMMIT
// (inject_retry_errors_on_commit_enabled). Armed with the database's
// handle on that pool, it turns setting off as the attempt after the first
// failing ones starts, at its acquire, when the connection is back in the
// pool, and then commits between, statements that change what the next
// attempt reads; with failing 0 it never does, and every attempt fails.
type retryInjector struct {
	stageRecorder
	setting string
	between []string
	db      *sql.DB
	failing int
	// err is the statements' failure, which the request's goroutine cannot
	// fail the test with.
	err error
}

func (r *retryInjector) arm(t *testing.T, db *sql.DB, failing int) {
	t.Helper()
	r.take(t)
	r.db, r.failing = db, failing
}

func (r *retryInjector) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	if r.db != nil && r.failing > 0 && s.Name == quarry.StageAcquire && s.Attempt == r.failing+1 {
		for _, stmt := range append([]string{"SET " + r.setting + " = false"}, r.between...) {
			_, err := r.db.ExecContext(ctx, stmt)
			r.err = errors.Join(r.err, err)
		}
	}
	stageStart := r.stageRecorder.StageStart(ctx, s)
	return stageStart
}

// attemptStages are stages' names, each led by its attempt's number ("2
// commit").
func attemptStages(stages []observedStage) []string {
	names := make([]string, len(stages))
	for i, s := range stages {
		names[i] = strconv.Itoa(s.Attempt) + " " + s.Statement()
	}
	return names
}

// numbered is attempts' stage names, each led by its attempt's number,
// from 1.
func numbered(attempts ...[]string) []string {
	var names []string
	for i, stages := range attempts {
		for _, name := range stages {
			names = append(names, strconv.Itoa(i+1)+" "+name)
		}
	}
	return names
}

// observedStage is a stage that started and ended once.
type observedStage struct {
	quarry.Stage
	quarry.StageEnd
}

// take is every stage recorded since the last take, each of which must
// have ended once, with the stage its start reported and the context its
// start returned.
func (r *stageRecorder) take(t *testing.T) []observedStage {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	assert.Zero(t, r.strays, "every end carries the context its start returned")
	out := make([]observedStage, 0, len(r.stages))
	for _, s := range r.stages {
		if !assert.Len(t, s.ends, 1, "stage %q ends once", s.Name) {
			continue
		}
		assert.Equal(t, s.Stage, s.ends[0].stage, "stage %q ends as it started", s.Name)
		out = append(out, observedStage{Stage: s.Stage, StageEnd: s.ends[0].end})
	}
	r.stages, r.strays = nil, 0
	return out
}

// stageNames are the names stages' failures would carry, in order
// (quarry.StageDescription.Statement).
func stageNames(stages []observedStage) []string {
	names := make([]string, len(stages))
	for i, s := range stages {
		names[i] = s.Statement()
	}
	return names
}

// stageNamed is the one stage of stages whose failure would be named name.
func stageNamed(t *testing.T, stages []observedStage, name string) observedStage {
	t.Helper()
	var found []observedStage
	for _, s := range stages {
		statement := s.Statement()
		if statement == name {
			found = append(found, s)
		}
	}
	require.Len(t, found, 1, "one %q stage", name)
	named := found[0]
	return named
}

// stageRows are the rows the stages named name read or changed together.
func stageRows(stages []observedStage, name string) int64 {
	var n int64
	for _, s := range stages {
		statement := s.Statement()
		if statement == name {
			n += s.Rows
		}
	}
	return n
}

func observer(t *testing.T, engine Engine) {
	runOn(t, engine, runObserver)
}

// runObserver runs the contract's requests on a provider opened with an
// observer and holds what it reports: each statement the provider runs,
// and each that begins or settles a transaction or savepoint, started and
// ended once, in the order they run, under the stage names their failures
// carry.
func runObserver(t *testing.T, b sqlBackend) {
	open := func(t *testing.T) (*quarry.Resource[quarrytest.ExecItem], *sql.DB, *stageRecorder) {
		t.Helper()
		rec := &stageRecorder{}
		r, db := openExec(t, b.with(observing(rec)))
		rec.take(t)
		return r, db, rec
	}
	// on are the stages each provider runs. The pgx providers', PostgreSQL's
	// and CockroachDB's alike (internal/pgxconn), take a connection from
	// the pool as a stage of their own (acquire), for each batch outside a
	// transaction and for each transaction; database/sql takes SQLite's
	// within a stage.
	on := func(sqlite, postgres []string) []string {
		if b.postgresFamily() {
			return postgres
		}
		return sqlite
	}
	// of holds every stage to the provider, the resource's table, op and
	// the first attempt, succeeded.
	of := func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem], stages []observedStage, table string, op quarry.Operation) {
		t.Helper()
		for _, s := range stages {
			assert.Equal(t, r.Provider().Name(), s.Provider, "stage %q", s.Name)
			assert.Equal(t, table, s.Table, "stage %q", s.Name)
			assert.Equal(t, op, s.Operation, "stage %q", s.Name)
			assert.Equal(t, 1, s.Attempt, "stage %q", s.Name)
		}
	}
	succeeded := func(t *testing.T, stages []observedStage) {
		t.Helper()
		for _, s := range stages {
			assert.NoError(t, s.Err, "stage %q", s.Name)
		}
	}
	rename := func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem], id, body string) quarry.UpdateResult[quarrytest.ExecItem] {
		t.Helper()
		p, err := r.ParseMergePatch([]byte(body))
		require.NoError(t, err)
		res, err := r.Update(t.Context(), p, quarry.ByID(id), execScope(), quarry.Increment("version"))
		require.NoError(t, err)
		return res
	}
	listing := url.Values{filter.ParamIncludeTotal: {"exact"}, filter.ParamInclude: {"tags"}, filter.ParamSort: {"id"}}

	t.Run("a list reports each statement, as its plan describes it, and the rows it read", func(t *testing.T) {
		r, _, rec := open(t)
		req, err := r.ParseList(listing)
		require.NoError(t, err)
		page, err := r.List(t.Context(), req, execScope())
		require.NoError(t, err)
		stages := rec.take(t)
		assert.Equal(t, on(
			[]string{"page", "count", "include tags"},
			[]string{"acquire", "page", "count", "acquire", "include tags"},
		), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationList)
		succeeded(t, stages)
		assert.Equal(t, int64(len(page.Items)), stageNamed(t, stages, "page").Rows)
		include := stageNamed(t, stages, "include tags")
		assert.Equal(t, quarry.StageInclude, include.Name)
		assert.Equal(t, "tags", include.Relation, "the include's relation is its own field")
		assert.Equal(t, int64(1), include.Rows, "e1's one pair")
		assert.Equal(t, int64(1), stageNamed(t, stages, "count").Rows)
		plan, err := r.BuildList(req, execScope())
		require.NoError(t, err)
		described := plan.Describe()
		assert.Equal(t, quarry.OperationList, described.Operation)
		assert.Equal(t, "exec_items", described.Table)
		// A plan describes its statements; the wait for a connection to
		// send them on is the provider's.
		statements := slices.DeleteFunc(slices.Clone(stages), func(s observedStage) bool {
			del := s.Name == quarry.StageAcquire
			return del
		})
		require.Len(t, described.Stages, len(statements))
		for i, s := range described.Stages {
			assert.Equal(t, statements[i].Name, s.Name)
			assert.Equal(t, statements[i].Relation, s.Relation)
			if s.Name != quarry.StageInclude {
				assert.Equal(t, statements[i].Params, s.Params, "stage %q binds what its plan describes", s.Name)
			}
		}
		page0 := stageNamed(t, stages, "page")
		require.NotEmpty(t, page0.Params, "the page binds its scope's tenant")
		for _, param := range page0.Params {
			assert.NotContains(t, param, "t1", "a parameter is described by its type, never its value")
		}
	})

	t.Run("a list in one snapshot reports the statements that begin and end it", func(t *testing.T) {
		r, _, rec := open(t)
		req, err := r.ParseList(listing)
		require.NoError(t, err)
		_, err = r.List(t.Context(), req, execScope(), quarry.OneSnapshot())
		require.NoError(t, err)
		stages := rec.take(t)
		assert.Equal(t, on(
			[]string{"begin", "page", "count", "include tags", "commit"},
			[]string{"acquire", "begin", "page", "count", "include tags", "commit"},
		), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationList)
		succeeded(t, stages)
	})

	t.Run("a count reports its count alone, and an existence check its key's page", func(t *testing.T) {
		r, _, rec := open(t)
		req, err := r.ParseList(listing)
		require.NoError(t, err)
		count, err := r.Count(t.Context(), req, execScope())
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: 2}, count)
		stages := rec.take(t)
		assert.Equal(t, on([]string{"count"}, []string{"acquire", "count"}), stageNames(stages), "no page, include or facets")
		of(t, r, stages, "exec_items", quarry.OperationCount)
		succeeded(t, stages)

		bounded, err := r.Count(t.Context(), req, execScope(), quarry.UpTo(1))
		require.NoError(t, err)
		assert.Equal(t, quarry.RowCount{N: 1, AtLeast: true}, bounded)
		stages = rec.take(t)
		assert.Equal(t, on([]string{"count"}, []string{"acquire", "count"}), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationCount)

		found, err := r.Exists(t.Context(), quarry.Key{"e1"}, execScope())
		require.NoError(t, err)
		assert.True(t, found)
		stages = rec.take(t)
		assert.Equal(t, on([]string{"page"}, []string{"acquire", "page"}), stageNames(stages), "no include, count or lock")
		of(t, r, stages, "exec_items", quarry.OperationExists)
		succeeded(t, stages)
		assert.Equal(t, int64(1), stageNamed(t, stages, "page").Rows, "the key's row alone")
		plan, err := r.BuildCount(req, execScope(), quarry.UpTo(1))
		require.NoError(t, err)
		described := plan.Describe()
		assert.Equal(t, quarry.OperationCount, described.Operation)
		require.Len(t, described.Stages, 1)
		assert.Equal(t, quarry.StageCount, described.Stages[0].Name)
	})

	t.Run("the list route counts a total of no rows", func(t *testing.T) {
		r, _, rec := open(t)
		routes, err := exchange.Routes(r, func(context.Context, exchange.Request) (quarry.Scope, error) {
			scope := execScope()
			return scope, nil
		})
		require.NoError(t, err)
		query := url.Values{filter.ParamPageSize: {"0"}, filter.ParamIncludeTotal: {"exact"}, "name": {"one"}}
		res := serveRoute(t, routes, "", exchange.Request{Method: http.MethodGet, Query: query})
		require.Equal(t, http.StatusOK, res.Status)
		body, err := json.Marshal(res.Body)
		require.NoError(t, err)
		assert.JSONEq(t, `{"items":[],"page_info":{"has_next_page":false,"has_prev_page":false,"total_count":1}}`, string(body))
		stages := rec.take(t)
		assert.Equal(t, on([]string{"count"}, []string{"acquire", "count"}), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationCount)
	})

	t.Run("an update reports its statements and the transaction of its own they run in", func(t *testing.T) {
		r, _, rec := open(t)
		res := rename(t, r, "e1", `{"name":"renamed","tags":["blue"]}`)
		stages := rec.take(t)
		assert.Equal(t, on(
			[]string{"begin", "owner", "relations", "relations", "commit"},
			[]string{"acquire", "begin", "owner", "relations", "relations", "commit"},
		), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationUpdate)
		succeeded(t, stages)
		assert.Equal(t, int64(1), stageNamed(t, stages, "owner").Rows, "the one row written")
		assert.Equal(t, res.RelationRows, stageRows(stages, "relations"), "the pairs changed")
	})

	t.Run("an update batch reports its targets' read and its writes", func(t *testing.T) {
		r, _, rec := open(t)
		var rows []quarry.RowUpdate
		for _, id := range []string{"e1", "e2"} {
			p, err := r.ParseMergePatch([]byte(`{"name":"batched"}`))
			require.NoError(t, err)
			rows = append(rows, quarry.RowUpdate{Key: quarry.Key{id}, Patch: p})
		}
		_, err := r.UpdateBatch(t.Context(), rows, execScope())
		require.NoError(t, err)
		stages := rec.take(t)
		assert.Equal(t, on(
			[]string{"begin", "current", "owner", "commit"},
			[]string{"acquire", "begin", "current", "owner", "commit"},
		), stageNames(stages))
		of(t, r, stages, "exec_items", quarry.OperationUpdateBatch)
		succeeded(t, stages)
		assert.Equal(t, int64(2), stageNamed(t, stages, "current").Rows)
		assert.Equal(t, int64(2), stageNamed(t, stages, "owner").Rows)
	})

	// A transaction of the provider's own that the database aborts to keep
	// transactions serializable (quarry.ErrSerialization) runs again from its
	// acquire, each attempt's stages under its number: a one-snapshot list
	// after a failure at any statement or at its COMMIT, since its reads
	// hold only once it commits, and an update alike. After one aborted
	// attempt the next commits: the list returns that attempt's page alone,
	// as a plain list reads it, and the update writes once. With every
	// attempt aborted, the request fails with quarry.ErrSerialization once
	// its attempts run out, each having ended at its own failure.
	t.Run("a transaction the database aborts runs again, each attempt's stages under its number", func(t *testing.T) {
		if b.engine != Cockroach {
			t.Skip("CockroachDB's sessions inject the aborts at a read and at COMMIT; quarrypgx's retries are held by its retry_integration_test.go")
		}
		listed := []string{"acquire", "begin", "page", "count", "include tags", "commit"}
		updated := []string{"acquire", "begin", "owner", "commit"}
		for _, inj := range []struct {
			name, setting string
			// list and update are an aborted attempt's stages, and failed
			// the one the injected 40001 ends.
			list, update         []string
			listFailed, upFailed string
		}{
			{
				name: "at a statement", setting: "inject_retry_errors_enabled",
				list: []string{"acquire", "begin", "page", "count", "rollback"}, listFailed: "page",
				update: []string{"acquire", "begin", "owner", "rollback"}, upFailed: "owner",
			},
			{
				name: "at the commit", setting: "inject_retry_errors_on_commit_enabled",
				list: listed, listFailed: "commit",
				update: updated, upFailed: "commit",
			},
		} {
			// between renames e1 and tags it blue, committed between the
			// aborted attempt and the next, so a page that kept the aborted
			// attempt's rows would show e1 as it was.
			between := []string{
				`UPDATE exec_items SET name = 'between' WHERE id = 'e1'`,
				`INSERT INTO exec_tags VALUES ('e1','blue','t1')`,
			}
			open := func(t *testing.T, failing int) (*quarry.Resource[quarrytest.ExecItem], *retryInjector) {
				t.Helper()
				obs := &retryInjector{setting: inj.setting, between: between}
				injected := b.with(observing(obs), sessionParams(Cockroach, map[string]string{inj.setting: "true"}),
					func(opened *sqlBackend) { opened.variant.MaxConns = 1 })
				r, db := openExec(t, injected)
				obs.arm(t, db, failing)
				return r, obs
			}
			// aborted are the stages of stages that ended with the injected
			// failure.
			aborted := func(t *testing.T, stages []observedStage) []string {
				t.Helper()
				var failed []string
				for i, s := range stages {
					if s.Err == nil || errors.Is(s.Err, quarry.ErrStageNotRun) {
						continue
					}
					require.ErrorIs(t, s.Err, quarry.ErrSerialization, "stage %s", attemptStages(stages)[i])
					failed = append(failed, attemptStages(stages)[i])
				}
				return failed
			}
			t.Run(inj.name+", a one-snapshot list commits at its second attempt", func(t *testing.T) {
				r, obs := open(t, 1)
				req, err := r.ParseList(listing)
				require.NoError(t, err)
				page, err := r.List(t.Context(), req, execScope(), quarry.OneSnapshot())
				require.NoError(t, err)
				require.NoError(t, obs.err)
				stages := obs.take(t)
				assert.Equal(t, numbered(inj.list, listed), attemptStages(stages))
				assert.Equal(t, []string{"1 " + inj.listFailed}, aborted(t, stages))
				assert.Equal(t, listPage(t, r, req, execScope()), page, "the committed attempt's page alone, as a plain list reads it")
				require.NotEmpty(t, page.Items)
				assert.Equal(t, "between", page.Items[0].Name, "e1 as the committed attempt read it")
				assert.Equal(t, map[string][]string{"e1": {"blue", "red"}}, page.Relations["tags"])
			})
			t.Run(inj.name+", an update commits at its second attempt", func(t *testing.T) {
				r, obs := open(t, 1)
				res := rename(t, r, "e1", `{"name":"renamed"}`)
				require.NoError(t, obs.err)
				stages := obs.take(t)
				assert.Equal(t, numbered(inj.update, updated), attemptStages(stages))
				assert.Equal(t, []string{"1 " + inj.upFailed}, aborted(t, stages))
				require.Len(t, res.Changed, 1)
				assert.Equal(t, int64(2), res.Changed[0].Version, "written once")
			})
			t.Run(inj.name+", a request whose every attempt is aborted fails once its attempts run out", func(t *testing.T) {
				r, obs := open(t, 0)
				req, err := r.ParseList(listing)
				require.NoError(t, err)
				_, err = r.List(t.Context(), req, execScope(), quarry.OneSnapshot())
				require.ErrorIs(t, err, quarry.ErrSerialization)
				listStages := obs.take(t)
				p, err := r.ParseMergePatch([]byte(`{"name":"renamed"}`))
				require.NoError(t, err)
				_, err = r.Update(t.Context(), p, quarry.ByID("e1"), execScope(), quarry.Increment("version"))
				require.ErrorIs(t, err, quarry.ErrSerialization)
				updateStages := obs.take(t)
				for _, tc := range []struct {
					stages []observedStage
					each   []string
					failed string
				}{
					{listStages, inj.list, inj.listFailed},
					{updateStages, inj.update, inj.upFailed},
				} {
					n := len(tc.stages) / len(tc.each)
					require.GreaterOrEqual(t, n, 2, "the request runs again: %v", attemptStages(tc.stages))
					var each [][]string
					var failed []string
					for i := range n {
						each = append(each, tc.each)
						failed = append(failed, strconv.Itoa(i+1)+" "+tc.failed)
					}
					assert.Equal(t, numbered(each...), attemptStages(tc.stages))
					assert.Equal(t, failed, aborted(t, tc.stages), "each attempt ends at its own failure")
				}
				e1 := listPage(t, r, req, execScope()).Items[0]
				assert.Equal(t, "one", e1.Name, "no attempt wrote")
				assert.Equal(t, int64(1), e1.Version)
			})
		}
	})

	t.Run("a transaction the provider began reports its own begin and settle, and each update's savepoint", func(t *testing.T) {
		for _, settle := range []string{"commit", "rollback"} {
			t.Run(settle, func(t *testing.T) {
				r, _, rec := open(t)
				tx, err := r.Provider().Begin(t.Context())
				require.NoError(t, err)
				scoped, err := r.In(tx)
				require.NoError(t, err)
				rename(t, scoped, "e1", `{"name":"renamed"}`)
				if settle == "commit" {
					require.NoError(t, tx.Commit(t.Context()))
				} else {
					require.NoError(t, tx.Rollback(t.Context()))
				}
				require.NoError(t, tx.Rollback(t.Context()), "a rollback of a settled transaction does nothing")
				stages := rec.take(t)
				require.Equal(t, on(
					[]string{"begin", "savepoint", "owner", "release savepoint", settle},
					[]string{"acquire", "begin", "savepoint", "owner", "release savepoint", settle},
				), stageNames(stages))
				began := 1
				if b.postgresFamily() {
					began = 2
				}
				of(t, r, slices.Concat(stages[:began], stages[len(stages)-1:]), "", quarry.OperationTransaction)
				of(t, r, stages[began:len(stages)-1], "exec_items", quarry.OperationUpdate)
				succeeded(t, stages)
			})
		}
	})

	t.Run("a failed stage reports its failure, and the savepoint's undo follows", func(t *testing.T) {
		r, db, rec := open(t)
		failing := execFailureOf(t, b, r, db)
		tx, err := r.Provider().Begin(t.Context())
		require.NoError(t, err)
		defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
		rec.take(t)
		err = failing.run(t, tx)
		require.Error(t, err)
		stages := rec.take(t)
		require.NotEmpty(t, stages)
		var failed []observedStage
		for _, s := range stages {
			if s.Err != nil {
				failed = append(failed, s)
			}
		}
		require.Len(t, failed, 1, "one stage failed: %v", stageNames(stages))
		assert.Equal(t, failing.statement, failed[0].Statement())
		require.ErrorIs(t, err, failed[0].Err, "the stage's failure is the update's")
		_, named := errors.AsType[*quarry.StatementError](failed[0].Err)
		assert.False(t, named, "a stage ends with the cause, which the update's error names: %v", failed[0].Err)
		assert.Equal(t, quarry.StageRollbackToSavepoint, stages[len(stages)-1].Name)
	})

	t.Run("a failure in a batch ends the statements sent after it as not run", func(t *testing.T) {
		r, db, rec := open(t)
		missing := quarry.MustNew[execMissing](r.Provider(), "exec_missing", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
		req, err := missing.ParseList(url.Values{filter.ParamIncludeTotal: {"exact"}})
		require.NoError(t, err)
		droppedAfterCheck(t, b, r.Provider(), db)
		rec.take(t)
		_, err = missing.List(t.Context(), req, execScope())
		require.Error(t, err)
		stages := rec.take(t)
		// PostgreSQL's statements go in one batch; SQLite's one at a time,
		// so the count never starts.
		require.Equal(t, on([]string{"page"}, []string{"acquire", "page", "count"}), stageNames(stages))
		page := stageNamed(t, stages, "page")
		require.Error(t, page.Err)
		require.ErrorIs(t, err, page.Err)
		_, named := errors.AsType[*quarry.StatementError](page.Err)
		assert.False(t, named, "a stage ends with the cause, which the request's error names: %v", page.Err)
		if b.postgresFamily() {
			assert.ErrorIs(t, stageNamed(t, stages, "count").Err, quarry.ErrStageNotRun)
		}
	})

	// A panic as a row is read ends the stage it ran in as panicked and
	// every later stage of its batch as not run: each stage the request
	// started ends once, and the transaction the request began is rolled
	// back.
	panicking := []struct {
		name string
		run  func(t *testing.T, panics *quarry.Resource[execPanicItem])
		want []string
		// panicked is the stage the panic ran in.
		panicked string
	}{
		{
			name: "a list with its total",
			run: func(t *testing.T, panics *quarry.Resource[execPanicItem]) {
				req, err := panics.ParseList(url.Values{filter.ParamIncludeTotal: {"exact"}})
				require.NoError(t, err)
				_, _ = panics.List(t.Context(), req, quarry.Scope{})
			},
			want:     on([]string{"page"}, []string{"acquire", "page", "count"}),
			panicked: "page",
		},
		{
			name: "a list in one snapshot",
			run: func(t *testing.T, panics *quarry.Resource[execPanicItem]) {
				req, err := panics.ParseList(url.Values{filter.ParamIncludeTotal: {"exact"}})
				require.NoError(t, err)
				_, _ = panics.List(t.Context(), req, quarry.Scope{}, quarry.OneSnapshot())
			},
			// PostgreSQL's one batch holds the snapshot's COMMIT, which the
			// server runs as the rest of the batch is read off the
			// connection, so the transaction needs no rollback.
			want: on(
				[]string{"begin", "page", "rollback"},
				[]string{"acquire", "begin", "page", "count", "commit"},
			),
			panicked: "page",
		},
		{
			name: "an update",
			run: func(t *testing.T, panics *quarry.Resource[execPanicItem]) {
				renaming, err := panics.ParseMergePatch([]byte(`{"name":"renamed"}`))
				require.NoError(t, err)
				_, _ = panics.Update(t.Context(), renaming, quarry.ByID("p1"), quarry.Scope{})
			},
			want:     on([]string{"begin", "owner", "rollback"}, []string{"acquire", "begin", "owner", "rollback"}),
			panicked: "owner",
		},
		{
			name: "an update that skips unchanged rows",
			run: func(t *testing.T, panics *quarry.Resource[execPanicItem]) {
				renaming, err := panics.ParseMergePatch([]byte(`{"name":"renamed"}`))
				require.NoError(t, err)
				_, _ = panics.Update(t.Context(), renaming, quarry.ByID("p1"), quarry.Scope{}, quarry.SkipUnchanged())
			},
			// Current is sent alone, its rows' keys binding Owner, so the
			// panic ends the update before Owner starts.
			want: on(
				[]string{"begin", "current", "rollback"},
				[]string{"acquire", "begin", "current", "rollback"},
			),
			panicked: on([]string{"current"}, []string{"current"})[0],
		},
	}
	for _, tc := range panicking {
		t.Run("a panic in "+tc.name+" ends the stage it ran in as panicked and the later ones as not run", func(t *testing.T) {
			r, db, rec := open(t)
			panics := execPanics(r.Provider())
			b.load(t, db, execPanicTable(), [][]any{execPanicRow()})
			require.NoError(t, r.Provider().Check(t.Context()))
			rec.take(t)
			assert.PanicsWithValue(t, execPanicked, func() { tc.run(t, panics) })
			stages := rec.take(t)
			require.Equal(t, tc.want, stageNames(stages))
			after := false
			for _, s := range stages {
				switch {
				case s.Statement() == tc.panicked:
					require.ErrorIs(t, s.Err, quarry.ErrStagePanicked, "stage %q", s.Name)
					after = true
				case s.Name == quarry.StageRollback:
					require.NoError(t, s.Err, "the rollback that follows")
				case after:
					require.ErrorIs(t, s.Err, quarry.ErrStageNotRun, "stage %q of the batch after the panic", s.Name)
				default:
					require.NoError(t, s.Err, "stage %q before the panic", s.Name)
				}
			}
		})
	}

	t.Run("an observer that panics leaves nothing held, so the next request proceeds", func(t *testing.T) {
		requests := []struct {
			name string
			run  func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem])
		}{
			{"a list", func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem]) {
				req, err := r.ParseList(listing)
				require.NoError(t, err)
				_, err = r.List(t.Context(), req, execScope())
				require.NoError(t, err)
			}},
			{"a list in one snapshot", func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem]) {
				req, err := r.ParseList(listing)
				require.NoError(t, err)
				_, err = r.List(t.Context(), req, execScope(), quarry.OneSnapshot())
				require.NoError(t, err)
			}},
			{"an update", func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem]) {
				rename(t, r, "e1", `{"name":"renamed","tags":["blue"]}`)
			}},
			{"a transaction", func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem]) {
				tx, err := r.Provider().Begin(t.Context())
				require.NoError(t, err)
				defer func() { _ = tx.Rollback(t.Context()) }()
				scoped, err := r.In(tx)
				require.NoError(t, err)
				rename(t, scoped, "e1", `{"name":"renamed"}`)
				require.NoError(t, tx.Commit(t.Context()))
			}},
		}
		for _, req := range requests {
			// The stages the request runs, counted on a database of their
			// own; the observer panics at each in turn.
			counter := &stageRecorder{}
			counted, _ := openExec(t, b.with(observing(counter)))
			counter.take(t)
			req.run(t, counted)
			stages := len(counter.take(t))
			for _, ending := range []bool{false, true} {
				phase := "starts"
				if ending {
					phase = "ends"
				}
				for at := range stages {
					t.Run(fmt.Sprintf("%s, as stage %d %s", req.name, at, phase), func(t *testing.T) {
						obs := &panickingObserver{at: at, ending: ending}
						r, _ := openExec(t, b.with(observing(obs), oneConnection()))
						obs.arm(t)
						recovered := func() (v any) {
							defer func() { v = recover() }()
							req.run(t, r)
							return nil
						}()
						require.True(t, obs.hasFired(), "the observer panics at stage %d of the request's %d", at, stages)
						require.Equal(t, observerPanicked, recovered, "the observer's panic goes on to the caller")
						obs.take(t)
						// Bounded: a connection the request kept would hold
						// the pool's only one, a write it left open the
						// writer or SQLite's write lock, so the update would
						// wait for it.
						ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
						defer cancel()
						p, err := r.ParseMergePatch([]byte(`{"name":"next"}`))
						require.NoError(t, err)
						_, err = r.Update(ctx, p, quarry.ByID("e2"), execScope())
						require.NoError(t, err, "the next request proceeds")
					})
				}
			}
		}
	})

	t.Run("a write in a transaction whose observer panics, the panic recovered and the transaction committed, is kept once its savepoint is released and not before", func(t *testing.T) {
		write := func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem], tx *quarry.Tx) {
			scoped, err := r.In(tx)
			require.NoError(t, err)
			rename(t, scoped, "e1", `{"name":"renamed"}`)
		}
		// The stages the write runs in a transaction, counted on a database
		// of their own; the observer panics at each in turn.
		counter := &stageRecorder{}
		counted, _ := openExec(t, b.with(observing(counter)))
		tx, err := counted.Provider().Begin(t.Context())
		require.NoError(t, err)
		counter.take(t)
		write(t, counted, tx)
		stages := counter.take(t)
		require.NoError(t, tx.Rollback(t.Context()))
		for _, ending := range []bool{false, true} {
			phase := "starts"
			if ending {
				phase = "ends"
			}
			for at, stage := range stages {
				t.Run(fmt.Sprintf("as stage %d (%s) %s", at, stage.Name, phase), func(t *testing.T) {
					obs := &panickingObserver{at: at, ending: ending}
					r, _ := openExec(t, b.with(observing(obs), oneConnection()))
					before, err := r.Get(t.Context(), nil, quarry.Key{"e1"}, execScope())
					require.NoError(t, err)
					tx, err := r.Provider().Begin(t.Context())
					require.NoError(t, err)
					defer func() { _ = tx.Rollback(t.Context()) }()
					obs.arm(t)
					recovered := func() (v any) {
						defer func() { v = recover() }()
						write(t, r, tx)
						return nil
					}()
					require.Equal(t, observerPanicked, recovered, "the observer's panic goes on to the caller")
					require.NoError(t, tx.Commit(t.Context()), "the transaction stays usable")
					after, err := r.Get(t.Context(), nil, quarry.Key{"e1"}, execScope())
					require.NoError(t, err)
					released := stage.Name == quarry.StageReleaseSavepoint && ending
					if released {
						assert.Equal(t, "renamed", after.Item.Name, "the savepoint was released: the write is the transaction's")
						return
					}
					assert.Equal(t, before.Item, after.Item, "the savepoint was rolled back to: the commit keeps nothing of the write")
				})
			}
		}
	})

	t.Run("a stage's parameters never carry the values it binds", func(t *testing.T) {
		r, _, rec := open(t)
		rename(t, r, "e2", `{"name":"a secret name","tags":["blue"]}`)
		for _, s := range rec.take(t) {
			for _, param := range s.Params {
				for _, value := range []string{"e2", "t1", "secret", "blue"} {
					assert.NotContains(t, param, value, "stage %q parameter %q", s.Name, param)
				}
			}
		}
	})
}
