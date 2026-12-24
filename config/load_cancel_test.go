package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stageCounts counts the calls a load makes into the caller's code.
type stageCounts struct {
	base, environ, override, decodeHook, secrets, postLoad, validator int
}

type cancelCfg struct {
	Port int `config:"port"`
}

// cancelDefaultedCfg records in the config it loads that its Defaulter ran.
type cancelDefaultedCfg struct {
	Port      int  `config:"port"`
	Defaulted bool `config:"defaulted"`
}

func (c *cancelDefaultedCfg) SetDefaults() { c.Defaulted = true }

// cancelUncalledDefaulterCfg has a Defaulter a load must not call.
type cancelUncalledDefaulterCfg struct {
	Port int `config:"port"`
}

func (c *cancelUncalledDefaulterCfg) SetDefaults() { panic("SetDefaults ran on an ended context") }

type countingValidator struct{ calls *int }

func (v countingValidator) Struct(any) error { *v.calls++; return nil }

// stagedOptions builds a load that touches every caller-supplied stage,
// counting each call, and runs midway when the base provider reads.
func stagedOptions[T any](t *testing.T, n *stageCounts, midway func()) []Option {
	t.Helper()
	provider := func(count *int, data map[string]any, then func()) ContextProvider {
		p, err := NewMapProvider(func(context.Context) (map[string]any, error) {
			*count++
			if then != nil {
				then()
			}
			return data, nil
		}, "")
		require.NoError(t, err)
		return p
	}
	opts := []Option{
		WithBaseProvider(provider(&n.base, map[string]any{"port": 1}, midway), nil),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			n.environ++
			environ := []string{"APP_PORT=2"}
			return environ
		}),
		WithOverrideProvider(provider(&n.override, map[string]any{"port": 3}, nil), nil),
		WithDecodeHook(func(from, to reflect.Type, data any) (any, error) { n.decodeHook++; return data, nil }),
		WithSecretPopulator(func(context.Context, any) error { n.secrets++; return nil }),
		WithPostLoad(func(context.Context, *T) error { n.postLoad++; return nil }),
		WithValidator(countingValidator{&n.validator}),
	}
	return opts
}

var errShutdown = errors.New("shutting down")

// A load whose context has ended runs nothing of the caller's and reports
// the cancellation with its cause; one that ends while a source is read
// runs no later stage. A live context runs every stage.
func TestLoad_EndedContextRunsNoFurtherStage(t *testing.T) {
	ended, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)

	var n stageCounts
	var err error
	require.NotPanics(t, func() {
		_, err = Load[cancelUncalledDefaulterCfg](ended, stagedOptions[cancelUncalledDefaulterCfg](t, &n, nil)...)
	}, "the Defaulter is not called")
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)

	_, err = Decode[cancelCfg](ended, map[string]any{"port": 1}, stagedOptions[cancelCfg](t, &n, nil)...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)
	_, err = LoadSnapshot[cancelCfg](ended, stagedOptions[cancelCfg](t, &n, nil)...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)

	midway, cancel := context.WithCancelCause(context.Background())
	_, err = Load[cancelCfg](midway, stagedOptions[cancelCfg](t, &n, func() { cancel(errShutdown) })...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{base: 1}, n, "the provider already running finishes; nothing after it starts")

	n = stageCounts{}
	got, err := Load[cancelDefaultedCfg](t.Context(), stagedOptions[cancelDefaultedCfg](t, &n, nil)...)
	require.NoError(t, err)
	assert.Equal(t, 3, got.Port)
	assert.True(t, got.Defaulted, "the Defaulter ran")
	assert.Equal(t, 1, n.base)
	assert.Equal(t, 1, n.environ)
	assert.Equal(t, 1, n.override)
	assert.Positive(t, n.decodeHook)
	assert.Equal(t, 1, n.secrets)
	assert.Equal(t, 1, n.postLoad)
	assert.Equal(t, 1, n.validator)
}

// cancellingParser parses every file to port 1, counting the files, and
// ends the load's context on the first.
type cancellingParser struct {
	calls  *int
	cancel func()
}

func (p cancellingParser) Unmarshal([]byte) (map[string]any, error) {
	*p.calls++
	p.cancel()
	data := map[string]any{"port": 1}
	return data, nil
}

func (p cancellingParser) Marshal(map[string]any) ([]byte, error) { return nil, nil }

// A load whose context ends while one config file parses parses no other:
// a parser is the caller's code.
func TestLoad_EndedContextParsesNoFurtherFile(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"a.cfg", "b.cfg"} {
		f := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(f, []byte("port"), 0o600))
		files = append(files, f)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	calls := 0
	parser := cancellingParser{calls: &calls, cancel: func() { cancel(errShutdown) }}
	_, err := Load[cancelCfg](ctx, WithFileParser(".cfg", parser), WithFiles(files...), WithSkipValidation())
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, 1, calls)
}

// A load whose context ends while a decode hook runs calls no variable
// filter, which is the caller's code too.
func TestLoad_EndedContextCallsNoVariableFilter(t *testing.T) {
	filtered := 0
	opts := func(hook func()) []Option {
		options := []Option{
			WithEnvPrefix("APP"),
			WithEnviron(func() []string {
				environ := []string{"APP_PORT=2", "APP_UNCLAIMED=1"}
				return environ
			}),
			WithDecodeHook(func(_, _ reflect.Type, data any) (any, error) { hook(); return data, nil }),
			WithVariableFilter(func(string) bool { filtered++; return true }),
			WithSkipValidation(),
		}
		return options
	}
	got, err := Load[cancelCfg](t.Context(), opts(func() {})...)
	require.NoError(t, err)
	assert.Equal(t, 2, got.Port)
	require.Equal(t, 1, filtered, "a live load asks the filter about the unmatched variable")

	filtered = 0
	ctx, cancel := context.WithCancelCause(context.Background())
	_, err = Load[cancelCfg](ctx, opts(func() { cancel(errShutdown) })...)
	require.ErrorIs(t, err, errShutdown)
	assert.Zero(t, filtered)
}
