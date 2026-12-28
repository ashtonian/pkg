//go:build unix

package reload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A reloader whose config path is a pipe reads it once for each load and
// never reports it changed: neither the load nor the watch keeps a digest of
// it, and the watch does not open it to look.
func TestReloader_ConfigPathThatIsAPipeIsNotReportedChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	go func() {
		w, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		_, _ = w.WriteString("port: 9001\n")
		_ = w.Close()
	}()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.Equal(t, 9001, r.Config().Port)

	// A check that opened the pipe is let go here, so that the test fails
	// instead of hanging.
	free := time.AfterFunc(10*time.Second, func() {
		w, openErr := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if openErr == nil {
			_ = w.Close()
		}
	})
	defer free.Stop()
	changed, isChanged := r.changedSinceLoad()
	assert.False(t, isChanged, "reported %s changed", changed)
}

// A reload that runs out of time waiting for a pipe leaves its read to the
// next one, so what a slow writer delivers in between is loaded whole.
func TestReloader_ReloadTakesOverAPipeAnEarlierOneGaveUpOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	deliver := func(file string) error {
		w, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = w.WriteString(file)
		if err != nil {
			return err
		}
		err = w.Close()
		return err
	}
	delivered := make(chan error, 1)
	go func() { delivered <- deliver("port: 9001\n") }()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.NoError(t, <-delivered)

	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
		_, err = r.Reload(ctx)
		cancel()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 9001, r.Config().Port)
	}

	require.NoError(t, deliver("port: 9002\n"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = r.Reload(ctx)
	require.NoError(t, err)
	assert.Equal(t, 9002, r.Config().Port)
}

// A daemon started with --config <(cmd) reloads its other sources and keeps
// the file's keys: the pipe is spent by then, and an empty file in its place
// would put them back to their defaults.
func TestReloader_ReloadKeepsAFileReadFromAPipe(t *testing.T) {
	type settings struct {
		Mode  string `config:"mode" default:"ephemeral"`
		Level string `config:"level" default:"warn"`
	}
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	_, err = w.WriteString("mode: durable\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())

	level := "info"
	store, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		stored := map[string]any{"level": level}
		return stored, nil
	}, ".")
	require.NoError(t, err)
	path := fmt.Sprintf("/dev/fd/%d", r.Fd())
	var logs jsonLog
	loader := config.NewLoader[settings](
		config.WithBaseProvider(store, nil),
		config.WithRequiredFile(path),
		config.WithLogger(logs.logger()),
	)
	reloader, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.Equal(t, settings{Mode: "durable", Level: "info"}, *reloader.Config())
	require.Empty(t, logs.records(t, "WARN"))

	for _, next := range []string{"debug", "error"} {
		level = next
		_, err = reloader.Reload(t.Context())
		require.NoError(t, err)
		assert.Equal(t, settings{Mode: "durable", Level: next}, *reloader.Config())
	}

	// Every later reload finds the pipe spent as well; a poll would repeat it.
	warnings := logs.records(t, "WARN")
	require.Len(t, warnings, 1)
	assert.Equal(t, "config file pipe yielded nothing; keeping what it held", warnings[0]["msg"])
	assert.Equal(t, path, warnings[0]["path"])
}

// A daemon that loads --config <(cmd) itself, to build the reloader's options
// from the config, hands that load to NewFrom: each source is read once
// before the first reload, and reloads keep the file's keys. New would load
// again and find the pipe spent.
func TestNewFrom_StartsFromALoadThatReadAPipe(t *testing.T) {
	type settings struct {
		Mode  string `config:"mode" default:"ephemeral"`
		Level string `config:"level" default:"warn"`
	}
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	_, err = w.WriteString("mode: durable\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())

	reads := 0
	level := "info"
	store, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		reads++
		stored := map[string]any{"level": level}
		return stored, nil
	}, ".")
	require.NoError(t, err)
	path := fmt.Sprintf("/dev/fd/%d", r.Fd())
	loader := config.NewLoader[settings](config.WithBaseProvider(store, nil), config.WithRequiredFile(path))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	reloader, err := NewFrom(t.Context(), loaded, configtest.DiscardLogger())
	require.NoError(t, err)
	require.Equal(t, 1, reads, "NewFrom read a source the load had read")
	require.Equal(t, settings{Mode: "durable", Level: "info"}, *reloader.Config())

	level = "debug"
	_, err = reloader.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, settings{Mode: "durable", Level: "debug"}, *reloader.Config())
	assert.Equal(t, 2, reads)

	_, err = New(t.Context(), loader, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrFileRead)
}

// A named pipe can deliver again. A writer that opens it and sends nothing
// leaves the file as it was, and the next file it sends is loaded.
func TestReloader_NamedPipeDeliversAgainAfterYieldingNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	send := func(file string) <-chan error {
		sent := make(chan error, 1)
		go func() {
			w, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				sent <- err
				return
			}
			_, err = w.WriteString(file)
			closeErr := w.Close()
			sent <- errors.Join(err, closeErr)
		}()
		return sent
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	sent := send("port: 9001\n")
	var logs jsonLog
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(path), config.WithLogger(logs.logger()))
	r, err := New(ctx, loader, configtest.DiscardLogger())
	require.NoError(t, err)
	require.NoError(t, <-sent)
	require.Equal(t, 9001, r.Config().Port)

	// Each file the pipe delivers is reported kept once.
	for _, delivery := range []struct {
		file     string
		port     int
		warnings int
	}{{"", 9001, 1}, {"", 9001, 1}, {"port: 9002\n", 9002, 1}, {"", 9002, 2}} {
		sent = send(delivery.file)
		_, err = r.Reload(ctx)
		require.NoError(t, err)
		require.NoError(t, <-sent)
		assert.Equal(t, delivery.port, r.Config().Port)
		assert.Len(t, logs.records(t, "WARN"), delivery.warnings)
	}
}
