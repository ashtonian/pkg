package reload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

type appLog struct {
	Level  string `config:"level"`
	Format string `config:"format"`
}

type appDB struct {
	Host     string `config:"host"`
	MaxConns int    `config:"max_conns"`
	Password string `config:"password"`
}

type appFeature struct {
	Enabled bool   `config:"enabled"`
	Gate    string `config:"gate"`
}

type appTLS struct {
	Cert string `config:"cert"`
}

type appCfg struct {
	Name     string                `config:"name"`
	Log      appLog                `config:"log"`
	DB       appDB                 `config:"db"`
	Features map[string]appFeature `config:"features"`
	TLS      *appTLS               `config:"tls"`
	Tokens   map[string]string     `config:"tokens"`
	Extra    any                   `config:"extra"`
}

// appSource hands out a fresh copy of a config the test edits between
// reloads, as a loader would.
type appSource struct {
	mu  sync.Mutex
	cfg appCfg
}

func newAppSource() *appSource {
	source := &appSource{cfg: appCfg{
		Name:     "one",
		Log:      appLog{Level: "info", Format: "json"},
		DB:       appDB{Host: "a", MaxConns: 1, Password: "p1"},
		Features: map[string]appFeature{"audit": {Enabled: true, Gate: "open"}},
	}}
	return source
}

func (s *appSource) edit(fn func(*appCfg)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
}

func (s *appSource) load(context.Context) (*appCfg, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.Features = maps.Clone(s.cfg.Features)
	if s.cfg.TLS != nil {
		tls := *s.cfg.TLS
		c.TLS = &tls
	}
	cfg := &c
	return cfg, nil
}

// recorder is an applier that records its events and answers with result.
type recorder struct {
	mu     sync.Mutex
	events []ApplyEvent[appCfg]
	result func(ev ApplyEvent[appCfg]) (ApplyResult, error)
}

func (r *recorder) apply(_ context.Context, ev ApplyEvent[appCfg]) (ApplyResult, error) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	result := r.result
	r.mu.Unlock()
	if result != nil {
		applyResult, err := result(ev)
		return applyResult, err
	}
	return ApplyResult{}, nil
}

func (r *recorder) calls() []ApplyEvent[appCfg] {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := append([]ApplyEvent[appCfg](nil), r.events...)
	return calls
}

func (r *recorder) answer(fn func(ev ApplyEvent[appCfg]) (ApplyResult, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.result = fn
}

func (r *recorder) applier(name string, prefixes ...string) Option {
	applier := WithApplier(Applier[appCfg]{Name: name, Prefixes: prefixes, Apply: r.apply})
	return applier
}

func keysOf(changes []config.Change) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = c.Key
	}
	return out
}

func newAppReloader(t *testing.T, src *appSource, opts ...Option) *Reloader[appCfg] {
	t.Helper()
	r, err := NewFunc(t.Context(), src.load, configtest.DiscardLogger(), opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	return r
}

// The most specific prefix owns a key: the longest, then the one naming the
// most literal entries.
func TestApplier_OwnershipIsMostSpecific(t *testing.T) {
	type entry struct {
		B int `config:"b"`
		C int `config:"c"`
	}
	type cfg struct {
		A map[string]entry `config:"a"`
	}
	noop := func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) { return ApplyResult{}, nil }
	ro := buildOptions([]Option{
		WithApplier(Applier[cfg]{Name: "top", Prefixes: []string{"a"}, Apply: noop}),
		WithApplier(Applier[cfg]{Name: "entry", Prefixes: []string{`a["x"]`}, Apply: noop}),
		WithApplier(Applier[cfg]{Name: "any-b", Prefixes: []string{"a[*].b"}, Apply: noop}),
		WithApplier(Applier[cfg]{Name: "x-c", Prefixes: []string{`a["x"].c`}, Apply: noop}),
	})
	root, err := schema.Root(reflect.TypeFor[cfg]())
	require.NoError(t, err)
	app, err := newApplication(root, ro.appliers)
	require.NoError(t, err)
	owner := func(key string) string {
		p, err := keypath.Parse(key)
		require.NoError(t, err)
		i := app.owners.of(p)
		if i >= 0 {
			owner := app.appliers[i].hook.name
			return owner
		}
		return ""
	}
	assert.Equal(t, "top", owner("a"))
	assert.Equal(t, "entry", owner(`a["x"]`))
	assert.Equal(t, "top", owner(`a["y"]`))
	assert.Equal(t, "any-b", owner(`a["x"].b`), "longer beats more literal")
	assert.Equal(t, "x-c", owner(`a["x"].c`), "as long, more literal")
	assert.Equal(t, "any-b", owner(`a["y"].b`))
	assert.Equal(t, "top", owner(`a["y"].c`))
}

