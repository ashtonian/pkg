//go:build integration

package state

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// openDir is a Dir on a new directory.
func openDir(t *testing.T, options ...Option) *Dir {
	t.Helper()
	dir, err := OpenDir(t.TempDir(), options...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, dir.Close()) })
	return dir
}

// bounded is dir with another bound.
func bounded(t *testing.T, dir *Dir, maxBytes int64) *Dir {
	t.Helper()
	other, err := NewDir(dir.root, WithMaxBytes(maxBytes))
	require.NoError(t, err)
	return other
}

// path is where dir's file called name is.
func path(dir *Dir, name string) string {
	file := filepath.Join(dir.root.Name(), name)
	return file
}
