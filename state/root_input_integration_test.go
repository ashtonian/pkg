//go:build integration

package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRootedRawInputRetainsDirectoryAuthority(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "selected")
	require.NoError(t, os.Mkdir(directory, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "input"), []byte("original"), 0o600))
	dir, err := OpenDir(directory)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, dir.Close()) })
	moved := filepath.Join(parent, "moved")
	require.NoError(t, os.Rename(directory, moved))
	require.NoError(t, os.Mkdir(directory, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "input"), []byte("replacement"), 0o600))
	pathData, err := ReadFile(t.Context(), filepath.Join(directory, "input"), 64)
	require.NoError(t, err)
	require.Equal(t, "replacement", string(pathData))
	rootedData, err := dir.ReadBytes(t.Context(), "input")
	require.NoError(t, err)
	require.Equal(t, "original", string(rootedData))
	require.NoError(t, os.WriteFile(filepath.Join(moved, "empty"), nil, 0o600))
	rootedData, err = dir.ReadBytes(t.Context(), "empty")
	require.NoError(t, err)
	require.Empty(t, rootedData)
}
func TestReadBytesKeepsItsBoundAndItsErrors(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, os.WriteFile(path(dir, "input"), []byte(`{"value":1}`), 0o600))
	data, err := bounded(t, dir, 11).ReadBytes(t.Context(), "input")
	require.NoError(t, err)
	require.Equal(t, `{"value":1}`, string(data))
	_, err = bounded(t, dir, 10).ReadBytes(t.Context(), "input")
	require.ErrorIs(t, err, ErrTooLarge)
	_, err = dir.ReadBytes(t.Context(), "missing")
	require.ErrorIs(t, err, os.ErrNotExist)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = dir.ReadBytes(cancelled, "input")
	require.ErrorIs(t, err, context.Canceled)
}

func TestOpenedRawInputRejectsAnotherIdentity(t *testing.T) {
	directory := t.TempDir()
	first, second := filepath.Join(directory, "first"), filepath.Join(directory, "second")
	require.NoError(t, os.WriteFile(first, []byte("first"), 0o600))
	require.NoError(t, os.WriteFile(second, []byte("second"), 0o600))
	expected, err := os.Stat(first)
	require.NoError(t, err)
	file, err := os.Open(second)
	require.NoError(t, err)
	_, err = readAndCloseRegular(t.Context(), file, "second", expected, 64)
	require.EqualError(t, err, "state file second changed while it was opened")
	_, err = file.Stat()
	require.True(t, errors.Is(err, os.ErrClosed))
}