func TestApplier_RefusesMisdeclaredAppliers(t *testing.T) {
	noop := func(context.Context, ApplyEvent[appCfg]) (ApplyResult, error) { return ApplyResult{}, nil }
	type other struct{}
	for _, tt := range []struct {
		name string
		opts []Option
		want string
	}{
		{"no name", []Option{WithApplier(Applier[appCfg]{Prefixes: []string{"log"}, Apply: noop})}, "has no Name"},
		{"twice", []Option{
			WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"log"}, Apply: noop}),
			WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"db"}, Apply: noop}),
		}, "registered twice"},
		{"no apply", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"log"}})}, "has no Apply"},
		{"no prefix", []Option{WithApplier(Applier[appCfg]{Name: "a", Apply: noop})}, "owns no key"},
		{"unknown field", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"db.port"}, Apply: noop})}, `has no field "port"`},
		{"beneath a value", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"name.x"}, Apply: noop})}, "no keys beneath it"},
		{"beneath an interface", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"extra.x"}, Apply: noop})}, "reaches beneath extra"},
		{"beneath a sensitive map", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{`tokens["a"]`}, Apply: noop})}, "sensitive and compared whole"},
		{"listed twice", []Option{WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"log", "log"}, Apply: noop})}, "lists log twice"},
		{"equally specific", []Option{
			WithApplier(Applier[appCfg]{Name: "a", Prefixes: []string{"features[*].gate"}, Apply: noop}),
			WithApplier(Applier[appCfg]{Name: "b", Prefixes: []string{"features[*].gate"}, Apply: noop}),
		}, "equally specific"},
		{"another type", []Option{WithApplier(Applier[other]{Name: "a", Prefixes: []string{"x"}, Apply: func(context.Context, ApplyEvent[other]) (ApplyResult, error) {
			return ApplyResult{}, nil
		}})}, "WithApplier \"a\" is for"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewFunc(t.Context(), newAppSource().load, configtest.DiscardLogger(), tt.opts...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			// A prefix naming no key is ErrKey; every other refusal is the option's.
			categorized := errors.Is(err, config.ErrOption) || errors.Is(err, config.ErrKey)
			assert.True(t, categorized, "uncategorized refusal: %v", err)
		})
	}
}

// ApplyInitial applies the first load once, before the constructor returns;
// an applier without it is not called until a reload.
func TestApplier_InitialOptIn(t *testing.T) {
	initial, later := &recorder{}, &recorder{}
	newAppReloader(t, newAppSource(),
		WithApplier(Applier[appCfg]{Name: "log", Prefixes: []string{"log"}, ApplyInitial: true, Apply: initial.apply}),
		later.applier("db", "db"))

	calls := initial.calls()
	require.Len(t, calls, 1)
	ev := calls[0]
	assert.Equal(t, TriggerInitial, ev.Trigger)
	assert.Equal(t, uint64(1), ev.Generation)
	assert.Nil(t, ev.Previous)
	assert.Equal(t, []string{"log", "log.level", "log.format"}, keysOf(ev.Changes))
	assert.False(t, ev.Changes[1].Old.Present)
	assert.Equal(t, "info", ev.Changes[1].New.Text)
	assert.Empty(t, later.calls())
}

func TestApplier_InitialFailureFailsConstruction(t *testing.T) {
	for name, answer := range map[string]func(ApplyEvent[appCfg]) (ApplyResult, error){
		"error": func(ApplyEvent[appCfg]) (ApplyResult, error) {
			err := errors.New("sink not ready")
			return ApplyResult{}, err
		},
		"restart": func(ApplyEvent[appCfg]) (ApplyResult, error) {
			applyResult := ApplyResult{RestartKeys: []string{"log.level"}}
			return applyResult, nil
		},
		"panic": func(ApplyEvent[appCfg]) (ApplyResult, error) { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{result: answer}
			_, err := NewFunc(t.Context(), newAppSource().load, configtest.DiscardLogger(),
				WithApplier(Applier[appCfg]{Name: "log", Prefixes: []string{"log"}, ApplyInitial: true, Apply: rec.apply}))
			require.ErrorIs(t, err, ErrApply)
			assert.Contains(t, err.Error(), "log:")
			var failed *ApplyError
			require.ErrorAs(t, err, &failed)
			assert.True(t, failed.Initial)
			assert.Contains(t, err.Error(), "nothing was published", "a first load that fails to apply publishes nothing")
			assert.NotContains(t, err.Error(), "configuration published")
		})
	}
}

