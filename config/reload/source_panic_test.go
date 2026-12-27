package reload

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload whose source panics fails, as config.ErrSource, and the config
// already live stays live; the next read that succeeds publishes.
func TestReloader_SourcePanicKeepsTheLiveConfig(t *testing.T) {
	var deleted atomic.Bool
	// As a client that asserts its response's data unchecked reads a deleted
	// secret.
	secret, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		response := map[string]any{"data": map[string]any{"host": "remote"}}
		if deleted.Load() {
			response["data"] = nil
		}
		data := response["data"].(map[string]any)
		return data, nil
	}, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.ListenConfig](
		config.WithBaseProvider(secret, nil),
		config.WithSkipValidation(),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })
	require.Equal(t, "remote", r.Config().Host)

	deleted.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, config.ErrSource)
	assert.Contains(t, err.Error(), "panicked")
	assert.Equal(t, "remote", r.Config().Host)
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	assert.Equal(t, uint64(1), r.Stats().Failures)

	deleted.Store(false)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "remote", r.Config().Host)
}

// A NewFunc loader that panics fails that reload as config.ErrSource, and
// keeps the config live; its own errors pass through as they are.
func TestReloaderFunc_LoadPanicKeepsTheLiveConfig(t *testing.T) {
	var panics atomic.Bool
	errStore := errors.New("store unreachable")
	var fails atomic.Bool
	load := func(context.Context) (*configtest.PortConfig, error) {
		if panics.Load() {
			var data map[string]any
			port := data["port"].(int)
			cfg := &configtest.PortConfig{Port: port}
			return cfg, nil
		}
		if fails.Load() {
			return nil, errStore
		}
		cfg := &configtest.PortConfig{Port: 9000}
		return cfg, nil
	}
	var logs jsonLog
	r, err := NewFunc(t.Context(), load, logs.logger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })

	panics.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSource)
	require.EqualError(t, err, "config reload: config source: the loader panicked")
	assert.Equal(t, 9000, r.Config().Port)
	entries := logs.records(t, "ERROR")
	require.Len(t, entries, 1)
	assert.Equal(t, "config source panicked", entries[0]["msg"])
	assert.Equal(t, "the reloader's load function", entries[0]["source"])

	panics.Store(false)
	fails.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, errStore)
	require.NotErrorIs(t, err, config.ErrSource)
	assert.Equal(t, 9000, r.Config().Port)
}

// editedSource is a provider whose entries a test edits between loads.
type editedSource struct {
	entries atomic.Pointer[map[string]any]
}

func (s *editedSource) edit(entries map[string]any) {
	s.entries.Store(&entries)
}

// provider reads s as a store's client does: whatever it holds now.
func (s *editedSource) provider(t *testing.T) config.ContextProvider {
	t.Helper()
	provider, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := *s.entries.Load()
		return entries, nil
	}, "")
	require.NoError(t, err)
	return provider
}

func newEditedSource(entries map[string]any) *editedSource {
	source := &editedSource{}
	source.edit(entries)
	return source
}

// strictSettings has the bug of the caller's own that only some input
// reaches: its Validate writes to a map the source may not have set.
type strictSettings struct {
	Mode   string         `config:"mode" default:"ok"`
	Limits map[string]int `config:"limits"`
}

func (s *strictSettings) Validate() error {
	if s.Mode == "strict" {
		s.Limits["requests"] = 100
	}
	return nil
}

// An edit that makes the caller's Validate panic is a refused reload: Run
// goes on, the config stays, the failure is counted and reported once under
// the category validation has, and the next edit that validates goes live.
func TestReloader_AutomaticReloadSurvivesAPanicInValidate(t *testing.T) {
	synctest.Test(t, testAutomaticReloadSurvivesAPanicInValidate)
}

func testAutomaticReloadSurvivesAPanicInValidate(t *testing.T) {
	source := newEditedSource(map[string]any{"mode": "ok"})
	loader := config.NewLoader[strictSettings](config.WithOverrideProvider(source.provider(t), nil))
	var failures reloadFailures
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), failures.option())
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- r.Run(context.Background()) }()

	source.edit(map[string]any{"mode": "strict"})
	r.SourceChanged()
	synctest.Wait()
	seen := failures.all()
	require.Len(t, seen, 1)
	require.ErrorIs(t, seen[0].err, ErrFailed)
	require.ErrorIs(t, seen[0].err, config.ErrValidation)
	require.EqualError(t, seen[0].err, "config reload: config validation: panicked while validating")
	assert.Equal(t, "ok", r.Config().Mode)
	stats := r.Stats()
	assert.Equal(t, uint64(1), stats.Failures)
	require.NotNil(t, stats.LastError)
	assert.Equal(t, config.KindValidation, stats.LastError.Kind)

	source.edit(map[string]any{"mode": "strict", "limits": map[string]any{"requests": 5}})
	r.SourceChanged()
	synctest.Wait()
	assert.Equal(t, "strict", r.Config().Mode, "Run outlived the panic and applied the next edit")
	assert.Equal(t, 100, r.Config().Limits["requests"])
	stopRun(t, r, done)
}

