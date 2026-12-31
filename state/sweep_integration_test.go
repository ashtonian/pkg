//go:build integration && !windows

package state

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// killedWrite leaves what a write killed before it published leaves, last
// changed age ago, and returns its name.
func killedWrite(t *testing.T, dir *Dir, age time.Duration) string {
	t.Helper()
	name, err := stage(t.Context(), dir.root, []byte("partial"))
	require.NoError(t, err)
	changed := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(path(dir, name), changed, changed))
	return name
}

func TestSweepRemovesOnlyOldTemporaries(t *testing.T) {
	dir := openDir(t)
	const old = 2 * time.Hour
	for range 3 {
		killedWrite(t, dir, old)
	}
	live := killedWrite(t, dir, time.Minute)
	require.NoError(t, dir.WriteBytes(t.Context(), "claim", nil))
	kept := []string{live, "claim", ".state-notes", ".state-lowercaseabcdefghijklmnopq", ".state-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	require.NoError(t, dir.root.Symlink("claim", kept[4]))
	for _, name := range kept[2:4] {
		require.NoError(t, dir.WriteBytes(t.Context(), name, nil))
	}
	changed := time.Now().Add(-old)
	for _, name := range kept[1:4] {
		require.NoError(t, os.Chtimes(path(dir, name), changed, changed))
	}

	removed, err := dir.Sweep(t.Context(), time.Hour)
	require.NoError(t, err)
	require.Equal(t, 3, removed)
	requireEntries(t, dir, kept...)
	removed, err = dir.Sweep(t.Context(), time.Hour)
	require.NoError(t, err)
	require.Zero(t, removed)
}

// More leftovers than one batch of names holds are all found.
func TestSweepReadsTheWholeDirectory(t *testing.T) {
	dir := openDir(t)
	const leftovers = sweepBatch + 10
	changed := time.Now().Add(-2 * time.Hour)
	for index := range leftovers {
		name := temporaryPrefix + "ABCDEFGHIJKLMNOPQRSTUVWX" + string(rune('A'+index%26)) + string(rune('A'+index/26))
		require.NoError(t, os.WriteFile(path(dir, name), nil, 0o600))
		require.NoError(t, os.Chtimes(path(dir, name), changed, changed))
	}
	removed, err := dir.Sweep(t.Context(), time.Hour)
	require.NoError(t, err)
	require.Equal(t, leftovers, removed)
	requireEntries(t, dir)
}

func TestSweepRefusesAnAgeThatSparesNoWrite(t *testing.T) {
	dir := openDir(t)
	live := killedWrite(t, dir, 0)
	for _, age := range []time.Duration{0, -time.Hour} {
		_, err := dir.Sweep(t.Context(), age)
		require.ErrorContains(t, err, "state sweep age must be positive")
	}
	requireEntries(t, dir, live)
}

func TestSweepStopsWhenItsContextEnds(t *testing.T) {
	dir := openDir(t)
	left := killedWrite(t, dir, 2*time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	removed, err := dir.Sweep(ctx, time.Hour)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, removed)
	requireEntries(t, dir, left)
}

// A program can sweep while others write: a write whose temporary file goes
// before it is published fails with nothing published.
func TestAWriteSurvivesNoSweepOfItsFile(t *testing.T) {
	dir := openDir(t)
	name, err := stage(t.Context(), dir.root, []byte("partial"))
	require.NoError(t, err)
	require.NoError(t, discard(dir.root, name))
	require.ErrorIs(t, publish(dir.root, name, "claim", true), os.ErrNotExist)
	require.ErrorIs(t, publish(dir.root, name, "claim", false), os.ErrNotExist)
	requireEntries(t, dir)
}
