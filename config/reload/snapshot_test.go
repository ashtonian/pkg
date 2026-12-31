package reload

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// The config, its generation and its stats are published together: a failed
// reload records a failure against the config still live, and a success
// moves all three at once.
func TestSnapshot_ConfigGenerationAndStatsMoveTogether(t *testing.T) {
	path := configtest.WriteYAML(t, "name: one\n")
	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)

	initial := r.Snapshot()
	assert.Equal(t, uint64(1), initial.Generation)
	assert.Same(t, r.Config(), initial.Config)
	assert.Zero(t, initial.Stats.Attempts)

	require.NoError(t, os.WriteFile(path, []byte("port: 1\n"), 0o644))
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation)
	failed := r.Snapshot()
	assert.Equal(t, uint64(1), failed.Generation, "a failed reload publishes no config")
	assert.Same(t, initial.Config, failed.Config)
	assert.Equal(t, uint64(1), failed.Stats.Failures)
	require.NotNil(t, failed.Stats.LastError)
	assert.Equal(t, config.KindValidation, failed.Stats.LastError.Kind)

	require.NoError(t, os.WriteFile(path, []byte("name: two\n"), 0o644))
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, r.Snapshot(), res.Snapshot)
	assert.Equal(t, uint64(2), res.Snapshot.Generation)
	assert.Equal(t, "two", res.Snapshot.Config.Name)
	assert.Nil(t, res.Snapshot.Stats.LastError)
	assert.Equal(t, uint64(2), res.Snapshot.Stats.Attempts)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "name", res.Changes[0].Key)
	assert.Equal(t, "one", res.Changes[0].Old.Text)
	assert.Equal(t, "two", res.Changes[0].New.Text)
}

