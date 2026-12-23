package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// softDeletedSecret reads a KV v2 response as koanf's vault provider does,
// asserting its data map without a check: a read of a soft-deleted latest
// version answers {"data": null} and panics there.
type softDeletedSecret struct {
	deleted atomic.Bool
}

func (s *softDeletedSecret) response() map[string]any {
	if s.deleted.Load() {
		deleted := map[string]any{"data": nil}
		return deleted
	}
	live := map[string]any{"data": map[string]any{"a": "remote"}}
	return live
}

func (s *softDeletedSecret) Read() (map[string]any, error) {
	data := s.response()["data"].(map[string]any)
	return data, nil
}

func (s *softDeletedSecret) ReadBytes() ([]byte, error) {
	data := s.response()["data"].(map[string]any)
	b, err := json.Marshal(data)
	return b, err
}

func (s *softDeletedSecret) ReadWithOrigins(context.Context) (map[string]any, map[string]Source, error) {
	data := s.response()["data"].(map[string]any)
	return data, nil, nil
}

// quotingParser panics with the bytes it was given, as a parser's message
// may quote the source.
type quotingParser struct{}

func (quotingParser) Unmarshal(b []byte) (map[string]any, error) {
	panic("unexpected token in " + string(b))
}

func (quotingParser) Marshal(map[string]any) ([]byte, error) {
	err := errors.New("quotingParser: Unmarshal only")
	return nil, err
}

// bytesOf is a provider that returns b for a parser.
type bytesOf []byte

func (b bytesOf) ReadBytes() ([]byte, error) { return b, nil }

func (bytesOf) Read() (map[string]any, error) {
	err := errors.New("bytesOf: ReadBytes only")
	return nil, err
}

// panicLog is the "config source panicked" entry logs holds, decoded.
func panicLog(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry["msg"] == "config source panicked" {
			return entry
		}
	}
	t.Fatalf("no config source panicked entry in %s", logs.String())
	return nil
}

