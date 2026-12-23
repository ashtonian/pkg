package reload

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// remainSource hands a reloader fresh copies of a config the test edits.
type remainSource struct {
	mu  sync.Mutex
	cfg configtest.RemainConfig
}

func (s *remainSource) edit(fn func(*configtest.RemainConfig)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.cfg)
}

func (s *remainSource) load(context.Context) (*configtest.RemainConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := deepcopy.Value(reflect.ValueOf(s.cfg)).Interface().(configtest.RemainConfig)
	diffCfg := &c
	return diffCfg, nil
}

// remainRecorder is an applier that records its events and answers with
// result.
type remainRecorder struct {
	mu     sync.Mutex
	events []ApplyEvent[configtest.RemainConfig]
	result func(ApplyEvent[configtest.RemainConfig]) (ApplyResult, error)
}

func (r *remainRecorder) apply(_ context.Context, ev ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	if r.result != nil {
		applyResult, err := r.result(ev)
		return applyResult, err
	}
	return ApplyResult{}, nil
}

func (r *remainRecorder) calls() []ApplyEvent[configtest.RemainConfig] {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := append([]ApplyEvent[configtest.RemainConfig](nil), r.events...)
	return calls
}

func (r *remainRecorder) applier(name string, prefixes ...string) Option {
	applier := WithApplier(Applier[configtest.RemainConfig]{Name: name, Prefixes: prefixes, Apply: r.apply})
	return applier
}

func newRemainReloader(t *testing.T, src *remainSource, opts ...Option) *Reloader[configtest.RemainConfig] {
	t.Helper()
	r, err := NewFunc(t.Context(), src.load, append(opts, WithLogger(configtest.DiscardLogger()))...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	return r
}

// A key a remain field collects routes by the remain field's reload tag to
// the applier whose prefix names it as Diff does, or its section.
func TestApplier_RoutesTheKeysARemainFieldCollects(t *testing.T) {
	src := &remainSource{}
	section, foo := &remainRecorder{}, &remainRecorder{}
	r := newRemainReloader(t, src, WithTagChecks(), section.applier("plugins", "plugins"), foo.applier("foo", `plugins["foo"]`))

	src.edit(func(c *configtest.RemainConfig) {
		c.Plugins.Host = "h2"
		c.Plugins.Extra = map[string]any{"foo": 1, "bar": 2}
	})
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"plugins.host"}, changeKeys(res.Snapshot.PendingRestart), "the field's own class")
	require.Len(t, section.calls(), 1)
	assert.Equal(t, []string{"plugins.bar"}, changeKeys(section.calls()[0].Changes))
	require.Len(t, foo.calls(), 1)
	assert.Equal(t, []string{"plugins.foo"}, changeKeys(foo.calls()[0].Changes))
	assert.Equal(t, config.ReloadLive, foo.calls()[0].Changes[0].Field.Reload)
}

// A live remain field's keys need an applier under reload tag checks, and
// an applier that owns them owns live keys.
func TestApplier_ReloadTagChecksSeeARemainField(t *testing.T) {
	load := (&remainSource{}).load
	_, err := NewFunc(t.Context(), load, WithTagChecks(), WithLogger(configtest.DiscardLogger()))
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "live key plugins[*] has no applier")

	apply := func(context.Context, ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
		return ApplyResult{}, nil
	}
	r, err := NewFunc(t.Context(), load, WithTagChecks(), WithLogger(configtest.DiscardLogger()),
		WithApplier(Applier[configtest.RemainConfig]{Name: "one", Prefixes: []string{"plugins.foo"}, Apply: apply}),
		WithApplier(Applier[configtest.RemainConfig]{Name: "rest", Prefixes: []string{"plugins"}, Apply: apply}))
	require.NoError(t, err)
	require.NoError(t, r.Stop(t.Context()))
}

