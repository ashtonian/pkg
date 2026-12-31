//go:build unit && windows

package state

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// On Windows every write, Sync and Lock refuse with errors.ErrUnsupported
// before they create anything.
func TestWindowsRefusesWritesUpFront(t *testing.T) {
	directory := t.TempDir()
	dir, err := OpenDir(directory)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, dir.Close()) })
	ctx := t.Context()
	attempts := map[string]error{
		"WriteJSON":   dir.WriteJSON(ctx, "state.json", map[string]int{"phase": 1}),
		"CreateJSON":  dir.CreateJSON(ctx, "state.json", map[string]int{"phase": 1}),
		"WriteBytes":  dir.WriteBytes(ctx, "state.bin", []byte("phase")),
		"CreateBytes": dir.CreateBytes(ctx, "state.bin", []byte("phase")),
		"Sync":        dir.Sync(ctx),
	}
	_, lockErr := dir.Lock(ctx, "controller.lock")
	attempts["Lock"] = lockErr
	_, waitErr := dir.LockWait(ctx, "controller.lock")
	attempts["LockWait"] = waitErr
	for name, attemptErr := range attempts {
		assert.ErrorIs(t, attemptErr, errors.ErrUnsupported, name)
	}
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	assert.Empty(t, entries, "a refused write or lock creates nothing")
}