// A read that panics fails the load with its stage's error and the panic's
// value, and logs where it was raised. A parser's panic is a rejection of
// the bytes, its value kept out of the message as a parser's message is.
func TestLoad_SourcePanicFailsTheLoad(t *testing.T) {
	deleted := &softDeletedSecret{}
	deleted.deleted.Store(true)
	confFile := filepath.Join(t.TempDir(), "app.conf")
	require.NoError(t, os.WriteFile(confFile, []byte("password: hunter2"), 0o600))

	tests := []struct {
		name     string
		load     func(ctx context.Context, opts ...Option) error
		opts     []Option
		want     error
		source   string
		parse    bool   // the panic is a parser's, its value hidden
		stackFn  string // a function the logged stack passes through
		valueErr string // what the panic's value reads as, when shown
	}{
		{
			name:     "base provider Read",
			opts:     []Option{WithBaseProvider(deleted, nil)},
			want:     ErrSource,
			source:   "base provider 0",
			stackFn:  "(*softDeletedSecret).Read",
			valueErr: "interface conversion",
		},
		{
			name:     "override provider ReadBytes",
			opts:     []Option{WithOverrideProvider(deleted, quotingParser{})},
			want:     ErrSource,
			source:   "override provider 0",
			stackFn:  "(*softDeletedSecret).ReadBytes",
			valueErr: "interface conversion",
		},
		{
			name: "origin provider ReadWithOrigins",
			load: func(ctx context.Context, opts ...Option) error {
				_, err := LoadSnapshot[layered](ctx, opts...)
				return err
			},
			opts:     []Option{WithBaseProvider(deleted, nil)},
			want:     ErrSource,
			source:   "base provider 0",
			stackFn:  "(*softDeletedSecret).ReadWithOrigins",
			valueErr: "interface conversion",
		},
		{
			name:    "provider parser",
			opts:    []Option{WithBaseProvider(bytesOf("password: hunter2"), quotingParser{})},
			want:    ErrSource,
			source:  "base provider 0",
			parse:   true,
			stackFn: "quotingParser.Unmarshal",
		},
		{
			name:    "file parser",
			opts:    []Option{WithFile(confFile), WithFileParser(".conf", quotingParser{})},
			want:    ErrFileParse,
			source:  confFile,
			parse:   true,
			stackFn: "quotingParser.Unmarshal",
		},
		{
			name: "entries",
			opts: []Option{WithOverrideEntries(func(context.Context) (map[string]any, error) {
				panic("store answered nothing")
			})},
			want:     ErrSource,
			source:   "override provider 0",
			stackFn:  "TestLoad_SourcePanicFailsTheLoad",
			valueErr: "store answered nothing",
		},
		{
			name: "environ",
			opts: []Option{WithEnvPrefix("APP"), WithEnviron(func() []string {
				panic("no environment")
			})},
			want:     ErrSource,
			source:   "env APP_*",
			stackFn:  "TestLoad_SourcePanicFailsTheLoad",
			valueErr: "no environment",
		},
		{
			name: "secret populator",
			opts: []Option{WithSecretPopulator(func(context.Context, any) error {
				panic("secret store answered nothing")
			})},
			want:     ErrSecretProvider,
			source:   "secret populator",
			stackFn:  "TestLoad_SourcePanicFailsTheLoad",
			valueErr: "secret store answered nothing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			opts := append([]Option{WithLogger(logger), WithSkipValidation()}, tt.opts...)
			load := tt.load
			if load == nil {
				load = func(ctx context.Context, opts ...Option) error {
					_, err := Load[layered](ctx, opts...)
					return err
				}
			}

			err := load(t.Context(), opts...)
			require.ErrorIs(t, err, tt.want)
			if tt.parse {
				var pe *ParseError
				require.ErrorAs(t, err, &pe)
				assert.Equal(t, tt.source, pe.Source)
				assert.NotContains(t, err.Error(), "hunter2")
				assert.Contains(t, pe.Err.Error(), "panicked")
			} else {
				assert.Contains(t, err.Error(), "panicked: "+tt.valueErr)
			}

			entry := panicLog(t, &logs)
			assert.Equal(t, "ERROR", entry["level"])
			assert.Equal(t, tt.source, entry["source"])
			stack, ok := entry["stack"].(string)
			require.True(t, ok, "the entry has no stack")
			assert.Contains(t, stack, tt.stackFn)
			assert.NotContains(t, logs.String(), "hunter2")
		})
	}
}

// A reload whose source panics fails, as ErrSource, and the config already
// live stays live; the next read that succeeds publishes.
func TestReloader_SourcePanicKeepsTheLiveConfig(t *testing.T) {
	secret := &softDeletedSecret{}
	r, err := NewReloader[layered](t.Context(), []Option{
		WithBaseProvider(secret, nil),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithSkipValidation(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })
	require.Equal(t, "remote", r.Config().A)

	secret.deleted.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrReload)
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "panicked")
	assert.Equal(t, "remote", r.Config().A)
	assert.Equal(t, uint64(1), r.Snapshot().Generation)
	assert.Equal(t, uint64(1), r.Stats().Failures)

	secret.deleted.Store(false)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "remote", r.Config().A)
}

// A NewReloaderFunc loader that panics fails that reload as ErrSource, and
// keeps the config live; its own errors pass through as they are.
func TestReloaderFunc_LoadPanicKeepsTheLiveConfig(t *testing.T) {
	var panics atomic.Bool
	errStore := errors.New("store unreachable")
	var fails atomic.Bool
	load := func(context.Context) (*portCfg, error) {
		if panics.Load() {
			var data map[string]any
			port := data["port"].(int)
			cfg := &portCfg{Port: port}
			return cfg, nil
		}
		if fails.Load() {
			return nil, errStore
		}
		cfg := &portCfg{Port: 9000}
		return cfg, nil
	}
	var logs bytes.Buffer
	r, err := NewReloaderFunc(t.Context(), load, WithReloadLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })

	panics.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "the loader panicked: interface conversion")
	assert.Equal(t, 9000, r.Config().Port)
	entry := panicLog(t, &logs)
	assert.Equal(t, "the reloader's load function", entry["source"])

	panics.Store(false)
	fails.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, errStore)
	require.NotErrorIs(t, err, ErrSource)
	assert.Equal(t, 9000, r.Config().Port)
}