// A reloader's first load is not recovered: a process that cannot validate
// the config it starts with does not start.
func TestNew_PanicInTheFirstLoadIsNotRecovered(t *testing.T) {
	source := newEditedSource(map[string]any{"mode": "strict"})
	loader := config.NewLoader[strictSettings](config.WithOverrideProvider(source.provider(t), nil))
	assert.Panics(t, func() {
		_, _ = New(t.Context(), loader, configtest.DiscardLogger())
	})
}

// quoted is what the caller's code below panics with: a value it was handed,
// which the reload's error and log entry must not repeat.
const quoted = "the-value-the-panic-quoted"

// editSettings is the config most of the callbacks below are handed.
type editSettings struct {
	Mode string `config:"mode" default:"ok"`
	Port int    `config:"port" default:"8080"`
}

// level is a field type of the caller's that decodes itself.
type level string

func (l *level) UnmarshalText(text []byte) error {
	if string(text) == "strict" {
		panic("no level named " + quoted)
	}
	*l = level(text)
	return nil
}

type levelSettings struct {
	Level level `config:"level" default:"info"`
}

// backend is an element type whose SetDefaults runs for each entry a source
// creates, and writes to a map nothing has made.
type backend struct {
	Host   string            `config:"host"`
	Labels map[string]string `config:"labels"`
}

func (b *backend) SetDefaults() {
	b.Labels["origin"] = quoted
}

type backendSettings struct {
	Backends map[string]backend `config:"backends"`
}

// strictValidator is a WithValidator validator that panics over one value.
type strictValidator struct{}

func (strictValidator) Struct(v any) error {
	cfg, ok := v.(*editSettings)
	if ok && cfg.Mode == "strict" {
		panic("cannot check " + quoted)
	}
	return nil
}

// refusedReload is what a reload that panicked left behind.
type refusedReload struct {
	err error
	// entry is the one Error entry the load logged.
	entry map[string]any
}

// reloadEdited loads a T with opts through a reloader, edits its sources and
// reloads by hand. It holds what every refused reload keeps: the config and
// its generation, one failure counted and reported, and one log entry with a
// stack, none of them repeating what the panic quoted.
func reloadEdited[T any](t *testing.T, edit func(), opts ...config.Option) refusedReload {
	t.Helper()
	var logs jsonLog
	opts = append(opts, config.WithLogger(logs.logger()))
	loader := config.NewLoader[T](opts...)
	var failures reloadFailures
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), failures.option())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })
	live := r.Config()

	edit()
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	assert.NotContains(t, err.Error(), quoted)
	assert.Same(t, live, r.Config(), "the config in use stays")
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	stats := r.Stats()
	assert.Equal(t, uint64(1), stats.Failures)
	assert.Equal(t, config.Diagnose(err), stats.LastError, "LastError carries the failure's category")
	seen := failures.all()
	require.Len(t, seen, 1)
	assert.Equal(t, err, seen[0].err)

	entries := logs.records(t, "ERROR")
	require.Len(t, entries, 1)
	assert.Equal(t, "config reload panicked", entries[0]["msg"])
	assert.Contains(t, entries[0]["stack"], "source_panic_test.go", "the stack locates the panic")
	assert.NotContains(t, logs.buf.String(), quoted)
	refused := refusedReload{err: err, entry: entries[0]}
	return refused
}