// A reload whose sources did not change publishes a new generation with an
// empty, not nil, change list, so it encodes as [].
func TestReload_UnchangedSourcesReportNoChanges(t *testing.T) {
	loader := config.NewLoader[configtest.ListenConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, res.Changes)
	assert.Empty(t, res.Changes)
	b, err := json.Marshal(res)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"changes":[]`)
}

func TestReloadStats_JSON(t *testing.T) {
	b, err := json.Marshal(Stats{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"attempts":0,"successes":0,"failures":0}`, string(b), "unset times and errors are omitted")

	path := configtest.WriteYAML(t, "name: one\n")
	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("port: 1\n"), 0o644))
	_, err = r.Reload(t.Context())
	require.Error(t, err)

	b, err = json.Marshal(r.Snapshot())
	require.NoError(t, err)
	var got struct {
		Generation uint64 `json:"generation"`
		Stats      struct {
			Failures    uint64            `json:"failures"`
			LastTrigger string            `json:"last_trigger"`
			LastFailure string            `json:"last_failure"`
			LastSuccess *string           `json:"last_success"`
			LastError   map[string]string `json:"last_error"`
		} `json:"stats"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	assert.Equal(t, uint64(1), got.Generation)
	assert.Equal(t, uint64(1), got.Stats.Failures)
	assert.Equal(t, TriggerManual, got.Stats.LastTrigger)
	assert.NotEmpty(t, got.Stats.LastFailure)
	assert.Nil(t, got.Stats.LastSuccess)
	assert.Equal(t, config.KindValidation, got.Stats.LastError["kind"])
	assert.NotEmpty(t, got.Stats.LastError["message"])
	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &top))
	assert.ElementsMatch(t, []string{"generation", "stats"}, slices.Collect(maps.Keys(top)), "the config itself is not encoded")
}

// What Stats and Snapshot return is the caller's own: changing it changes no
// other reader's view.
func TestReloadStats_ReturnsCopies(t *testing.T) {
	path := configtest.WriteYAML(t, "name: one\n")
	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("port: 1\n"), 0o644))
	_, err = r.Reload(t.Context())
	require.Error(t, err)

	r.Stats().LastError.Message = "changed"
	r.Snapshot().Stats.LastError.Kind = "changed"
	s := r.Stats()
	assert.Equal(t, config.KindValidation, s.LastError.Kind)
	assert.NotEqual(t, "changed", s.LastError.Message)
}

// A success callback receives the trigger, both configs and the same result
// Reload returns.
func TestWithOnReloadSuccess_Event(t *testing.T) {
	path := configtest.WriteYAML(t, "name: one\n")
	var got []Event[validatedCfg]
	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(ctx context.Context, ev Event[validatedCfg]) {
		require.NoError(t, ctx.Err())
		got = append(got, ev)
	}))
	require.NoError(t, err)
	before := r.Config()

	require.NoError(t, os.WriteFile(path, []byte("name: two\n"), 0o644))
	res, err := r.Reload(t.Context())
	require.NoError(t, err)

	require.Len(t, got, 1)
	ev := got[0]
	assert.Equal(t, TriggerManual, ev.Trigger)
	assert.Same(t, before, ev.Old)
	assert.Same(t, r.Config(), ev.New)
	assert.Equal(t, *res, ev.Result)
}

// Each callback gets its own copy of the changes: one that rewrites them
// changes neither the next callback's view nor Reload's result.
func TestWithOnReloadSuccess_CallbacksGetTheirOwnChanges(t *testing.T) {
	path := configtest.WriteYAML(t, "name: one\n")
	var second []config.Change
	loader := config.NewLoader[validatedCfg](config.WithRequiredFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[validatedCfg]) {
		for i := range ev.Result.Changes {
			ev.Result.Changes[i].Key = "rewritten"
		}
	}), WithOnSuccess(func(_ context.Context, ev Event[validatedCfg]) { second = ev.Result.Changes }))
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(path, []byte("name: two\n"), 0o644))
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "name", res.Changes[0].Key)
	require.Len(t, second, 1)
	assert.Equal(t, "name", second[0].Key)
}

// An automatic reload logs the generation it published and the keys it
// changed; a poll that changed nothing logs at debug, one that changed
// something at info.
func TestReloadLog_NamesGenerationAndChangedKeys(t *testing.T) {
	var port atomic.Int64
	port.Store(1)
	source, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"port": port.Load()}
		return entries, nil
	}, ".")
	require.NoError(t, err)
	var logs safeBuffer
	loader := config.NewLoader[configtest.PortConfig](config.WithBaseProvider(source, nil), config.WithSkipValidation())
	r, err := New(t.Context(), loader, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	require.NoError(t, err)

	poll := func() string {
		require.NoError(t, r.acquire(t.Context(), TriggerPoll, true))
		defer r.release()
		before := len(logs.String())
		r.reloadAndLog(t.Context(), newRetries(r.clock, 0, 0), TriggerPoll)
		poll := logs.String()[before:]
		return poll
	}
	unchanged := poll()
	assert.Contains(t, unchanged, "level=DEBUG")
	assert.Contains(t, unchanged, "generation=2 changed_keys=[]")

	port.Store(2)
	changed := poll()
	assert.Contains(t, changed, "level=INFO")
	assert.Contains(t, changed, "generation=3 changed_keys=[port]")
}

// Every time in a Snapshot is read from the reloader's clock, the appliers'
// included.
func TestSnapshot_TimesComeFromTheReloadersClock(t *testing.T) {
	clk := clocktest.New()
	source := newAppSource()
	applied := &recorder{}
	r, err := NewFunc(t.Context(), source.load, configtest.DiscardLogger(), withClock(clk), WithApplier(Applier[appCfg]{
		Name: "log", Prefixes: []string{"log"}, ApplyInitial: true, Apply: applied.apply,
	}))
	require.NoError(t, err)
	started := clk.Now()
	require.Len(t, r.Snapshot().Appliers, 1)
	assert.Equal(t, started, r.Snapshot().Appliers[0].LastApplied, "the initial apply")

	clk.Advance(time.Hour)
	source.edit(func(cfg *appCfg) { cfg.Log.Level = "debug" })
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	reloaded := started.Add(time.Hour)
	assert.Equal(t, reloaded, r.Snapshot().Stats.LastSuccess)
	assert.Equal(t, reloaded, r.Snapshot().Appliers[0].LastApplied)

	clk.Advance(time.Hour)
	source.edit(func(cfg *appCfg) { cfg.Log.Level = "warn" })
	applied.answer(func(ApplyEvent[appCfg]) (ApplyResult, error) { return ApplyResult{}, errUnavailable })
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	failed := reloaded.Add(time.Hour)
	assert.Equal(t, failed, r.Snapshot().Appliers[0].LastFailure)
	assert.Equal(t, reloaded, r.Snapshot().Appliers[0].LastApplied, "a failed call applied nothing")
}

// The reloader converts and copies these two structs itself, so a field
// added to either must be added there too.
func TestSnapshot_CopiesCarryEveryField(t *testing.T) {
	configtest.AssertCarried(t, publishedChange)
	configtest.AssertCarried(t, func(e config.UnknownKeysError) config.UnknownKeysError {
		copied := cloneUnknown(&e)
		return *copied
	})
}