// The ApplyInitial appliers that applied a first load another one failed
// acted on a config that is never published: the ApplyError names them, in
// the order they ran, for the caller to roll back. A reload's ApplyError
// names the appliers that applied the published config the same way.
// ErrApply's own text holds for both.
func TestApplier_ApplyErrorNamesTheAppliersThatApplied(t *testing.T) {
	ok := func(ApplyEvent[appCfg]) (ApplyResult, error) { return ApplyResult{}, nil }
	fails := func(ApplyEvent[appCfg]) (ApplyResult, error) {
		err := errors.New("sink not ready")
		return ApplyResult{}, err
	}
	initial := func(name, prefix string, answer func(ApplyEvent[appCfg]) (ApplyResult, error)) Option {
		rec := &recorder{result: answer}
		initial := WithApplier(Applier[appCfg]{Name: name, Prefixes: []string{prefix}, ApplyInitial: true, Apply: rec.apply})
		return initial
	}
	_, err := NewFunc(t.Context(), newAppSource().load, configtest.DiscardLogger(),
		initial("log", "log", ok), initial("db", "db", fails), initial("features", "features", ok))
	require.ErrorIs(t, err, ErrApply)
	var failed *ApplyError
	require.ErrorAs(t, err, &failed)
	assert.True(t, failed.Initial)
	assert.Equal(t, []string{"log", "features"}, failed.Applied)
	assert.Equal(t, "configuration not applied at start, so nothing was published, though appliers log, features applied it: db: sink not ready", err.Error())
	assert.NotContains(t, ErrApply.Error(), "published", "ErrApply is also a first load's, which publishes nothing")

	src := newAppSource()
	logs, db := &recorder{result: ok}, &recorder{result: ok}
	r := newAppReloader(t, src, logs.applier("log", "log"), db.applier("db", "db"))
	db.mu.Lock()
	db.result = fails
	db.mu.Unlock()
	src.edit(func(c *appCfg) { c.Log.Level, c.DB.Host = "debug", "b" })
	_, err = r.Reload(t.Context())
	require.ErrorAs(t, err, &failed)
	assert.False(t, failed.Initial)
	assert.Equal(t, []string{"log"}, failed.Applied)
	assert.Equal(t, "configuration published but not fully applied: db: sink not ready", err.Error())
}

// An applier runs after its config is published, once per reload however
// many of its keys changed.
func TestApplier_RunsOnceAfterPublication(t *testing.T) {
	src := newAppSource()
	var r *Reloader[appCfg]
	var sawPublished bool
	rec := &recorder{result: func(ev ApplyEvent[appCfg]) (ApplyResult, error) {
		sawPublished = r.Config() == ev.Desired && r.Snapshot().Generation == ev.Generation
		return ApplyResult{}, nil
	}}
	r = newAppReloader(t, src, rec.applier("log", "log"))
	before := r.Config()

	src.edit(func(c *appCfg) { c.Log = appLog{Level: "debug", Format: "text"} })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)

	calls := rec.calls()
	require.Len(t, calls, 1)
	assert.True(t, sawPublished, "Config and the generation are the published ones while it runs")
	assert.Equal(t, TriggerManual, calls[0].Trigger)
	assert.Same(t, before, calls[0].Previous)
	assert.False(t, calls[0].Retry)
	assert.Equal(t, []string{"log.level", "log.format"}, keysOf(calls[0].Changes))
	assert.Equal(t, []ApplyOutcome{{Applier: "log", Applied: []string{"log.level", "log.format"}}}, res.Applied)

	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Len(t, rec.calls(), 1, "an applier that owes nothing is not called")
}

// A key no applier owns waits for a restart until it returns to its first
// value.
func TestApplier_UnownedKeysWaitForRestartAgainstTheFirstLoad(t *testing.T) {
	src := newAppSource()
	r := newAppReloader(t, src, (&recorder{}).applier("log", "log"))

	src.edit(func(c *appCfg) { c.Name = "two" })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"name"}, keysOf(res.Snapshot.PendingRestart))
	assert.Empty(t, res.Applied)

	src.edit(func(c *appCfg) { c.Name = "three" })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	require.Len(t, res.Snapshot.PendingRestart, 1)
	assert.Equal(t, "one", res.Snapshot.PendingRestart[0].Old.Text, "measured from the first load")

	src.edit(func(c *appCfg) { c.Name = "one" })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Snapshot.PendingRestart, "reverted")
}

// A restart key stays pending, is offered again on every config, and
// clears when the config returns to what was acknowledged.
func TestApplier_PartialDeferral(t *testing.T) {
	src := newAppSource()
	rec := &recorder{result: func(ev ApplyEvent[appCfg]) (ApplyResult, error) {
		for _, c := range ev.Changes {
			if c.Key == "db.host" {
				applyResult := ApplyResult{RestartKeys: []string{"db.host"}}
				return applyResult, nil
			}
		}
		return ApplyResult{}, nil
	}}
	r := newAppReloader(t, src, rec.applier("db", "db"))

	src.edit(func(c *appCfg) { c.DB.Host, c.DB.MaxConns = "b", 2 })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []ApplyOutcome{{Applier: "db", Applied: []string{"db.max_conns"}, Deferred: []string{"db.host"}}}, res.Applied)
	assert.Equal(t, []string{"db.host"}, keysOf(res.Snapshot.PendingRestart))
	require.Len(t, res.Snapshot.Appliers, 1)
	assert.Equal(t, []string{"db.host"}, keysOf(res.Snapshot.Appliers[0].Pending))
	assert.False(t, res.Snapshot.Appliers[0].Uncertain)

	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	calls := rec.calls()
	require.Len(t, calls, 2)
	assert.Equal(t, []string{"db.host"}, keysOf(calls[1].Changes), "offered again")

	src.edit(func(c *appCfg) { c.DB.Host = "a" })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Len(t, rec.calls(), 2, "the revert leaves nothing owed")
	assert.Empty(t, res.Snapshot.PendingRestart)
	assert.Empty(t, res.Snapshot.Appliers[0].Pending)
}

