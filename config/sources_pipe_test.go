//go:build unix

package config

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// stuck is how long a test lets a load wait on a pipe that should not hold
// it before it frees the load, so that the test fails instead of hanging.
const stuck = 10 * time.Second

// newPipe makes a named pipe to load as a config file, as a process
// substitution or a sidecar's pipe is. Whatever is still reading it when the
// test ends is let go.
func newPipe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	t.Cleanup(func() { endReads(path) })
	return path
}

// endReads ends every read of the pipe at path, one waiting for a writer to
// open it included: a writer opens and closes it. Without a reader the open
// fails, and nothing needs ending.
func endReads(path string) {
	w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	_ = w.Close()
}

// loadPipe loads path on a goroutine and delivers the load's outcome.
func loadPipe(ctx context.Context, path string) <-chan pipeLoad {
	done := make(chan pipeLoad, 1)
	go func() {
		cfg, err := Load[configtest.PortConfig](ctx, WithFile(path))
		done <- pipeLoad{cfg: cfg, err: err}
	}()
	return done
}

type pipeLoad struct {
	cfg *configtest.PortConfig
	err error
}

// A pipe nobody writes to never yields its bytes. The load ends when its
// context does, as abandoned: nothing about the file failed.
func TestLoad_PipeWithNoWriterIsAbandonedWhenTheContextEnds(t *testing.T) {
	path := newPipe(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	free := time.AfterFunc(stuck, func() { endReads(path) })
	defer free.Stop()

	_, err := Load[configtest.PortConfig](ctx, WithFile(path))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrFileRead)
	require.EqualError(t, err, "loading config abandoned: context deadline exceeded")
}

// Nor does a pipe whose writer opened it and went quiet: the read has
// started, and still the load ends with its context.
func TestLoad_PipeWhoseWriterGoesQuietIsAbandonedWhenTheContextEnds(t *testing.T) {
	path := newPipe(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := loadPipe(ctx, path)

	// The open returns once the load has opened the pipe to read.
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	free := time.AfterFunc(stuck, func() { _ = w.Close() })
	defer free.Stop()
	cancel()
	got := <-done
	require.ErrorIs(t, got.err, context.Canceled)
	require.NotErrorIs(t, got.err, ErrFileRead)
	require.EqualError(t, got.err, "loading config abandoned: context canceled")
	_ = w.Close() // the read the load left behind ends here
}

// A pipe whose writer connects after the load has started still loads: an
// open that did not wait for it would read an empty file.
func TestLoad_ReadsAPipeWhoseWriterConnectsAfterTheLoadStarts(t *testing.T) {
	path := newPipe(t)
	done := loadPipe(t.Context(), path)

	// The open returns once the load has opened the pipe to read.
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = w.WriteString("port: 9001\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, 9001, got.cfg.Port)
}

// A pipe that has a writer loads, as --config <(cmd) gives. The load keeps
// no digest of it, since its bytes are gone once read and there is nothing
// to compare a later read with, and still requires the path of a reload.
func TestLoad_ReadsAPipeThatHasAWriter(t *testing.T) {
	path := newPipe(t)
	go func() {
		w, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		_, _ = w.WriteString("port: 9001\n")
		_ = w.Close()
	}()

	loader := NewLoader[configtest.PortConfig](WithFile(path))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 9001, loaded.Snapshot.Config.Port)
	_, held := loaded.FileDigest(path)
	assert.False(t, held)

	// It is still a file the load read, which a reload requires.
	require.NoError(t, os.Remove(path))
	_, err = loaded.Reload(t.Context())
	require.ErrorIs(t, err, ErrFileRead)
	require.ErrorIs(t, err, os.ErrNotExist)
}
