//go:build unit

package quarrysql

import (
	"context"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// stageKey holds, in the context an indexingObserver's StageStart returns,
// the stage's index in the order the stages started.
type stageKey struct{}

// indexingObserver marks the context each stage runs under with the
// stage's index, and keeps the stages' names in the order they started.
type indexingObserver struct {
	mu     sync.Mutex
	stages []quarry.StageName
}

func (o *indexingObserver) StageStart(ctx context.Context, s quarry.Stage) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stages = append(o.stages, s.Name)
	stageStart := context.WithValue(ctx, stageKey{}, len(o.stages)-1)
	return stageStart
}

func (o *indexingObserver) StageEnd(context.Context, quarry.Stage, quarry.StageEnd) {}

// started is the stages started since the last call.
func (o *indexingObserver) started() []quarry.StageName {
	o.mu.Lock()
	defer o.mu.Unlock()
	stages := o.stages
	o.stages = nil
	return stages
}

// Each statement SQLite runs for a stage runs under the context the
// observer's StageStart returned for it, so a span the observer starts
// there is the parent of whatever the driver traces.
func TestObserver_EachStatementRunsUnderItsStagesContext(t *testing.T) {
	obs := &indexingObserver{}
	items, _ := taggedItems(t, Observer(obs))
	obs.started()

	var mu sync.Mutex
	var ran []int
	ctx := dbtest.OnStatement(t.Context(), func(ctx context.Context, query string) {
		mu.Lock()
		defer mu.Unlock()
		i, ok := ctx.Value(stageKey{}).(int)
		if !assert.True(t, ok, "%q runs under a stage's context", query) {
			return
		}
		ran = append(ran, i)
	})
	taken := func() []int {
		mu.Lock()
		defer mu.Unlock()
		stages := slices.Compact(ran)
		ran = nil
		return stages
	}

	p, err := items.ParseMergePatch([]byte(`{"name":"renamed","tags":["red"]}`))
	require.NoError(t, err)
	_, err = items.Update(ctx, p, quarry.ByID("a"), quarry.Scope{})
	require.NoError(t, err)
	update := obs.started()
	assert.Equal(t, []quarry.StageName{quarry.StageCatalog, quarry.StageConstraints, quarry.StageBegin, quarry.StageOwner, quarry.StageRelations, quarry.StageRelations, quarry.StageCommit}, update, "the first request checks its resource first")
	assert.Equal(t, []int{0, 1, 2, 3, 4, 5, 6}, taken(), "each stage's statements, in the order the stages ran")

	req, err := items.ParseList(url.Values{filter.ParamIncludeTotal: {"exact"}})
	require.NoError(t, err)
	_, err = items.List(ctx, req, quarry.Scope{}, quarry.OneSnapshot())
	require.NoError(t, err)
	assert.Equal(t, []quarry.StageName{quarry.StageBegin, quarry.StagePage, quarry.StageCount, quarry.StageCommit}, obs.started())
	assert.Equal(t, []int{0, 1, 2, 3}, taken())
}
