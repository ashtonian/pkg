//go:build unix

package reload

import (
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
