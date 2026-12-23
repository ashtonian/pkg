package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A caller's loader gets the whole lifecycle: an initial load, a swap only on
// success, the previous config kept on failure, callbacks and stats.
func TestNewReloaderFunc_SwapsOnlyOnSuccess(t *testing.T) {
	var next atomic.Int32
	next.Store(1)
	failing := errors.New("source unavailable")
	var fail atomic.Bool
	var swaps atomic.Int32
	r, err := NewReloaderFunc(t.Context(),
		func(context.Context) (*portCfg, error) {
			if fail.Load() {
				return nil, failing
			}
			cfg := &portCfg{Port: int(next.Add(1))}
			return cfg, nil
		},
		WithOnReloadSuccess(func(context.Context, ReloadEvent[portCfg]) { swaps.Add(1) }),
		WithReloadLogger(configtest.DiscardLogger()),
	)
	require.NoError(t, err)
	assert.Equal(t, 2, r.Config().Port)

	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 3, res.Snapshot.Config.Port)
	assert.Same(t, res.Snapshot.Config, r.Config())
	assert.Equal(t, uint64(2), res.Snapshot.Generation)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "port", res.Changes[0].Key)

	fail.Store(true)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrReload)
	require.ErrorIs(t, err, failing)
	assert.Equal(t, 3, r.Config().Port, "a failed reload keeps the previous config")
	assert.Equal(t, int32(1), swaps.Load())
	s := r.Stats()
	assert.Equal(t, uint64(2), s.Attempts)
	assert.Equal(t, uint64(1), s.Failures)
	require.NoError(t, r.Stop(t.Context()))
}

func TestNewReloaderFunc_InitialFailure(t *testing.T) {
	_, err := NewReloaderFunc(t.Context(), func(context.Context) (*portCfg, error) { return nil, os.ErrNotExist })
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = NewReloaderFunc(t.Context(), func(context.Context) (*portCfg, error) { return nil, nil })
	require.Error(t, err)
}

// The files a caller's loader reads are watched through WithWatchedFiles,
// and one changed after the load but before the watch armed is caught up.
func TestNewReloaderFunc_WatchesNamedFiles(t *testing.T) {
	file := filepath.Join(configtest.RealTempDir(t), "port")
	configtest.WriteFile(t, file, "1")
	readPort := func(context.Context) (*portCfg, error) {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		port := &portCfg{Port: len(strings.TrimSpace(string(b)))}
		return port, nil
	}
	clk := clocktest.New()
	onReload, reloads := reloadEvents[portCfg]()
	r, err := NewReloaderFunc(t.Context(), readPort,
		WithWatchedFiles(file), WithFileWatch(10*time.Millisecond), WithReloadLogger(configtest.DiscardLogger()), withClock(clk), onReload)
	require.NoError(t, err)

	configtest.WriteFile(t, file, "22") // before the watch exists
	armReloader(t, r)
	runReloader(t, r)
	ev := recv(t, reloads, "the catch-up reload")
	assert.Equal(t, TriggerFileChange, ev.Trigger)
	assert.Equal(t, 2, ev.New.Port)

	configtest.WriteFile(t, file, "333")
	ev = clocktest.Receive(t, clk, reloads, "the file-change reload")
	assert.Equal(t, 3, ev.New.Port)
}

// WithWatchedFiles adds files to a NewReloader's watch beyond its config
// files — here one a secret populator reads.
func TestNewReloader_WatchedFilesBeyondConfigFiles(t *testing.T) {
	dir := configtest.RealTempDir(t)
	file, secret := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "secret")
	configtest.WriteFile(t, file, "host: h\n")
	configtest.WriteFile(t, secret, "one")
	type cfg struct {
		Host   string `koanf:"host"`
		Secret string `koanf:"-"`
	}
	clk := clocktest.New()
	onReload, reloads := reloadEvents[cfg]()
	r, err := NewReloader[cfg](t.Context(),
		[]Option{
			WithFile(file), WithSkipValidation(), WithLogger(configtest.DiscardLogger()),
			WithSecretPopulator(func(_ context.Context, target any) error {
				b, err := os.ReadFile(secret)
				target.(*cfg).Secret = string(b)
				return err
			}),
		},
		WithWatchedFiles(secret), WithFileWatch(10*time.Millisecond), withClock(clk), onReload,
	)
	require.NoError(t, err)
	armReloader(t, r)
	runReloader(t, r)

	configtest.WriteFile(t, secret, "two")
	ev := clocktest.Receive(t, clk, reloads, "a reload after the secret file changed")
	assert.Equal(t, "two", ev.New.Secret)
}

func TestNewReloader_RefusesMisconfiguration(t *testing.T) {
	type other struct{}
	_, err := NewReloader[portCfg](t.Context(), []Option{WithSkipValidation()},
		WithOnReloadSuccess(func(context.Context, ReloadEvent[other]) {}))
	require.ErrorIs(t, err, ErrOption)
	assert.Contains(t, err.Error(), "WithOnReloadSuccess")

	_, err = NewReloader[portCfg](t.Context(), []Option{WithSkipValidation()}, WithFileWatch(0))
	require.ErrorIs(t, err, ErrOption)
	assert.Contains(t, err.Error(), "no files to watch")

	emptyConfig := func(context.Context) (*portCfg, error) {
		cfg := &portCfg{}
		return cfg, nil
	}
	_, err = NewReloaderFunc(t.Context(), emptyConfig, WithProvenance())
	require.ErrorIs(t, err, ErrOption)

	_, err = NewReloaderFunc(t.Context(), func(context.Context) (*portCfg, error) { return nil, nil })
	require.ErrorIs(t, err, ErrSource)
	assert.Equal(t, KindSource, Diagnose(err).Kind)
}
