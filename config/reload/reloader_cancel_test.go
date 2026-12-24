package reload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reload whose context ends — before it starts, or inside a post-load hook
// that then returns nil — publishes nothing, counts as no attempt and fires no
// callback.
func TestReload_CancelledContextPublishesNothing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	write := func(port string) {
		err := os.WriteFile(file, []byte("port: "+port+"\n"), 0o644)
		if err != nil {
			t.Fatal(err)
		}
	}
	write("9000")
	var cancelInHook context.CancelFunc
	callbacks := 0
	loader := config.NewLoader[configtest.ListenConfig](
		config.WithFile(file),
		config.WithSkipValidation(),
		config.WithPostLoad(func(context.Context, *configtest.ListenConfig) error {
			if cancelInHook != nil {
				cancelInHook()
			}
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger(), WithOnSuccess(func(_ context.Context, ev Event[configtest.ListenConfig]) { callbacks++ }))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop(context.Background())
	write("9001")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = r.Reload(cancelled)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrFailed) {
		t.Fatalf("Reload with a cancelled context = %v, want context.Canceled and not ErrFailed", err)
	}

	hookCtx, cancel := context.WithCancel(context.Background())
	cancelInHook = cancel
	_, err = r.Reload(hookCtx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Reload cancelled inside the post-load hook = %v, want context.Canceled", err)
	}
	cancelInHook = nil

	got := r.Config().Port
	if got != 9000 {
		t.Errorf("an abandoned reload published port %d", got)
	}
	s := r.Stats()
	if s.Attempts != 0 || callbacks != 0 {
		t.Errorf("abandoned reloads counted %d attempts and fired %d callbacks", s.Attempts, callbacks)
	}
}

// stageCounts counts the calls a load makes into the caller's code.
type stageCounts struct {
	base, environ, override, decodeHook, secrets, postLoad, validator int
}

type cancelCfg struct {
	Port int `config:"port"`
}

type countingValidator struct{ calls *int }

func (v countingValidator) Struct(any) error { *v.calls++; return nil }

// stagedOptions builds a load that touches every caller-supplied stage,
// counting each call, and runs midway when the base provider reads.
func stagedOptions[T any](t *testing.T, n *stageCounts, midway func()) []config.Option {
	t.Helper()
	provider := func(count *int, data map[string]any, then func()) config.ContextProvider {
		p, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
			*count++
			if then != nil {
				then()
			}
			return data, nil
		}, "")
		require.NoError(t, err)
		return p
	}
	opts := []config.Option{
		config.WithBaseProvider(provider(&n.base, map[string]any{"port": 1}, midway), nil),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			n.environ++
			environ := []string{"APP_PORT=2"}
			return environ
		}),
		config.WithOverrideProvider(provider(&n.override, map[string]any{"port": 3}, nil), nil),
		config.WithDecodeHook(func(from, to reflect.Type, data any) (any, error) { n.decodeHook++; return data, nil }),
		config.WithSecretPopulator(func(context.Context, any) error { n.secrets++; return nil }),
		config.WithPostLoad(func(context.Context, *T) error { n.postLoad++; return nil }),
		config.WithValidator(countingValidator{&n.validator}),
	}
	return opts
}

var errShutdown = errors.New("shutting down")