// A failed applier acknowledges nothing and is uncertain: it is called on
// every later config, an unchanged one and a revert included, until it
// applies everything.
func TestApplier_FailureIsRetriedUntilReconciled(t *testing.T) {
	src := newAppSource()
	rec := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		err := errors.New("sink refused")
		return ApplyResult{}, err
	}}
	r := newAppReloader(t, src, rec.applier("log", "log"))

	src.edit(func(c *appCfg) { c.Log.Level = "debug" })
	res, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	require.NotErrorIs(t, err, ErrFailed)
	var applyErr *ApplyError
	require.ErrorAs(t, err, &applyErr)
	assert.Equal(t, "log", applyErr.Failures[0].Applier)
	require.NotNil(t, res, "the config was published")
	assert.Equal(t, "debug", r.Config().Log.Level)
	assert.Equal(t, uint64(2), res.Snapshot.Generation)
	assert.Nil(t, res.Snapshot.Stats.LastError, "the load succeeded")
	status := res.Snapshot.Appliers[0]
	assert.True(t, status.Uncertain)
	assert.Equal(t, config.KindApply, status.LastError.Kind)
	assert.Equal(t, uint64(1), status.Failures)
	assert.Equal(t, []string{"log.level"}, keysOf(status.Pending))
	assert.Equal(t, config.KindApply, config.Diagnose(err).Kind)

	// Reverted to what it acknowledged: nothing is owed, but the failed call
	// may have half applied log.level, so it is offered again — Old and New
	// alike — and fails again.
	src.edit(func(c *appCfg) { c.Log.Level = "info" })
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	calls := rec.calls()
	require.Len(t, calls, 2)
	assert.True(t, calls[1].Retry)
	require.Equal(t, []string{"log.level"}, keysOf(calls[1].Changes))
	assert.Equal(t, "info", calls[1].Changes[0].Old.Text)
	assert.Equal(t, calls[1].Changes[0].Old, calls[1].Changes[0].New)

	rec.answer(nil)
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Len(t, rec.calls(), 3)
	assert.False(t, res.Snapshot.Appliers[0].Uncertain)
	assert.Nil(t, res.Snapshot.Appliers[0].LastError)
}

// An uncertain applier that answers with restart keys stays uncertain: a
// refusal cannot prove an earlier failure's effects undone.
func TestApplier_UncertainStaysUncertainWithRestartKeys(t *testing.T) {
	src := newAppSource()
	rec := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) { panic("boom") }}
	r := newAppReloader(t, src, rec.applier("db", "db"))

	src.edit(func(c *appCfg) { c.DB.Host = "b" })
	_, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)
	assert.Contains(t, err.Error(), "db: panicked")

	rec.answer(func(ApplyEvent[appCfg]) (ApplyResult, error) {
		applyResult := ApplyResult{RestartKeys: []string{"db.host"}}
		return applyResult, nil
	})
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.True(t, res.Snapshot.Appliers[0].Uncertain)
	assert.NotNil(t, res.Snapshot.Appliers[0].LastError)
	assert.Equal(t, []string{"db.host"}, keysOf(res.Snapshot.PendingRestart))

	rec.answer(func(ApplyEvent[appCfg]) (ApplyResult, error) {
		applyResult := ApplyResult{RestartKeys: []string{"db.port"}}
		return applyResult, nil
	})
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply, "a restart key that is not one of its changes is a failure")
}