// A panic in any code of the caller's that a reload runs fails that reload,
// under the category an error from the same stage carries, and names the
// stage. The first row is the manual half of the ticket's reproduction.
func TestReload_PanicInTheCallersCodeFailsTheReload(t *testing.T) {
	panics := func(what string) { panic(what + " " + quoted) }
	tests := []struct {
		name     string
		reload   func(t *testing.T) refusedReload
		category error
		text     string
		stage    string
	}{
		{
			name: "the Validate method",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[strictSettings](t,
					func() { source.edit(map[string]any{"mode": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while validating",
			stage:    "validating",
		},
		{
			name: "a WithValidator validator",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"mode": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil),
					config.WithValidator(strictValidator{}))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while validating",
			stage:    "validating",
		},
		{
			name: "a post-load hook",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"mode": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil),
					config.WithPostLoad(func(_ context.Context, cfg *editSettings) error {
						if cfg.Mode == "strict" {
							panics("cannot normalize")
						}
						return nil
					}))
				return refused
			},
			category: config.ErrPostLoad,
			text:     "config reload: config post-load hook: panicked while running hook 0",
			stage:    "running hook 0",
		},
		{
			name: "a decode hook",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"mode": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil),
					config.WithDecodeHook(func(_, _ reflect.Type, data any) (any, error) {
						if data == "strict" {
							panics("cannot convert")
						}
						return data, nil
					}))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while decoding",
			stage:    "decoding",
		},
		{
			name: "an UnmarshalText of the caller's",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"level": "debug"})
				refused := reloadEdited[levelSettings](t,
					func() { source.edit(map[string]any{"level": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while decoding",
			stage:    "decoding",
		},
		{
			name: "SetDefaults",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{})
				refused := reloadEdited[backendSettings](t,
					func() {
						source.edit(map[string]any{"backends": map[string]any{"a": map[string]any{"host": "a.internal"}}})
					},
					config.WithOverrideProvider(source.provider(t), nil))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while setting defaults",
			stage:    "setting defaults",
		},
		{
			name: "a WithUnknownKeys handler",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"mode": "ok", "mod": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil),
					config.WithUnknownKeys(func(context.Context, *config.UnknownKeysError) error {
						panics("cannot report")
						return nil
					}))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while checking for unknown keys",
			stage:    "checking for unknown keys",
		},
		{
			name: "a WithUnknownEntries report",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"mode": "ok"})
				report := config.WithUnknownEntries(func(_ context.Context, unknown []config.UnknownKey) error {
					if len(unknown) > 0 {
						panics("cannot report")
					}
					return nil
				})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"mode": "ok", "mod": "strict"}) },
					config.WithOverrideProvider(source.provider(t), nil, report))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while checking for unknown keys",
			stage:    "checking for unknown keys",
		},
		{
			name: "a WithInvalidEntries report",
			reload: func(t *testing.T) refusedReload {
				source := newEditedSource(map[string]any{"port": 9000})
				report := config.WithInvalidEntries(func(_ context.Context, invalid []config.KeyError) error {
					if len(invalid) > 0 {
						panics("cannot report")
					}
					return nil
				})
				refused := reloadEdited[editSettings](t,
					func() { source.edit(map[string]any{"port": "many"}) },
					config.WithOverrideProvider(source.provider(t), nil, report))
				return refused
			},
			category: config.ErrSource,
			text:     "config reload: config source: panicked while reporting invalid entries",
			stage:    "reporting invalid entries",
		},
		{
			name: "a WithShadowedInputs handler",
			reload: func(t *testing.T) refusedReload {
				base := newEditedSource(map[string]any{})
				override := newEditedSource(map[string]any{"mode": "ok"})
				refused := reloadEdited[editSettings](t,
					func() { base.edit(map[string]any{"mode": "strict"}) },
					config.WithBaseProvider(base.provider(t), nil),
					config.WithOverrideProvider(override.provider(t), nil),
					config.WithShadowedInputs(func(context.Context, *config.ShadowedInputsError) error {
						panics("cannot report")
						return nil
					}))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while reporting shadowed inputs",
			stage:    "reporting shadowed inputs",
		},
		{
			name: "a WithVariableFilter predicate",
			reload: func(t *testing.T) refusedReload {
				environ := []string{"APP_MODE=ok"}
				refused := reloadEdited[editSettings](t,
					func() { environ = []string{"APP_MODE=ok", "APP_MOD=strict"} },
					config.WithEnvPrefix("APP"),
					config.WithEnviron(func() []string { return environ }),
					config.WithVariableFilter(func(string) bool {
						panics("cannot claim")
						return false
					}))
				return refused
			},
			category: config.ErrValidation,
			text:     "config reload: config validation: panicked while checking for unknown keys",
			stage:    "checking for unknown keys",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refused := tt.reload(t)
			require.ErrorIs(t, refused.err, tt.category)
			require.EqualError(t, refused.err, tt.text)
			assert.Equal(t, tt.stage, refused.entry["stage"])
		})
	}
}
