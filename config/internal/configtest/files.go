package configtest

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// RealTempDir is a temporary directory named without symlinks, so a test of
// symlink handling is not also watching the links above the temp root
// (macOS's /var -> /private/var).
func RealTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func WriteFile(t testing.TB, path, data string) {
	t.Helper()
	err := os.WriteFile(path, []byte(data), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// WriteYAML writes content to a new file and returns its path.
func WriteYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	WriteFile(t, path, content)
	return path
}

func DiscardLogger() *slog.Logger {
	logger := slog.New(slog.DiscardHandler)
	return logger
}
