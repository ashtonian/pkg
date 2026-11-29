//go:build unit

package parsesql

import (
	"context"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/dbtest"
)

// stageKey holds, in the context an indexingObserver's StageStart returns,
// the stage's index in the order the stages started.
type stageKey struct{}

// indexingObserver marks the context each stage runs under with the
// stage's index, and keeps the stages' names in the order they started.
type indexingObserver struct {
	mu     sync.Mutex
	stages []parse.StageName
}

func (o *indexingObserver) StageStart(ctx context.Context, s parse.Stage) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stages = append(o.stages, s.Name)
	stageStart := context.WithValue(ctx, stageKey{}, len(o.stages)-1)
	return stageStart
}

func (o *indexingObserver) StageEnd(context.Context, parse.Stage, parse.StageEnd) {}

// started is the stages started since the last call.
func (o *indexingObserver) started() []parse.StageName {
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
	_, err = items.Update(ctx, p, parse.ByID("a"), parse.Scope{})
	require.NoError(t, err)
	update := obs.started()
	assert.Equal(t, []parse.StageName{parse.StageBegin, parse.StageOwner, parse.StageRelations, parse.StageRelations, parse.StageCommit}, update)
	assert.Equal(t, []int{0, 1, 2, 3, 4}, taken(), "each stage's statements, in the order the stages ran")

	req, err := items.ParseList(url.Values{filter.ParamIncludeTotal: {"true"}})
	require.NoError(t, err)
	_, err = items.List(ctx, req, parse.Scope{}, parse.OneSnapshot())
	require.NoError(t, err)
	assert.Equal(t, []parse.StageName{parse.StageBegin, parse.StagePage, parse.StageCount, parse.StageCommit}, obs.started())
	assert.Equal(t, []int{0, 1, 2, 3}, taken())
}
