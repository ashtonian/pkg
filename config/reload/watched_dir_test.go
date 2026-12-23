package reload

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock/clocktest"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// publishVolume writes keys to the volume at mount as the kubelet does: a new
// timestamped directory, ..data renamed over to it, a link for each new key,
// and the directory it replaced removed.
func publishVolume(t *testing.T, mount, version string, keys map[string]string) {
	t.Helper()
	data := filepath.Join(mount, "..data")
	replaced, readlinkErr := os.Readlink(data)
	require.NoError(t, os.Mkdir(filepath.Join(mount, version), 0o755))
	for name, value := range keys {
		require.NoError(t, os.WriteFile(filepath.Join(mount, version, name), []byte(value), 0o600))
	}
	require.NoError(t, os.Symlink(version, data+"_tmp"))
	require.NoError(t, os.Rename(data+"_tmp", data))
	for name := range keys {
		link := filepath.Join(mount, name)
		_, err := os.Lstat(link)
		if err != nil {
			require.NoError(t, os.Symlink(filepath.Join("..data", name), link))
		}
	}
	if readlinkErr == nil {
		require.NoError(t, os.RemoveAll(filepath.Join(mount, replaced)))
	}
}

// volumeSource reads a volume's keys as a provider for one does: every file
// but the kubelet's own names.
func volumeSource(t *testing.T, mount string) config.Provider {
	t.Helper()
	provider, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		entries, err := os.ReadDir(mount)
		if err != nil {
			return nil, err
		}
		keys := map[string]any{}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "..") {
				continue
			}
			value, err := os.ReadFile(filepath.Join(mount, name))
			if err != nil {
				return nil, err
			}
			keys[name] = string(value)
			if name == "port" {
				port, err := strconv.Atoi(string(value))
				if err != nil {
					return nil, err
				}
				keys[name] = port
			}
		}
		return keys, nil
	}, "")
	require.NoError(t, err)
	return provider
}

// A watched directory covers the files in it, which its provider reads and
// no load reports: a volume rotated between the load and the watch, rotated
// under it, or given a key it did not have.
func TestWatchedDirectory_VolumeChangesReload(t *testing.T) {
	type harness struct {
		r       *Reloader[configtest.ListenConfig]
		mount   string
		clk     *clocktest.Clock
		reloads <-chan Event[configtest.ListenConfig]
		logs    *logRecorder
	}
	start := func(t *testing.T) harness {
		mount := t.TempDir()
		publishVolume(t, mount, "..2026_01", map[string]string{"host": "at-load"})
		clk := clocktest.New()
		onReload, reloads := reloadEvents[configtest.ListenConfig]()
		logs := newLogRecorder()
		loader := config.NewLoader[configtest.ListenConfig](
			config.WithOverrideProvider(volumeSource(t, mount), nil),
			config.WithSkipValidation(),
			config.WithLogger(slog.New(logs)),
		)
		r, err := New(
			t.Context(),
			loader,
			WithWatchedFiles(mount),
			WithFileWatch(50*time.Millisecond),
			withClock(clk),
			onReload,
		)
		require.NoError(t, err)
		require.Equal(t, "at-load", r.Config().Host)
		h := harness{r: r, mount: mount, clk: clk, reloads: reloads, logs: logs}
		return h
	}

	t.Run("unchanged", func(t *testing.T) {
		h := start(t)
		armReloader(t, h.r)
		runReloader(t, h.r)
		h.logs.waitFor(t, "config reloader started")
		assert.Zero(t, h.r.Stats().Attempts)
	})
	t.Run("rotated before Arm", func(t *testing.T) {
		h := start(t)
		publishVolume(t, h.mount, "..2026_02", map[string]string{"host": "before-arm"})
		armReloader(t, h.r)
		runReloader(t, h.r)
		ev := recv(t, h.reloads, "the catch-up reload")
		assert.Equal(t, "before-arm", ev.New.Host)
	})
	t.Run("rotated while watched", func(t *testing.T) {
		h := start(t)
		armReloader(t, h.r)
		runReloader(t, h.r)
		publishVolume(t, h.mount, "..2026_02", map[string]string{"host": "rotated"})
		awaitHost(t, h.clk, h.reloads, "rotated")
	})
	t.Run("key added", func(t *testing.T) {
		h := start(t)
		armReloader(t, h.r)
		runReloader(t, h.r)
		publishVolume(t, h.mount, "..2026_02", map[string]string{"host": "at-load", "port": "9090"})
		ev := clocktest.Receive(t, h.clk, h.reloads, "a reload with the key added")
		assert.Equal(t, 9090, ev.New.Port)
	})
}