// A structure that appears or disappears applies live only when one applier
// owns it and everything beneath it.
func TestApplier_StructuresNeedOneOwner(t *testing.T) {
	t.Run("one owner of the map applies an added entry", func(t *testing.T) {
		src := newAppSource()
		rec := &recorder{}
		r := newAppReloader(t, src, rec.applier("features", "features"))
		src.edit(func(c *appCfg) { c.Features["export"] = appFeature{Gate: "closed"} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		require.Len(t, rec.calls(), 1)
		assert.Equal(t, []string{`features["export"]`, `features["export"].enabled`, `features["export"].gate`}, keysOf(rec.calls()[0].Changes))
		assert.Empty(t, res.Snapshot.PendingRestart)
	})
	t.Run("an owner of one field cannot add an entry", func(t *testing.T) {
		src := newAppSource()
		rec := &recorder{}
		r := newAppReloader(t, src, rec.applier("gates", "features[*].gate"))
		src.edit(func(c *appCfg) { c.Features["export"] = appFeature{Gate: "closed"} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		assert.Empty(t, rec.calls())
		assert.Equal(t, []string{`features["export"]`, `features["export"].enabled`, `features["export"].gate`}, keysOf(res.Snapshot.PendingRestart))

		src.edit(func(c *appCfg) { c.Features["audit"] = appFeature{Enabled: true, Gate: "closed"} })
		_, err = r.Reload(t.Context())
		require.NoError(t, err)
		require.Len(t, rec.calls(), 1, "an existing entry's gate applies live")
		assert.Equal(t, []string{`features["audit"].gate`}, keysOf(rec.calls()[0].Changes))
	})
	t.Run("two owners beneath an entry block it", func(t *testing.T) {
		src := newAppSource()
		whole, gates := &recorder{}, &recorder{}
		r := newAppReloader(t, src, whole.applier("features", "features"), gates.applier("gates", "features[*].gate"))
		src.edit(func(c *appCfg) { delete(c.Features, "audit") })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		assert.Empty(t, whole.calls())
		assert.Empty(t, gates.calls())
		assert.Equal(t, []string{`features["audit"]`, `features["audit"].enabled`, `features["audit"].gate`}, keysOf(res.Snapshot.PendingRestart))
	})
	t.Run("a nil section turned on needs its owner", func(t *testing.T) {
		src := newAppSource()
		cert, tls := &recorder{}, &recorder{}
		r := newAppReloader(t, src, cert.applier("cert", "tls.cert"))
		src.edit(func(c *appCfg) { c.TLS = &appTLS{Cert: "c"} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		assert.Empty(t, cert.calls())
		assert.Equal(t, []string{"tls", "tls.cert"}, keysOf(res.Snapshot.PendingRestart))

		src2 := newAppSource()
		r2 := newAppReloader(t, src2, tls.applier("tls", "tls"))
		src2.edit(func(c *appCfg) { c.TLS = &appTLS{Cert: "c"} })
		res, err = r2.Reload(t.Context())
		require.NoError(t, err)
		require.Len(t, tls.calls(), 1)
		assert.Empty(t, res.Snapshot.PendingRestart)
	})
}

// Once a config is published, cancellation cannot unpublish it: appliers not
// yet called are reported and called on the next config.
func TestApplier_CancellationAfterPublication(t *testing.T) {
	src := newAppSource()
	ctx, cancel := context.WithCancel(t.Context())
	first := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		cancel()
		return ApplyResult{}, nil
	}}
	second := &recorder{}
	r := newAppReloader(t, src, first.applier("log", "log"), second.applier("db", "db"))

	src.edit(func(c *appCfg) { c.Log.Level, c.DB.MaxConns = "debug", 9 })
	res, err := r.Reload(ctx)
	require.ErrorIs(t, err, ErrApply)
	require.ErrorIs(t, err, context.Canceled)
	require.NotNil(t, res)
	assert.Equal(t, 9, r.Config().DB.MaxConns)
	assert.Empty(t, second.calls())
	require.Len(t, res.Applied, 2)
	assert.Equal(t, "db", res.Applied[1].Applier)
	assert.Contains(t, res.Applied[1].Error.Message, "not called")
	assert.Equal(t, uint64(0), res.Snapshot.Appliers[1].Invocations)
	assert.False(t, res.Snapshot.Appliers[1].Uncertain, "never called, so nothing of it happened")

	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	require.Len(t, second.calls(), 1)
	assert.Equal(t, []string{"db.max_conns"}, keysOf(second.calls()[0].Changes))
}

// Stop waits for an applier in flight; once it returns, no applier runs.
func TestApplier_StopWaitsForAnApplierInFlight(t *testing.T) {
	src := newAppSource()
	entered, release := make(chan struct{}), make(chan struct{})
	rec := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		close(entered)
		<-release
		return ApplyResult{}, nil
	}}
	r := newAppReloader(t, src, rec.applier("log", "log"))
	src.edit(func(c *appCfg) { c.Log.Level = "debug" })
	done := make(chan error, 1)
	go func() {
		_, err := r.Reload(context.Background())
		done <- err
	}()
	<-entered

	short, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, r.Stop(short), context.DeadlineExceeded)
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, r.Stop(t.Context()))
}

// Success callbacks run after the appliers, with what they did.
func TestApplier_SuccessCallbacksSeeTheOutcomes(t *testing.T) {
	src := newAppSource()
	var outcomes []ApplyOutcome
	r := newAppReloader(t, src, (&recorder{}).applier("log", "log"),
		WithOnSuccess(func(_ context.Context, ev Event[appCfg]) { outcomes = ev.Result.Applied }))
	src.edit(func(c *appCfg) { c.Log.Level = "debug" })
	_, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []ApplyOutcome{{Applier: "log", Applied: []string{"log.level"}}}, outcomes)
}

