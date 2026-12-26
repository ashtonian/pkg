//go:build unit && windows

package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On Windows every write, SyncRoot and LockFile refuse with
// errors.ErrUnsupported before they create anything.
func TestWindowsRefusesWritesUpFront(t *testing.T) {
	directory := t.TempDir()
	root, err := os.OpenRoot(directory)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	ctx := t.Context()
	nested := filepath.Join(directory, "nested", "state.json")

	attempts := map[string]error{
		"WriteJSON":     WriteJSON(ctx, nested, 1024, map[string]int{"phase": 1}),
		"WriteBytes":    WriteBytes(ctx, nested, 1024, []byte("phase")),
		"CreateJSON":    CreateJSON(ctx, nested, 1024, map[string]int{"phase": 1}),
		"CreateBytes":   CreateBytes(ctx, nested, 1024, []byte("phase")),
		"WriteJSONAt":   WriteJSONAt(ctx, root, "state.json", 1024, map[string]int{"phase": 1}),
		"CreateJSONAt":  CreateJSONAt(ctx, root, "state.json", 1024, map[string]int{"phase": 1}),
		"WriteBytesAt":  WriteBytesAt(ctx, root, "state.bin", 1024, []byte("phase")),
		"CreateBytesAt": CreateBytesAt(ctx, root, "state.bin", 1024, []byte("phase")),
		"SyncRoot":      SyncRoot(ctx, root),
	}
	_, lockErr := LockFile(ctx, root, "controller.lock")
	attempts["LockFile"] = lockErr
	_, waitErr := LockFileWait(ctx, root, "controller.lock")
	attempts["LockFileWait"] = waitErr
	for name, attemptErr := range attempts {
		assert.ErrorIs(t, attemptErr, errors.ErrUnsupported, name)
	}

	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	assert.Empty(t, entries, "a refused write or lock creates nothing")
}
