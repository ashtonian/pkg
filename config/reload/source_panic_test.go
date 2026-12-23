package reload

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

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
		config.WithLogger(configtest.DiscardLogger()),
		config.WithSkipValidation(),
	)
	r, err := New(t.Context(), loader)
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
	r, err := NewFunc(t.Context(), load, WithLogger(logs.logger()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.WithoutCancel(t.Context())) })

	panics.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSource)
	assert.Contains(t, err.Error(), "the loader panicked: interface conversion")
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
