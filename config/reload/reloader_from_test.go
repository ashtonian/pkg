package reload

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// NewFrom publishes the load it is given and reads no source for it, so a
// source that changed since that load is a change at the first reload: the
// program runs what generation 1 holds.
func TestNewFrom_PublishesTheLoadWithoutReadingASource(t *testing.T) {
	type settings struct {
		Level string `config:"level" default:"warn"`
	}
	reads := 0
	level := "info"
	store, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		reads++
		stored := map[string]any{"level": level}
		return stored, nil
	}, ".")
	require.NoError(t, err)
	loader := config.NewLoader[settings](config.WithBaseProvider(store, nil))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	level = "debug" // edited before the reloader exists
	r, err := NewFrom(t.Context(), loaded, configtest.DiscardLogger())
	require.NoError(t, err)
	assert.Equal(t, 1, reads, "NewFrom read the source again")
	assert.Same(t, loaded.Snapshot.Config, r.Config())
	assert.EqualValues(t, 1, r.Snapshot().Generation)

	result, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, reads)
	assert.Equal(t, []string{"level"}, keysOf(result.Changes))
	assert.Equal(t, "debug", r.Config().Level)
	assert.Equal(t, "info", loaded.Snapshot.Config.Level, "the reloader changed the load it was given")
}

func TestNewFrom_RefusesWhatItCannotStartFrom(t *testing.T) {
	loader := config.NewLoader[configtest.PortConfig](config.WithSkipValidation())
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	tests := []struct {
		name   string
		loaded *config.Loaded[configtest.PortConfig]
		logger *slog.Logger
		opts   []Option
		want   string
	}{
		{name: "a nil Loaded", loaded: nil, logger: configtest.DiscardLogger(), want: "the Loaded is nil"},
		{name: "a Loaded no Loader returned", loaded: &config.Loaded[configtest.PortConfig]{}, logger: configtest.DiscardLogger(), want: "no Loader returned"},
		{name: "a nil logger", loaded: loaded, logger: nil, want: "logger is nil"},
		{name: "an option it cannot honour", loaded: loaded, logger: configtest.DiscardLogger(), opts: []Option{WithFileWatch(0)}, want: "no files to watch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewFrom(t.Context(), tt.loaded, tt.logger, tt.opts...)
			require.ErrorIs(t, err, config.ErrOption)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// An ApplyInitial applier applies the load NewFrom is given, as it applies
// New's first load.
func TestNewFrom_InitialAppliersApplyTheLoad(t *testing.T) {
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(configtest.WriteYAML(t, "port: 9000\n")), config.WithSkipValidation())
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	var applied []ApplyEvent[configtest.PortConfig]
	_, err = NewFrom(t.Context(), loaded, configtest.DiscardLogger(), WithApplier(Applier[configtest.PortConfig]{
		Name:         "listener",
		Prefixes:     []string{"port"},
		ApplyInitial: true,
		Apply: func(_ context.Context, ev ApplyEvent[configtest.PortConfig]) (ApplyResult, error) {
			applied = append(applied, ev)
			return ApplyResult{}, nil
		},
	}))
	require.NoError(t, err)
	require.Len(t, applied, 1)
	assert.Same(t, loaded.Snapshot.Config, applied[0].Desired)
	assert.EqualValues(t, 1, applied[0].Generation)
	assert.Equal(t, []string{"port"}, keysOf(applied[0].Changes))
}

// A config file changed after the program's load and before the watch exists
// sends no event. Arm finds it by comparing the file with what that load
// read, and Run publishes it with its keys.
func TestNewFrom_FileChangedSinceTheLoadIsReloaded(t *testing.T) {
	file := filepath.Join(configtest.RealTempDir(t), "config.yaml")
	configtest.WriteFile(t, file, "host: at-load\n")
	loader := config.NewLoader[configtest.ListenConfig](config.WithFile(file), config.WithSkipValidation())
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	configtest.WriteFile(t, file, "host: since-load\n")
	clk := clocktest.New()
	onReload, reloads := reloadEvents[configtest.ListenConfig]()
	r, err := NewFrom(t.Context(), loaded, configtest.DiscardLogger(), WithFileWatch(50*time.Millisecond), withClock(clk), onReload)
	require.NoError(t, err)
	require.Equal(t, "at-load", r.Config().Host, "generation 1 is the load the program runs")

	armReloader(t, r)
	runReloader(t, r)
	ev := recv(t, reloads, "the catch-up reload")
	assert.Equal(t, TriggerFileChange, ev.Trigger)
	assert.Equal(t, "since-load", ev.New.Host)
	assert.Equal(t, []string{"host"}, keysOf(ev.Result.Changes))
}

// The load NewFrom starts from kept no record of a file WithWatchedFiles
// adds, here one a secret populator reads, so a change to it since cannot be
// told from none. The watch reloads once as it starts, and compares the file
// from then on.
func TestNewFrom_WatchedFileTheLoadDidNotRecordIsReloadedOnce(t *testing.T) {
	type cfg struct {
		Host   string `config:"host"`
		Secret string `config:"-"`
	}
	tests := []struct {
		name    string
		rotated string // what the secret holds once the reloader exists
	}{
		{name: "changed since the load", rotated: "two"},
		{name: "unchanged since the load", rotated: "one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := configtest.RealTempDir(t)
			file, secret := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "secret")
			configtest.WriteFile(t, file, "host: h\n")
			configtest.WriteFile(t, secret, "one")
			loader := config.NewLoader[cfg](
				config.WithFile(file),
				config.WithSkipValidation(),
				config.WithSecretPopulator(func(_ context.Context, target any) error {
					b, err := os.ReadFile(secret)
					target.(*cfg).Secret = string(b)
					return err
				}),
			)
			loaded, err := loader.Load(t.Context())
			require.NoError(t, err)

			configtest.WriteFile(t, secret, tt.rotated)
			clk := clocktest.New()
			logs := newLogRecorder()
			onReload, reloads := reloadEvents[cfg]()
			r, err := NewFrom(t.Context(), loaded, slog.New(logs), WithWatchedFiles(secret), WithFileWatch(10*time.Millisecond), withClock(clk), onReload)
			require.NoError(t, err)
			require.Equal(t, "one", r.Config().Secret)

			armReloader(t, r)
			runReloader(t, r)
			ev := recv(t, reloads, "the reload as the watch starts")
			assert.Equal(t, tt.rotated, ev.New.Secret)
			logs.waitFor(t, "kept no record of this file")
			logs.waitFor(t, "config reloader started")
			assert.EqualValues(t, 1, r.Stats().Attempts, "the file is compared once a reload has read it")

			configtest.WriteFile(t, secret, "three")
			ev = clocktest.Receive(t, clk, reloads, "a reload after the secret file changed")
			assert.Equal(t, "three", ev.New.Secret)
		})
	}
}