func TestApplier_SnapshotJSON(t *testing.T) {
	src := newAppSource()
	rec := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		applyResult := ApplyResult{RestartKeys: []string{"db.password"}}
		return applyResult, nil
	}}
	r := newAppReloader(t, src, rec.applier("db", "db"))
	src.edit(func(c *appCfg) { c.DB.Password = "SECRET_NEW" })
	_, err := r.Reload(t.Context())
	require.NoError(t, err)

	b, err := json.Marshal(r.Snapshot())
	require.NoError(t, err)
	var got struct {
		Appliers []struct {
			Name        string `json:"name"`
			Invocations uint64 `json:"invocations"`
			Pending     []struct {
				Key string `json:"key"`
			} `json:"pending"`
		} `json:"appliers"`
		PendingRestart []struct {
			Key string       `json:"key"`
			New config.Value `json:"new"`
		} `json:"pending_restart"`
	}
	require.NoError(t, json.Unmarshal(b, &got))
	require.Len(t, got.Appliers, 1)
	assert.Equal(t, "db", got.Appliers[0].Name)
	assert.Equal(t, uint64(1), got.Appliers[0].Invocations)
	require.Len(t, got.PendingRestart, 1)
	assert.Equal(t, "db.password", got.PendingRestart[0].Key)
	assert.True(t, got.PendingRestart[0].New.Redacted)
	assert.NotContains(t, string(b), "SECRET_NEW")
}

// A config that cannot be compared is refused before it is published.
func TestApplier_IncomparableConfigIsRefused(t *testing.T) {
	src := newAppSource()
	r := newAppReloader(t, src, (&recorder{}).applier("log", "log"))
	src.edit(func(c *appCfg) { c.Extra = func() {} })
	_, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Equal(t, uint64(1), r.Snapshot().Generation)

	_, err = NewFunc(t.Context(), src.load, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)

	// Inside a value compared whole, here a credential-named entry, too.
	src.edit(func(c *appCfg) { c.Extra = map[string]any{"password": map[string]any{"rotate": func() {}}} })
	_, err = NewFunc(t.Context(), src.load, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)
}

// Without appliers nothing is accounted: a key read from Config on every
// use is not waiting for a restart.
func TestApplier_NoAppliersNoAccounting(t *testing.T) {
	src := newAppSource()
	r := newAppReloader(t, src)
	src.edit(func(c *appCfg) { c.Name = "two" })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Nil(t, res.Snapshot.PendingRestart)
	assert.Nil(t, res.Snapshot.Appliers)
}

// Readers see whole snapshots while reloads run their appliers.
func TestApplier_ConcurrentReaders(t *testing.T) {
	src := newAppSource()
	rec := &recorder{result: func(ev ApplyEvent[appCfg]) (ApplyResult, error) {
		if ev.Desired.DB.MaxConns%3 == 0 {
			err := errors.New("every third fails")
			return ApplyResult{}, err
		}
		applyResult := ApplyResult{RestartKeys: keysOf(ev.Changes)[:len(ev.Changes)/2]}
		return applyResult, nil
	}}
	r := newAppReloader(t, src, rec.applier("db", "db"))

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			snap := r.Snapshot()
			_, err := json.Marshal(snap)
			assert.NoError(t, err)
			if len(snap.Appliers) > 0 {
				snap.Appliers[0].Pending = nil // a reader's copy is its own
			}
			_ = r.Stats()
			_ = r.Config().DB.MaxConns
		}
	})
	for i := range 50 {
		src.edit(func(c *appCfg) { c.DB.MaxConns, c.DB.Host = i, string(rune('a'+i%5)) })
		_, err := r.Reload(t.Context())
		if err != nil {
			require.ErrorIs(t, err, ErrApply)
		}
	}
	close(done)
	wg.Wait()
}

