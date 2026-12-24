package reload

import (
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A signal is logged as the trigger of the reload that follows it.
func TestLogger_SignalEvent(t *testing.T) {
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](config.WithSkipValidation())
	r, err := New(t.Context(), loader, slog.New(logs), WithSignal(syscall.SIGWINCH))
	require.NoError(t, err)
	armReloader(t, r)
	runReloader(t, r)
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGWINCH))
	logs.waitFor(t, "config reload triggered by signal signal="+syscall.SIGWINCH.String())
	logs.waitFor(t, "config reloaded trigger=signal")
}

// A config directory replaced by one the process cannot list is no longer
// watched, which only the log can say while Run serves on.
func TestLogger_MissingDirectoryEvent(t *testing.T) {
	uid := os.Geteuid()
	if uid == 0 {
		t.Skip("root can watch any directory")
	}
	dir := filepath.Join(t.TempDir(), "conf")
	file := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.Mkdir(dir, 0o755))
	configtest.WriteFile(t, file, "port: 1\n")
	logs := newLogRecorder()
	loader := config.NewLoader[configtest.PortConfig](config.WithFile(file), config.WithSkipValidation())
	r, err := New(t.Context(), loader, slog.New(logs), WithFileWatch(time.Millisecond))
	require.NoError(t, err)
	armReloader(t, r)
	runReloader(t, r)

	require.NoError(t, os.Rename(dir, dir+".old"))
	require.NoError(t, os.Mkdir(dir, 0o311))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) }) // runs before TempDir's removal
	logs.waitFor(t, "config file watch is missing directories; changes there will not reload error=")
}
