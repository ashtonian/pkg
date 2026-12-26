//go:build unix

package filewatch

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A config path that is a pipe has no digest, and finding that out does not
// open it: a read would wait for a writer that may never come.
func TestDigest_DoesNotOpenAPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	// A Digest that opened the pipe is let go here, so that the test fails
	// instead of hanging.
	opened := false
	free := time.AfterFunc(10*time.Second, func() {
		w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return
		}
		opened = true
		_ = w.Close()
	})

	_, ok := Digest(path)
	free.Stop()
	assert.False(t, ok)
	assert.False(t, opened, "Digest waited on the pipe")
}
