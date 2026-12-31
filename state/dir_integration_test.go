//go:build integration && !windows

package state

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenDirCreatesMissingDirectoriesPrivately(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "service")
	directory := filepath.Join(parent, "state")
	dir, err := OpenDir(directory)
	require.NoError(t, err)
	for _, created := range []string{parent, directory} {
		info, statErr := os.Stat(created)
		require.NoError(t, statErr)
		require.True(t, info.IsDir())
		// Perm leaves out setgid, which Linux hands down from the parent.
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
	require.NoError(t, dir.WriteBytes(t.Context(), "claim", []byte("a")))
	require.NoError(t, dir.Close())
	require.ErrorIs(t, dir.WriteBytes(t.Context(), "claim", []byte("b")), os.ErrClosed)
}

func TestNewDirLeavesTheRootToItsCaller(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	dir, err := NewDir(root)
	require.NoError(t, err)
	require.NoError(t, dir.Close())
	require.NoError(t, dir.WriteBytes(t.Context(), "claim", []byte("a")))
	require.NoError(t, root.Close())
}

// A bound outside the range is a mistake in the call, not a file too large, and
// a Dir that cannot be had creates nothing.
func TestAConstructorRefusesWhatItsMethodsCannotKeep(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "state")
	root, err := os.OpenRoot(parent)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	for _, bound := range []int64{-1, 0, 128<<20 + 1} {
		_, openErr := OpenDir(directory, WithMaxBytes(bound))
		_, newErr := NewDir(root, WithMaxBytes(bound))
		_, readErr := ReadFile(t.Context(), path(&Dir{root: root}, "claim"), bound)
		for name, callErr := range map[string]error{"OpenDir": openErr, "NewDir": newErr, "ReadFile": readErr} {
			require.ErrorContains(t, callErr, "state byte bound must be between 1 and 134217728", name)
			require.NotErrorIs(t, callErr, ErrTooLarge, name)
		}
	}
	_, err = OpenDir("")
	require.EqualError(t, err, "state directory must not be empty")
	_, err = NewDir(nil)
	require.EqualError(t, err, "state root must not be nil")
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestTheZeroDirIsRefused(t *testing.T) {
	var dir Dir
	_, readErr := dir.ReadBytes(t.Context(), "claim")
	_, lockErr := dir.Lock(t.Context(), "claim")
	_, sweepErr := dir.Sweep(t.Context(), 1)
	for name, callErr := range map[string]error{
		"ReadBytes":  readErr,
		"Lock":       lockErr,
		"Sweep":      sweepErr,
		"WriteBytes": dir.WriteBytes(t.Context(), "claim", nil),
		"Sync":       dir.Sync(t.Context()),
	} {
		require.EqualError(t, callErr, "state directory is not open: use OpenDir or NewDir", name)
	}
	require.NoError(t, dir.Close())
}

func TestDefaultBound(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, dir.WriteBytes(t.Context(), "claim", make([]byte, DefaultMaxBytes)))
	require.ErrorIs(t, dir.WriteBytes(t.Context(), "claim", make([]byte, DefaultMaxBytes+1)), ErrTooLarge)
}