// A deferral holds only the value it defers, never the config it came from:
// a reloader whose applier defers a different key on every config keeps no
// old config alive.
func TestApplier_DeferralsKeepNoOldConfigAlive(t *testing.T) {
	type keyed struct {
		Values [12]int `config:"values"`
		Blob   []byte  `config:"blob"`
	}
	var loaded []weak.Pointer[keyed]
	step := 0
	load := func(context.Context) (*keyed, error) {
		c := &keyed{Blob: make([]byte, 1<<20)}
		for i := range step {
			c.Values[i] = 1
		}
		loaded = append(loaded, weak.Make(c))
		return c, nil
	}
	deferAll := func(_ context.Context, ev ApplyEvent[keyed]) (ApplyResult, error) {
		deferAll := ApplyResult{RestartKeys: keysOf(ev.Changes)}
		return deferAll, nil
	}
	r, err := NewFunc(t.Context(), load, configtest.DiscardLogger(),
		WithApplier(Applier[keyed]{Name: "values", Prefixes: []string{"values"}, Apply: deferAll}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	for step = 1; step <= 12; step++ {
		_, err := r.Reload(t.Context())
		require.NoError(t, err)
	}
	require.Len(t, r.Snapshot().Appliers[0].Pending, 12, "every value waits, measured from the first load")
	runtime.GC()
	runtime.GC()
	alive := 0
	for _, p := range loaded {
		ptr := p.Value()
		if ptr != nil {
			alive++
		}
	}
	assert.Equal(t, 1, alive, "only the published config is reachable")
}

// A failed applier whose keys then wait on a transition it does not own
// whole is not called, and stays uncertain until it can apply them.
func TestApplier_UncertainWhileBlocked(t *testing.T) {
	src := newAppSource()
	whole := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		err := errors.New("half applied")
		return ApplyResult{}, err
	}}
	gates := &recorder{}
	r := newAppReloader(t, src, whole.applier("features", "features"), gates.applier("gates", "features[*].gate"))

	src.edit(func(c *appCfg) { c.Features["audit"] = appFeature{Enabled: false, Gate: "open"} })
	_, err := r.Reload(t.Context())
	require.ErrorIs(t, err, ErrApply)

	whole.answer(nil)
	src.edit(func(c *appCfg) { delete(c.Features, "audit") })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Len(t, whole.calls(), 1, "everything it could apply is blocked")
	assert.True(t, res.Snapshot.Appliers[0].Uncertain)
	assert.Equal(t, []string{`features["audit"]`, `features["audit"].enabled`, `features["audit"].gate`}, keysOf(res.Snapshot.PendingRestart))

	src.edit(func(c *appCfg) { c.Features["audit"] = appFeature{Enabled: false, Gate: "open"} })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	calls := whole.calls()
	require.Len(t, calls, 2)
	assert.True(t, calls[1].Retry)
	assert.Equal(t, []string{`features["audit"].enabled`}, keysOf(calls[1].Changes))
	assert.False(t, res.Snapshot.Appliers[0].Uncertain)
	assert.Empty(t, res.Snapshot.PendingRestart)
	assert.Empty(t, gates.calls())
}

// A reload whose context ends while the configs are compared publishes
// nothing.
func TestApplier_CancellationBeforePublication(t *testing.T) {
	type cfg struct {
		Value cancelOnText `config:"value"`
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelOnTextHook = cancel
	t.Cleanup(func() { cancelOnTextHook = nil })
	next := &cfg{Value: cancelOnText{N: 1}}
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) { return next, nil }, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })

	next = &cfg{Value: cancelOnText{N: 2}}
	res, err := r.Reload(ctx)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, ErrFailed)
	assert.Nil(t, res)
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	assert.Equal(t, uint64(0), r.Stats().Attempts)
}

// cancelOnText calls cancelOnTextHook when its text is taken, as a
// comparison describing a change does.
type cancelOnText struct{ N int }

var cancelOnTextHook func()

func (*cancelOnText) UnmarshalText([]byte) error { return nil }

func (v cancelOnText) String() string {
	if cancelOnTextHook != nil {
		cancelOnTextHook()
	}
	itoa := strconv.Itoa(v.N)
	return itoa
}

// While its appliers run, a published config says so.
func TestApplier_SnapshotShowsApplication(t *testing.T) {
	src := newAppSource()
	var r *Reloader[appCfg]
	var during Snapshot[appCfg]
	rec := &recorder{result: func(ApplyEvent[appCfg]) (ApplyResult, error) {
		during = r.Snapshot()
		return ApplyResult{}, nil
	}}
	r = newAppReloader(t, src, rec.applier("log", "log"))
	src.edit(func(c *appCfg) { c.Log.Level = "debug" })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.True(t, during.Applying)
	assert.Equal(t, uint64(2), during.Generation)
	assert.Equal(t, []string{"log.level"}, keysOf(during.Appliers[0].Pending))
	assert.False(t, res.Snapshot.Applying)
	assert.Empty(t, res.Snapshot.Appliers[0].Pending)

	src.edit(func(c *appCfg) { c.Name = "unowned" })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.False(t, res.Snapshot.Applying, "nothing to call")
}