// A reloader whose construction context has ended, or ends while the first
// config loads, is not built: its loader does not run, or what it returns
// is neither applied nor published. A live context publishes generation 1.
func TestNewReloader_EndedContextPublishesNothing(t *testing.T) {
	applied := 0
	applier := WithApplier(Applier[cancelCfg]{Name: "port", Prefixes: []string{"port"}, ApplyInitial: true,
		Apply: func(context.Context, ApplyEvent[cancelCfg]) (ApplyResult, error) {
			applied++
			return ApplyResult{}, nil
		}})
	ended, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)

	loads := 0
	load := func(context.Context) (*cancelCfg, error) {
		loads++
		cfg := &cancelCfg{Port: 1}
		return cfg, nil
	}
	r, err := NewFunc(ended, load, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r)
	assert.Zero(t, loads)

	var n stageCounts
	loader := config.NewLoader[cancelCfg](stagedOptions[cancelCfg](t, &n, nil)...)
	built, err := New(ended, loader, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, built)
	assert.Equal(t, stageCounts{}, n)

	midway, cancel := context.WithCancelCause(context.Background())
	r, err = NewFunc(midway, func(context.Context) (*cancelCfg, error) {
		cancel(errShutdown)
		cfg := &cancelCfg{Port: 1}
		return cfg, nil
	}, configtest.DiscardLogger(), applier)
	require.ErrorIs(t, err, errShutdown)
	require.NotErrorIs(t, err, ErrFailed)
	assert.Nil(t, r)
	assert.Zero(t, applied, "a candidate loaded as the context ended is not applied")

	midway, cancel = context.WithCancelCause(context.Background())
	stopping := WithApplier(Applier[cancelCfg]{Name: "first", Prefixes: []string{"port"}, ApplyInitial: true,
		Apply: func(context.Context, ApplyEvent[cancelCfg]) (ApplyResult, error) {
			cancel(errShutdown)
			return ApplyResult{}, nil
		}})
	r, err = NewFunc(midway, load, configtest.DiscardLogger(), stopping)
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r, "applied as the context ended, still not published")
	var abandoned *AbandonedApplyError
	require.ErrorAs(t, err, &abandoned)
	assert.Equal(t, []string{"first"}, abandoned.Applied, "the applier that applied it is named for rollback")
	require.ErrorContains(t, err, "after appliers first applied it")

	type twoKeys struct {
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	midway, cancel = context.WithCancelCause(context.Background())
	later := 0
	r2, err := NewFunc(midway, func(context.Context) (*twoKeys, error) {
		cfg := &twoKeys{Port: 1, Host: "h"}
		return cfg, nil
	}, configtest.DiscardLogger(),
		WithApplier(Applier[twoKeys]{Name: "ports", Prefixes: []string{"port"}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[twoKeys]) (ApplyResult, error) {
				cancel(errShutdown)
				return ApplyResult{}, nil
			}}),
		WithApplier(Applier[twoKeys]{Name: "hosts", Prefixes: []string{"host"}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[twoKeys]) (ApplyResult, error) {
				later++
				return ApplyResult{}, nil
			}}))
	require.ErrorIs(t, err, errShutdown)
	assert.Nil(t, r2)
	assert.Zero(t, later, "no applier starts once the context ends")
	require.ErrorAs(t, err, &abandoned)
	assert.Equal(t, []string{"ports"}, abandoned.Applied)

	r, err = NewFunc(t.Context(), load, configtest.DiscardLogger(), applier)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	assert.Equal(t, 1, r.Config().Port)
	assert.Equal(t, 1, applied)
	assert.Zero(t, r.Stats().Attempts, "the first load is not a reload")
}

// An ApplyInitial applier that fails as the context ends leaves the first
// load abandoned, not merely unapplied: the error wraps why the context
// ended and names the appliers that did apply it for rollback, beside the
// failures. Nothing was published, and neither part says otherwise.
func TestNewReloader_ApplierFailingAsTheContextEndsIsAbandoned(t *testing.T) {
	type keys struct {
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	loader := func(context.Context) (*keys, error) {
		cfg := &keys{Port: 1, Host: "h"}
		return cfg, nil
	}
	applier := func(name, prefix string, apply func() error) Option {
		applier := WithApplier(Applier[keys]{Name: name, Prefixes: []string{prefix}, ApplyInitial: true,
			Apply: func(context.Context, ApplyEvent[keys]) (ApplyResult, error) {
				err := apply()
				return ApplyResult{}, err
			}})
		return applier
	}
	for _, tc := range []struct {
		name    string
		applied string
		failed  string
		build   func(cancel context.CancelCauseFunc) []Option
	}{
		{"the last fails as it ends the context", "ports", "hosts", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				applier("ports", "port", func() error { return nil }),
				applier("hosts", "host", func() error {
					cancel(errShutdown)
					err := errors.New("host sink closed")
					return err
				}),
			}
			return opts
		}},
		{"an earlier one failed, the last ends the context", "hosts", "ports", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				applier("ports", "port", func() error {
					err := errors.New("port sink closed")
					return err
				}),
				applier("hosts", "host", func() error { cancel(errShutdown); return nil }),
			}
			return opts
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			r, err := NewFunc(ctx, loader, configtest.DiscardLogger(), tc.build(cancel)...)
			assert.Nil(t, r)
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorIs(t, err, errShutdown)
			require.NotErrorIs(t, err, ErrFailed)
			var abandoned *AbandonedApplyError
			require.ErrorAs(t, err, &abandoned)
			assert.Equal(t, []string{tc.applied}, abandoned.Applied)
			require.ErrorIs(t, err, ErrApply)
			var failed *ApplyError
			require.ErrorAs(t, err, &failed)
			require.Len(t, failed.Failures, 1)
			assert.Equal(t, tc.failed, failed.Failures[0].Applier)
			assert.True(t, failed.Initial)
			assert.Contains(t, err.Error(), "sink closed")
			assert.NotContains(t, err.Error(), "configuration published")
		})
	}
}
