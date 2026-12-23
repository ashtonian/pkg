package filewatch

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// A change to a name in a declared directory is a change with or without an
// event for it; Settle here re-resolves with none observed.
func TestWatchedDirectory_EntriesAreCovered(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	watched := filepath.Join(dir, "conf.d")
	require.NoError(t, os.Mkdir(watched, 0o755))
	w := testWatch(t, watched)
	assert.NotNil(t, w.watching[watched], "an empty directory is watched for the first file in it")

	_, changed, err := w.Settle()
	require.NoError(t, err)
	assert.False(t, changed, "nothing changed")

	added := filepath.Join(watched, "a.yaml")
	writeFile(t, added, "a: 1")
	path, changed, err := w.Settle()
	require.NoError(t, err)
	assert.True(t, changed, "a file was added")
	assert.Equal(t, added, path)

	writeFile(t, added, "a: 2")
	waitForEvent(t, w, added)
	path, changed, err = w.Settle()
	require.NoError(t, err)
	assert.True(t, changed, "a file in the directory was written")
	assert.Equal(t, added, path)

	require.NoError(t, os.Remove(added))
	_, changed, err = w.Settle()
	require.NoError(t, err)
	assert.True(t, changed, "a file was removed")
}

func TestDigest(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a")
	writeFile(t, file, "one")
	sum, ok := Digest(file)
	require.True(t, ok)
	assert.Equal(t, sha256.Sum256([]byte("one")), sum, "a file's digest is the one a load records")

	_, ok = Digest(filepath.Join(dir, "absent"))
	assert.False(t, ok)

	digest := func() [sha256.Size]byte {
		sum, ok := Digest(dir)
		require.True(t, ok)
		return sum
	}
	before := digest()
	assert.Equal(t, before, digest(), "an unchanged directory digests the same")

	changes := []struct {
		name string
		make func(t *testing.T)
	}{
		{"content", func(t *testing.T) { writeFile(t, file, "two") }},
		{"name added", func(t *testing.T) { writeFile(t, filepath.Join(dir, "b"), "") }},
		{"name renamed", func(t *testing.T) { require.NoError(t, os.Rename(filepath.Join(dir, "b"), filepath.Join(dir, "c"))) }},
		{"directory linked", func(t *testing.T) { require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "..data"))) }},
		{"link moved", func(t *testing.T) {
			require.NoError(t, os.Remove(filepath.Join(dir, "..data")))
			require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "..data")))
		}},
		{"name removed", func(t *testing.T) { require.NoError(t, os.Remove(file)) }},
	}
	for _, c := range changes {
		c.make(t)
		after := digest()
		assert.NotEqual(t, before, after, c.name)
		before = after
	}
}