// An interface whose value changes type while keys beneath it wait is
// owed whole, then key by key once it holds the old type again.
func TestApplier_InterfaceTypeChangesOverDeferredKeys(t *testing.T) {
	deferA := func(ev ApplyEvent[appCfg]) (ApplyResult, error) {
		var restart []string
		for _, c := range ev.Changes {
			if c.Key == "extra.a" || c.Key == "extra" {
				restart = append(restart, c.Key)
			}
		}
		deferA := ApplyResult{RestartKeys: restart}
		return deferA, nil
	}
	setup := func(t *testing.T) (*appSource, *recorder, *Reloader[appCfg]) {
		src := newAppSource()
		src.edit(func(c *appCfg) { c.Extra = map[string]any{"a": 1, "b": 2} })
		rec := &recorder{result: deferA}
		r := newAppReloader(t, src, rec.applier("extra", "extra"))
		src.edit(func(c *appCfg) { c.Extra = map[string]any{"a": 10, "b": 2} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"extra.a"}, keysOf(res.Snapshot.PendingRestart))

		src.edit(func(c *appCfg) { c.Extra = "text" })
		res, err = r.Reload(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"extra"}, keysOf(res.Snapshot.PendingRestart))
		owed := res.Snapshot.PendingRestart[0]
		assert.True(t, owed.Structural)
		assert.Equal(t, "map[string]interface {}", owed.Old.Type)
		assert.Equal(t, "string", owed.New.Type)
		return src, rec, r
	}
	t.Run("back to what was acknowledged", func(t *testing.T) {
		src, rec, r := setup(t)
		src.edit(func(c *appCfg) { c.Extra = map[string]any{"a": 1, "b": 2} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		assert.Empty(t, res.Snapshot.PendingRestart)
		assert.Len(t, rec.calls(), 2, "nothing owed")
	})
	t.Run("back to the old type, one key different", func(t *testing.T) {
		src, rec, r := setup(t)
		src.edit(func(c *appCfg) { c.Extra = map[string]any{"a": 1, "b": 3} })
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		calls := rec.calls()
		require.Len(t, calls, 3)
		assert.Equal(t, []string{"extra.b"}, keysOf(calls[2].Changes), "measured from what was acknowledged: a=1, b=2")
		assert.Equal(t, "2", calls[2].Changes[0].Old.Text)
		assert.Empty(t, res.Snapshot.PendingRestart)
	})
}

// What an applier acknowledged is written to the entry its key's text names,
// however that text spells the key.
func TestWriteHeld_FindsAnEntryByItsKeyText(t *testing.T) {
	type server struct {
		Port int `config:"port"`
	}
	type servers struct {
		ByText map[configtest.TextLevel]server `config:"by_text"`
	}
	cfg := &servers{ByText: map[configtest.TextLevel]server{2: {}}}
	port := keypath.Path{}.Field("by_text").Key("lvl-02").Field("port")
	err := writeHeld(reflect.ValueOf(cfg).Elem(), port, heldValue{present: true, v: reflect.ValueOf(7)})
	require.NoError(t, err)
	assert.Equal(t, server{Port: 7}, cfg.ByText[2])
}

// What an applier panics with can quote the config it was handed. It stays out
// of the error, the snapshot and the log, whose stack locates the panic.
func TestApplier_PanicValueIsNotReported(t *testing.T) {
	panicking := func(ev ApplyEvent[appCfg]) (ApplyResult, error) {
		panic(errors.New("parsing dsn postgres://app/" + ev.Desired.DB.Host))
	}

	t.Run("a reload", func(t *testing.T) {
		src := newAppSource()
		var logs jsonLog
		rec := &recorder{result: panicking}
		r, err := NewFunc(t.Context(), src.load, logs.logger(), rec.applier("db", "db"))
		require.NoError(t, err)
		t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })

		src.edit(func(c *appCfg) { c.DB.Host = "hunter2" })
		res, err := r.Reload(t.Context())
		require.ErrorIs(t, err, ErrApply)
		assert.Regexp(t, "db: panicked$", err.Error())
		require.NotNil(t, res.Snapshot.Appliers[0].LastError)
		assert.Equal(t, "panicked", res.Snapshot.Appliers[0].LastError.Message)

		entries := logs.records(t, "ERROR")
		require.NotEmpty(t, entries)
		panicked := entries[0]
		assert.Equal(t, "config applier panicked", panicked["msg"])
		assert.Equal(t, "db", panicked["applier"])
		assert.Equal(t, TriggerManual, panicked["trigger"])
		assert.InDelta(t, 2, panicked["generation"], 0)
		assert.Contains(t, panicked["stack"], "TestApplier_PanicValueIsNotReported")
		for _, entry := range entries {
			assert.NotContains(t, fmt.Sprint(entry), "hunter2")
		}
	})

	t.Run("a first apply", func(t *testing.T) {
		src := newAppSource()
		src.edit(func(c *appCfg) { c.DB.Host = "hunter2" })
		var logs jsonLog
		applier := WithApplier(Applier[appCfg]{Name: "db", Prefixes: []string{"db"}, ApplyInitial: true, Apply: func(_ context.Context, ev ApplyEvent[appCfg]) (ApplyResult, error) {
			res, err := panicking(ev)
			return res, err
		}})
		_, err := NewFunc(t.Context(), src.load, logs.logger(), applier)
		require.ErrorIs(t, err, ErrApply)
		assert.Contains(t, err.Error(), "panicked")
		assert.NotContains(t, err.Error(), "hunter2")
		entries := logs.records(t, "ERROR")
		require.Len(t, entries, 1)
		assert.Equal(t, "config applier panicked", entries[0]["msg"])
		assert.Equal(t, TriggerInitial, entries[0]["trigger"])
	})
}
