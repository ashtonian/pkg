//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/parsetest"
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
	parse.Stage
	ends []recordedEnd
}

type recordedEnd struct {
	stage parse.Stage
	end   parse.StageEnd
}

// recordedKey holds, in the context a stage's start returned, the stage's
// index in the recorder.
type recordedKey struct{}

func (r *stageRecorder) StageStart(ctx context.Context, s parse.Stage) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stages = append(r.stages, recordedStage{Stage: s})
	return context.WithValue(ctx, recordedKey{}, len(r.stages)-1)
}

func (r *stageRecorder) StageEnd(ctx context.Context, s parse.Stage, end parse.StageEnd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := ctx.Value(recordedKey{}).(int)
	if !ok || i >= len(r.stages) {
		r.strays++
		return
	}
	r.stages[i].ends = append(r.stages[i].ends, recordedEnd{stage: s, end: end})
}

// observedStage is a stage that started and ended once.
type observedStage struct {
	parse.Stage
	parse.StageEnd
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
// (parse.StageDescription.Statement).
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
		if s.Statement() == name {
			found = append(found, s)
		}
	}
	require.Len(t, found, 1, "one %q stage", name)
	return found[0]
}

// stageRows are the rows the stages named name read or changed together.
func stageRows(stages []observedStage, name string) int64 {
	var n int64
	for _, s := range stages {
		if s.Statement() == name {
			n += s.Rows
		}
	}
	return n
}

func observer(t *testing.T, engine Engine) {
	runOn(t, engine, runObserver)
}