// A prefix names a key a remain field collects as Diff does, and the keys a
// sensitive remain field collects as Diff does, whole, at section[*]: one
// naming a key it collects, or anything beneath section[*], reaches beneath
// a value compared whole. [*] on any other struct is no prefix.
func TestApplier_PrefixesAndTheKeysARemainFieldCollects(t *testing.T) {
	load := (&remainSource{}).load
	apply := func(context.Context, ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
		return ApplyResult{}, nil
	}
	build := func(prefixes ...string) error {
		r, err := NewFunc(t.Context(), load, WithLogger(configtest.DiscardLogger()), WithApplier(Applier[configtest.RemainConfig]{Name: "a", Prefixes: prefixes, Apply: apply}))
		if err == nil {
			require.NoError(t, r.Stop(t.Context()))
		}
		return err
	}
	for _, ok := range []string{"plugins.foo", `plugins["my-plugin"]`, "typed.x.port", "vault", "vault[*]", "locked[*]"} {
		require.NoError(t, build(ok), ok)
	}
	for _, tt := range []struct{ prefix, msg string }{
		{"vault.prod_db", "it reaches beneath vault[*], which is sensitive and compared whole"},
		{`vault["prod_db"]`, "it reaches beneath vault[*], which is sensitive and compared whole"},
		{"locked.k", "it reaches beneath locked[*], which is sensitive and compared whole"},
		{"plugins.api_token.x", "it reaches beneath plugins.api_token, which is sensitive and compared whole"},
		{"vault[*].x", "it reaches beneath vault[*], which is sensitive and compared whole"},
		{`vault[*]["x"]`, "it reaches beneath vault[*], which is sensitive and compared whole"},
		{"plugins[*]", "plugins compares the keys its remain field collects one by one; own plugins, or name one of them"},
		{"typed[*].port", "typed compares the keys its remain field collects one by one"},
		{"plugins.foo[*]", "reaches beneath plugins.foo"},
		{"typed.x[*]", "typed.x is a struct; own it, or name a key it holds"},
	} {
		err := build(tt.prefix)
		require.ErrorIs(t, err, config.ErrKey, tt.prefix)
		assert.Contains(t, err.Error(), tt.msg, tt.prefix)
	}
	err := build("plugins.foo", `plugins["foo"]`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lists plugins.foo twice", "spelled one way")
}

// A sensitive remain field is one change, at section[*], acknowledged,
// deferred and measured like any key compared whole.
func TestApplier_ASensitiveRemainFieldIsOneChange(t *testing.T) {
	src := &remainSource{cfg: configtest.RemainConfig{Vault: &configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1"}}}}
	rec := &remainRecorder{result: func(ev ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
		result := ApplyResult{RestartKeys: changeKeys(ev.Changes)}
		return result, nil
	}}
	r := newRemainReloader(t, src, rec.applier("vault", "vault"))

	src.edit(func(c *configtest.RemainConfig) { c.Vault.Paths = map[string]string{"prod_db": "s2"} })
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	require.Len(t, rec.calls(), 1)
	got := rec.calls()[0].Changes
	require.Equal(t, []string{"vault[*]"}, changeKeys(got))
	assert.Equal(t, redact.Placeholder, got[0].Old.Text)
	assert.Equal(t, "vault[*]", got[0].Field.Path)
	assert.Equal(t, []string{"vault[*]"}, changeKeys(res.Snapshot.PendingRestart))

	src.edit(func(c *configtest.RemainConfig) { c.Vault.Paths = map[string]string{"prod_db": "s3"} })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"vault[*]"}, changeKeys(res.Snapshot.PendingRestart), "still owed, measured from s1")

	src.edit(func(c *configtest.RemainConfig) { c.Vault.Paths = map[string]string{"prod_db": "s1"} })
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Snapshot.PendingRestart, "back to what was acknowledged")
	assert.Len(t, rec.calls(), 2)
}

// What an applier acknowledged at a remain field's keys is kept when an
// interface holding the section changes type over them, so a return to it
// owes nothing.
func TestApplier_InterfaceTypeChangesOverDeferredRemainKeys(t *testing.T) {
	setup := func(t *testing.T) (*remainSource, *remainRecorder, *Reloader[configtest.RemainConfig]) {
		src := &remainSource{cfg: configtest.RemainConfig{Ext: configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"db": "s1"}}}}
		rec := &remainRecorder{result: func(ev ApplyEvent[configtest.RemainConfig]) (ApplyResult, error) {
			result := ApplyResult{RestartKeys: changeKeys(ev.Changes)}
			return result, nil
		}}
		r := newRemainReloader(t, src, rec.applier("ext", "ext"))
		src.edit(func(c *configtest.RemainConfig) {
			c.Ext = configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"db": "s2"}}
		})
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"ext[*]"}, changeKeys(res.Snapshot.PendingRestart))

		src.edit(func(c *configtest.RemainConfig) { c.Ext = "text" })
		res, err = r.Reload(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"ext"}, changeKeys(res.Snapshot.PendingRestart))
		return src, rec, r
	}
	t.Run("back to what was acknowledged", func(t *testing.T) {
		src, _, r := setup(t)
		src.edit(func(c *configtest.RemainConfig) {
			c.Ext = configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"db": "s1"}}
		})
		res, err := r.Reload(t.Context())
		require.NoError(t, err)
		assert.Empty(t, res.Snapshot.PendingRestart)
	})
	t.Run("back to the section, one field different", func(t *testing.T) {
		src, rec, r := setup(t)
		src.edit(func(c *configtest.RemainConfig) {
			c.Ext = configtest.RemainSecrets{Addr: "b", Paths: map[string]string{"db": "s1"}}
		})
		_, err := r.Reload(t.Context())
		require.NoError(t, err)
		calls := rec.calls()
		assert.Equal(t, []string{"ext.addr"}, changeKeys(calls[len(calls)-1].Changes), "measured from what was acknowledged")
	})
}
