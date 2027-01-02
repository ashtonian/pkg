package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/reload"
)

// writeVolume updates dir as the kubelet updates a ConfigMap or Secret
// volume: the files land in a new timestamped directory, ..data is swapped to
// it in one rename, and each key is a symlink through ..data.
func writeVolume(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	ts := filepath.Join(dir, fmt.Sprintf("..%d", time.Now().UnixNano()))
	require.NoError(t, os.MkdirAll(ts, 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(ts, name), []byte(content), 0o644))
	}
	tmp := filepath.Join(dir, "..data_tmp")
	require.NoError(t, os.Symlink(filepath.Base(ts), tmp))
	require.NoError(t, os.Rename(tmp, filepath.Join(dir, "..data")))
	for name := range files {
		link := filepath.Join(dir, name)
		_, err := os.Lstat(link)
		if os.IsNotExist(err) {
			require.NoError(t, os.Symlink(filepath.Join("..data", name), link))
		}
	}
}

// logBuffer collects what the reloader's goroutine logs, for the test's
// goroutine to read.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	return n, err
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	logged := b.buf.String()
	return logged
}

// mountVolumes writes a ConfigMap and a Secret volume and names their mount
// paths.
func mountVolumes(t *testing.T) *BootConfig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	boot := &BootConfig{ConfigDir: filepath.Join(root, "config"), SecretDir: filepath.Join(root, "secrets")}
	writeVolume(t, boot.ConfigDir, map[string]string{"config.yaml": "db:\n  host: db.internal\n  max_conns: 10\n"})
	writeVolume(t, boot.SecretDir, map[string]string{"db.password": "first\n"})
	return boot
}

// serve arms r and runs it until the test ends.
func serve(t *testing.T, r *reload.Reloader[AppConfig]) {
	t.Helper()
	require.NoError(t, r.Arm(t.Context()))
	done := make(chan error, 1)
	go func() { done <- r.Run(t.Context()) }()
	t.Cleanup(func() {
		assert.NoError(t, r.Stop(context.Background()))
		runErr := <-done
		if !errors.Is(runErr, context.Canceled) {
			assert.NoError(t, runErr)
		}
	})
}

func TestNewReloader_FollowsVolumeUpdates(t *testing.T) {
	boot := mountVolumes(t)
	var logs logBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	r, err := newReloader(t.Context(), boot, logger)
	require.NoError(t, err)
	assert.Equal(t, "db.internal", r.Config().DB.Host)
	assert.Equal(t, "first", r.Config().DB.Password, "the mounted value, trimmed")
	serve(t, r)

	writeVolume(t, boot.SecretDir, map[string]string{"db.password": "second\n"})
	assert.Eventually(t, func() bool {
		rotated := r.Config().DB.Password == "second"
		return rotated
	}, 10*time.Second, 20*time.Millisecond, "a rotated Secret reloads")

	writeVolume(t, boot.SecretDir, map[string]string{"db.password": "second\n", "log_level": "debug"})
	assert.Eventually(t, func() bool {
		added := r.Config().LogLevel.Level() == slog.LevelDebug
		return added
	}, 10*time.Second, 20*time.Millisecond, "a key added to the Secret reloads")

	writeVolume(t, boot.ConfigDir, map[string]string{"config.yaml": "db:\n  host: db.internal\n  max_conns: 0\n"})
	assert.Eventually(t, func() bool {
		failed := r.Stats().Failures > 0
		return failed
	}, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, 10, r.Config().DB.MaxConns, "an invalid ConfigMap keeps the last valid config")
	assert.Eventually(t, func() bool {
		logged := strings.Contains(logs.String(), `"level":"ERROR","msg":"config reload failed"`)
		return logged
	}, 10*time.Second, 20*time.Millisecond, "the refusal is in the program's own JSON log")
}

// The Secret is read before its watch starts, and there is no poll: a
// rotation in between has no event to report it.
func TestNewReloader_AppliesARotationBeforeTheWatchStarts(t *testing.T) {
	boot := mountVolumes(t)
	r, err := newReloader(t.Context(), boot, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, "first", r.Config().DB.Password)

	writeVolume(t, boot.SecretDir, map[string]string{"db.password": "second\n"})
	serve(t, r)
	assert.Eventually(t, func() bool {
		rotated := r.Config().DB.Password == "second"
		return rotated
	}, 10*time.Second, 20*time.Millisecond)
}

// Every variable BootConfig reads is in the README's Run table.
func TestREADMENamesEveryBootVariable(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)
	usage, err := inspect.Usage[BootConfig]("BOOT")
	require.NoError(t, err)
	require.NotEmpty(t, usage)
	for _, u := range usage {
		assert.Contains(t, string(readme), "`"+u.Env+"`", "the README's table names no %s", u.Env)
	}
}