// runObserver runs the contract's requests on a provider opened with an
// observer and holds what it reports: each statement a SQL provider runs,
// or each part of a request the memory provider does, and each that
// begins or settles a transaction or savepoint, started and ended once,
// in the order they run, under the stage names their failures carry.
func runObserver(t *testing.T, b sqlBackend) {
	open := func(t *testing.T) (*parse.Resource[parsetest.ExecItem], *sql.DB, *stageRecorder) {
		t.Helper()
		rec := &stageRecorder{}
		r, db := openExec(t, b.with(observing(rec)))
		rec.take(t)
		return r, db, rec
	}
	// on are the stages SQL providers and the memory provider run.
	on := func(sql, memory []string) []string {
		if b.engine == Memory {
			return memory
		}
		return sql
	}
	// of holds every stage to the provider, the resource's table, op and
	// the first attempt, succeeded.
	of := func(t *testing.T, r *parse.Resource[parsetest.ExecItem], stages []observedStage, table string, op parse.Operation) {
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
	rename := func(t *testing.T, r *parse.Resource[parsetest.ExecItem], id, body string) parse.UpdateResult[parsetest.ExecItem] {
		t.Helper()
		p, err := r.ParseMergePatch([]byte(body))
		require.NoError(t, err)
		res, err := r.Update(t.Context(), p, parse.ByID(id), execScope(), parse.Increment("version"))
		require.NoError(t, err)
		return res
	}
	listing := url.Values{filter.ParamIncludeTotal: {"true"}, filter.ParamInclude: {"tags"}, filter.ParamSort: {"id"}}

	t.Run("a list reports each statement, as its plan describes it, and the rows it read", func(t *testing.T) {
		r, _, rec := open(t)
		req, err := r.ParseList(listing)
		require.NoError(t, err)
		page := listPage(t, r, req, execScope())
		stages := rec.take(t)
		// The memory provider counts in the page's one pass.
		assert.Equal(t, on([]string{"page", "count", "include tags"}, []string{"page", "include tags"}), stageNames(stages))
		of(t, r, stages, "exec_items", parse.OperationList)
		succeeded(t, stages)
		assert.Equal(t, int64(len(page.Items)), stageNamed(t, stages, "page").Rows)
		include := stageNamed(t, stages, "include tags")
		assert.Equal(t, parse.StageInclude, include.Name)
		assert.Equal(t, "tags", include.Relation, "the include's relation is its own field")
		assert.Equal(t, int64(1), include.Rows, "e1's one pair")
		if b.engine == Memory {
			return
		}
		assert.Equal(t, int64(1), stageNamed(t, stages, "count").Rows)
		plan, err := r.BuildList(req, execScope())
		require.NoError(t, err)
		described := plan.Describe()
		assert.Equal(t, parse.OperationList, described.Operation)
		assert.Equal(t, "exec_items", described.Resource)
		require.Len(t, described.Stages, len(stages))
		for i, s := range described.Stages {
			assert.Equal(t, stages[i].Name, s.Name)
			assert.Equal(t, stages[i].Relation, s.Relation)
			if s.Name != parse.StageInclude {
				assert.Equal(t, stages[i].Params, s.Params, "stage %q binds what its plan describes", s.Name)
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
		_, err = r.List(t.Context(), req, execScope(), parse.OneSnapshot())
		require.NoError(t, err)
		stages := rec.take(t)
		// The memory provider reads every part from one snapshot it holds
		// without a transaction.
		assert.Equal(t, on([]string{"begin", "page", "count", "include tags", "commit"}, []string{"page", "include tags"}), stageNames(stages))
		of(t, r, stages, "exec_items", parse.OperationList)
		succeeded(t, stages)
	})

	t.Run("an update reports its statements and the transaction of its own they run in", func(t *testing.T) {
		r, _, rec := open(t)
		res := rename(t, r, "e1", `{"name":"renamed","tags":["blue"]}`)
		stages := rec.take(t)
		assert.Equal(t, on([]string{"begin", "owner", "relations", "relations", "commit"}, []string{"begin", "owner", "relations", "commit"}), stageNames(stages))
		of(t, r, stages, "exec_items", parse.OperationUpdate)
		succeeded(t, stages)
		assert.Equal(t, int64(1), stageNamed(t, stages, "owner").Rows, "the one row written")
		assert.Equal(t, res.RelationRows, stageRows(stages, "relations"), "the pairs changed")
	})

	t.Run("an update batch reports its targets' read and its writes", func(t *testing.T) {
		r, _, rec := open(t)
		var rows []parse.RowUpdate
		for _, id := range []string{"e1", "e2"} {
			p, err := r.ParseMergePatch([]byte(`{"name":"batched"}`))
			require.NoError(t, err)
			rows = append(rows, parse.RowUpdate{Key: parse.Key{id}, Patch: p})
		}
		_, err := r.UpdateBatch(t.Context(), rows, execScope(), parse.UpdateBatchLimits{})
		require.NoError(t, err)
		stages := rec.take(t)
		assert.Equal(t, []string{"begin", "current", "owner", "commit"}, stageNames(stages))
		of(t, r, stages, "exec_items", parse.OperationUpdateBatch)
		succeeded(t, stages)
		assert.Equal(t, int64(2), stageNamed(t, stages, "current").Rows)
		assert.Equal(t, int64(2), stageNamed(t, stages, "owner").Rows)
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
				// The memory provider's savepoint is a copy, which needs no
				// release.
				require.Equal(t, on([]string{"begin", "savepoint", "owner", "release savepoint", settle}, []string{"begin", "savepoint", "owner", settle}), stageNames(stages))
				of(t, r, []observedStage{stages[0], stages[len(stages)-1]}, "", parse.OperationTransaction)
				of(t, r, stages[1:len(stages)-1], "exec_items", parse.OperationUpdate)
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
		assert.Equal(t, parse.StageRollbackToSavepoint, stages[len(stages)-1].Name)
	})

	t.Run("a failure in a batch ends the statements sent after it as not run", func(t *testing.T) {
		b.sqlOnly(t, "lists a table no fixture created")
		r, _, rec := open(t)
		missing := parse.MustResource[execMissing](r.Provider(), "exec_missing", parse.TenantColumn("tenant_id"), parse.DeletedColumn("deleted_at"))
		req, err := missing.ParseList(url.Values{filter.ParamIncludeTotal: {"true"}})
		require.NoError(t, err)
		_, err = missing.List(t.Context(), req, execScope())
		require.Error(t, err)
		stages := rec.take(t)
		// PostgreSQL's statements go in one batch; SQLite's one at a time,
		// so the count never starts.
		want := []string{"page"}
		if b.engine == Postgres {
			want = []string{"page", "count"}
		}
		require.Equal(t, want, stageNames(stages))
		require.Error(t, stages[0].Err)
		require.ErrorIs(t, err, stages[0].Err)
		if b.engine == Postgres {
			assert.ErrorIs(t, stages[1].Err, parse.ErrStageNotRun)
		}
	})

	t.Run("a panic ends the stage it ran in as panicked, and the rollback follows", func(t *testing.T) {
		r, db, rec := open(t)
		panics := execPanics(r.Provider())
		b.load(t, db, execPanicTable(), [][]any{execPanicRow()})
		renaming, err := panics.ParseMergePatch([]byte(`{"name":"renamed"}`))
		require.NoError(t, err)
		assert.PanicsWithValue(t, execPanicked, func() { _, _ = panics.Update(t.Context(), renaming, parse.ByID("p1"), parse.Scope{}) })
		stages := rec.take(t)
		assert.Equal(t, []string{"begin", "owner", "rollback"}, stageNames(stages))
		require.ErrorIs(t, stageNamed(t, stages, "owner").Err, parse.ErrStagePanicked)
		assert.NoError(t, stageNamed(t, stages, "rollback").Err)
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
