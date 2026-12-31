package reload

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
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// eventLines is each line a reloader logged as its level and message, in
// order.
func eventLines(t *testing.T, logged string) []string {
	t.Helper()
	var lines []string
	decoder := json.NewDecoder(bytes.NewBufferString(logged))
	for decoder.More() {
		var line struct{ Level, Msg string }
		require.NoError(t, decoder.Decode(&line))
		lines = append(lines, line.Level+" "+line.Msg)
	}
	return lines
}

func jsonLogger(buf *safeBuffer) *slog.Logger {
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger
}

// Each event of Run reaches the reloader's logger at its level.
func TestLogger_RunEvents(t *testing.T) {
	synctest.Test(t, testLoggerRunEvents)
}

func testLoggerRunEvents(t *testing.T) {
	type scenario struct {
		port                  int
		sourceErr, applierErr error
	}
	var (
		events safeBuffer
		now    atomic.Pointer[scenario]
	)
	now.Store(&scenario{port: 1})
	source, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		s := now.Load()
		values := map[string]any{"port": s.port}
		return values, s.sourceErr
	}, "")
	require.NoError(t, err)
	override, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		values := map[string]any{}
		s := now.Load()
		if s.port == 4 {
			values["port"] = 3
		}
		return values, nil
	}, "")
	require.NoError(t, err)
	loader := config.NewLoader[configtest.ListenConfig](config.WithBaseProvider(source, nil), config.WithOverrideProvider(override, nil), config.WithSkipValidation())
	r, err := New(t.Context(), loader, jsonLogger(&events),
		WithPollInterval(time.Minute),
		WithOnSuccess(func(context.Context, Event[configtest.ListenConfig]) {
			s := now.Load()
			if s.port == 2 {
				panic("hunter2")
			}
		}),
		WithOnError(func(context.Context, string, error) { panic("hunter2") }),
		WithApplier(Applier[configtest.ListenConfig]{Name: "listener", Prefixes: []string{"port"}, Apply: func(context.Context, ApplyEvent[configtest.ListenConfig]) (ApplyResult, error) {
			s := now.Load()
			return ApplyResult{}, s.applierErr
		}}),
	)
	require.NoError(t, err)
	runReloader(t, r)
	poll := func(s scenario, want ...string) {
		t.Helper()
		now.Store(&s)
		seen := len(eventLines(t, events.String()))
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.ElementsMatch(t, want, eventLines(t, events.String())[seen:])
	}
	synctest.Wait()
	assert.Equal(t, []string{"INFO config reloader started"}, eventLines(t, events.String()))

	poll(scenario{port: 1}, "DEBUG config reloaded")
	poll(scenario{port: 2}, "INFO config reloaded", "ERROR config reload success callback panicked")
	poll(scenario{port: 3, applierErr: errors.New("port in use")},
		"INFO config reloaded", "ERROR config applier failed", "ERROR config published but not fully applied")
	poll(scenario{port: 3}, "DEBUG config reloaded")
	poll(scenario{port: 4}, "WARN config input changed beneath a higher-precedence source; the change does not take effect", "DEBUG config reloaded")
	poll(scenario{port: 4, sourceErr: errors.New("source is down")}, "ERROR config reload failed", "ERROR config reload error callback panicked")

	require.NoError(t, r.Stop(t.Context()))
	synctest.Wait()
	lines := eventLines(t, events.String())
	assert.Equal(t, "INFO config reloader stopped", lines[len(lines)-1])

	// A callback's panic is located by its stack, and its value is not logged.
	assert.NotContains(t, events.String(), "hunter2")
	for line := range strings.Lines(events.String()) {
		if !strings.Contains(line, "callback panicked") {
			continue
		}
		var entry struct{ Stack string }
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		assert.Contains(t, entry.Stack, "events_test.go")
	}
}

// Run logs that its context ended it.
func TestLogger_ContextCancelled(t *testing.T) {
	var events safeBuffer
	r, err := New(t.Context(), config.NewLoader[configtest.PortConfig](config.WithSkipValidation()), jsonLogger(&events))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(context.Background()) })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, r.Run(ctx), context.Canceled)
	assert.Contains(t, eventLines(t, events.String()), "INFO config reloader context cancelled")
}

// What the file watch meets reaches the reloader's logger.
func TestLogger_FileWatchEvents(t *testing.T) {
	dir := t.TempDir()
	old, next, link := filepath.Join(dir, "old.yaml"), filepath.Join(dir, "next.yaml"), filepath.Join(dir, "config.yaml")
	configtest.WriteFile(t, old, "port: 1\n")
	configtest.WriteFile(t, next, "port: 2\n")
	require.NoError(t, os.Symlink(old, link))
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](config.WithRequiredFile(link), config.WithSkipValidation())
	r, err := New(t.Context(), loader, slog.New(logs), WithFileWatch(time.Millisecond))
	require.NoError(t, err)
	armReloader(t, r)
	r.armSem <- struct{}{}
	watcher := r.armed.watch.Watcher
	watchErrs := make(chan error) // the watcher closes its own, which a send would race with
	watcher.Errors = watchErrs
	<-r.armSem
	runReloader(t, r)

	require.NoError(t, os.Symlink(next, link+".new"))
	require.NoError(t, os.Rename(link+".new", link))
	logs.waitFor(t, "config file symlink target changed old_target=")
	logs.waitFor(t, "config reloaded trigger=file_change")

	watchErrs <- fsnotify.ErrEventOverflow
	logs.waitFor(t, "config file watcher error error="+fsnotify.ErrEventOverflow.Error())
	require.NoError(t, watcher.Close())
	logs.waitFor(t, "config file watcher closed unexpectedly; file-change reloads are off")
}

// The reloader's snapshot lists the published load's keys set under a former
// name, in a copy of its own, and a failed reload keeps them.
func TestSnapshot_FormerKeys(t *testing.T) {
	type renamed struct {
		Port int `config:"port" alias:"listen" validate:"min=1"`
	}
	data := map[string]any{"listen": 81}
	source, err := config.NewMapProvider(func(context.Context) (map[string]any, error) { return data, nil }, "")
	require.NoError(t, err)
	r, err := New(t.Context(), config.NewLoader[renamed](config.WithBaseProvider(source, nil)), configtest.DiscardLogger())
	require.NoError(t, err)
	want := r.Snapshot().FormerKeys
	require.Len(t, want, 1)
	assert.Equal(t, "port", want[0].Key)
	assert.Equal(t, "listen", want[0].Former)

	data = map[string]any{"listen": 0}
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation)
	kept := r.Snapshot().FormerKeys
	assert.Equal(t, want, kept)
	kept[0].Key = "changed by the caller"
	assert.Equal(t, want, r.Snapshot().FormerKeys)

	data = map[string]any{"port": 82}
	result, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, result.Snapshot.FormerKeys)
}
