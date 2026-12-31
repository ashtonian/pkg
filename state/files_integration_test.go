//go:build integration && !windows

package state

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// endsAtCheck is a context that ends when its error is read for the check-th
// time, as a deadline that passes partway through a call does.
type endsAtCheck struct {
	context.Context
	check, checks int
}

func (c *endsAtCheck) Err() error {
	c.checks++
	if c.checks >= c.check {
		return context.Canceled
	}
	return nil
}

// write is one of a Dir's writes, of a document 9 bytes long.
type write struct {
	name string
	run  func(ctx context.Context, dir *Dir, name string) error
}

func writes() []write {
	document, content := "123456", []byte("123456789")
	all := []write{
		{"WriteJSON", func(ctx context.Context, dir *Dir, name string) error {
			err := dir.WriteJSON(ctx, name, document)
			return err
		}},
		{"WriteBytes", func(ctx context.Context, dir *Dir, name string) error {
			err := dir.WriteBytes(ctx, name, content)
			return err
		}},
		{"CreateJSON", func(ctx context.Context, dir *Dir, name string) error {
			err := dir.CreateJSON(ctx, name, document)
			return err
		}},
		{"CreateBytes", func(ctx context.Context, dir *Dir, name string) error {
			err := dir.CreateBytes(ctx, name, content)
			return err
		}},
	}
	return all
}

func requireEntries(t *testing.T, dir *Dir, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir.root.Name())
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	require.ElementsMatch(t, want, names)
}

// The context ends at each of a write's checks in turn, until one write
// outlasts them all. Every context error must mean nothing was published.
func TestAContextErrorMeansNothingWasPublished(t *testing.T) {
	for _, tt := range writes() {
		t.Run(tt.name, func(t *testing.T) {
			dir := openDir(t)
			const enough = 20
			for check := 1; ; check++ {
				require.Less(t, check, enough, "the write never outlasted its context checks")
				err := tt.run(&endsAtCheck{Context: t.Context(), check: check}, dir, "claim")
				if err == nil {
					require.Greater(t, check, 1, "the write never checked its context")
					requireEntries(t, dir, "claim")
					return
				}
				require.ErrorIs(t, err, context.Canceled)
				require.NotErrorIs(t, err, ErrPublished)
				requireEntries(t, dir)
			}
		})
	}
}

// A directory its owner may write to and not read takes the document, and
// cannot be opened to be synced.
func TestAWriteThatFailsAfterPublicationSaysSo(t *testing.T) {
	user := os.Geteuid()
	if user == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	for _, tt := range writes() {
		t.Run(tt.name, func(t *testing.T) {
			dir := openDir(t)
			directory := dir.root.Name()
			require.NoError(t, os.Chmod(directory, 0o300))
			err := tt.run(t.Context(), dir, "claim")
			require.NoError(t, os.Chmod(directory, 0o700))
			require.ErrorIs(t, err, ErrPublished)
			require.ErrorIs(t, err, os.ErrPermission)
			require.ErrorContains(t, err, "state file claim is in place, but the write did not finish: ")
			requireEntries(t, dir, "claim")
		})
	}
}

func TestAWriteThatPublishesNothingSaysSo(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, dir.root.Mkdir("claim", 0o700))
	for _, tt := range writes() {
		err := tt.run(t.Context(), dir, "claim")
		require.Error(t, err, tt.name)
		require.NotErrorIs(t, err, ErrPublished, tt.name)
	}
	requireEntries(t, dir, "claim")
}

func TestSyncChecksItsContextOnceBeforeItStarts(t *testing.T) {
	dir := openDir(t)
	require.ErrorIs(t, dir.Sync(&endsAtCheck{Context: t.Context(), check: 1}), context.Canceled)
	require.NoError(t, dir.Sync(&endsAtCheck{Context: t.Context(), check: 2}))
}

func TestDurableStateReplacement(t *testing.T) {
	dir := openDir(t)
	var target map[string]string
	require.ErrorIs(t, dir.ReadJSON(t.Context(), "cache.json", &target), os.ErrNotExist)
	require.NoError(t, dir.WriteJSON(t.Context(), "cache.json", map[string]string{"state": "first"}))
	require.NoError(t, dir.WriteJSON(t.Context(), "cache.json", map[string]string{"state": "second"}))
	require.NoError(t, dir.ReadJSON(t.Context(), "cache.json", &target))
	require.Equal(t, map[string]string{"state": "second"}, target)
	info, err := dir.root.Stat("cache.json")
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, dir.WriteJSON(ctx, "cache.json", map[string]string{"state": "third"}), context.Canceled)
	require.NoError(t, dir.ReadJSON(t.Context(), "cache.json", &target))
	require.Equal(t, "second", target["state"])
	requireEntries(t, dir, "cache.json")
}

func TestInvalidStateIsNotAnEmptySuccess(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, os.WriteFile(path(dir, "bad.json"), []byte("{broken"), 0o600))
	var target map[string]string
	err := dir.ReadJSON(t.Context(), "bad.json", &target)
	var syntax *json.SyntaxError
	require.ErrorAs(t, err, &syntax)
}

func TestStrictStateRejectsUnknownSchemaFields(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, dir.WriteBytes(t.Context(), "plan.json", []byte(`{"version":1,"unknown":true}`)))
	var target struct {
		Version int `json:"version"`
	}
	require.ErrorContains(t, dir.ReadJSONStrict(t.Context(), "plan.json", &target), "unknown field")
	require.NoError(t, dir.ReadJSON(t.Context(), "plan.json", &target))
	require.Equal(t, 1, target.Version)
	require.NoError(t, dir.WriteBytes(t.Context(), "plan.json", []byte(`{"version":1} {"version":2}`)))
	require.Error(t, dir.ReadJSONStrict(t.Context(), "plan.json", &target))
}

// Creation leaves an existing document or symlink as it is; a write replaces
// the entry with its name, and never what a symlink points at.
func TestOnlyTheNamedEntryIsCreatedOrReplaced(t *testing.T) {
	dir := openDir(t)
	first, second := map[string]string{"owner": "first"}, map[string]string{"owner": "second"}
	require.NoError(t, dir.CreateJSON(t.Context(), "claim.json", first))
	require.ErrorIs(t, dir.CreateJSON(t.Context(), "claim.json", second), os.ErrExist)
	require.ErrorIs(t, dir.CreateBytes(t.Context(), "claim.json", nil), os.ErrExist)
	require.NoError(t, dir.root.Symlink("claim.json", "link.json"))
	require.ErrorIs(t, dir.CreateJSON(t.Context(), "link.json", second), os.ErrExist)
	info, err := dir.root.Lstat("link.json")
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)

	require.NoError(t, dir.WriteJSON(t.Context(), "link.json", second))
	info, err = dir.root.Lstat("link.json")
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	var read map[string]string
	require.NoError(t, dir.ReadJSONStrict(t.Context(), "link.json", &read))
	require.Equal(t, second, read)
	require.NoError(t, dir.ReadJSONStrict(t.Context(), "claim.json", &read))
	require.Equal(t, first, read)

	content := []byte{0, 0xff, '\n'}
	require.NoError(t, dir.WriteBytes(t.Context(), "claim.json", content))
	data, err := dir.ReadBytes(t.Context(), "claim.json")
	require.NoError(t, err)
	require.Equal(t, content, data)
	requireEntries(t, dir, "claim.json", "link.json")
}

func TestEveryMethodTakesOnlyALeafName(t *testing.T) {
	dir := openDir(t)
	for _, name := range []string{"../outside", "/outside", "a/b", ".", "..", ""} {
		_, readErr := dir.ReadBytes(t.Context(), name)
		require.ErrorContains(t, readErr, "must be one leaf name", name)
		_, lockErr := dir.Lock(t.Context(), name)
		require.ErrorContains(t, lockErr, "must be one leaf name", name)
		for _, tt := range writes() {
			writeErr := tt.run(t.Context(), dir, name)
			require.ErrorContains(t, writeErr, "must be one leaf name", "%s %q", tt.name, name)
		}
	}
	requireEntries(t, dir)
}

// Every write refuses a document over its bound before it creates anything or
// touches what is there, and its error says which file, how large it would be
// and how large it may be.
func TestWritesRefuseADocumentOverTheirBound(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, dir.WriteBytes(t.Context(), "kept", []byte("known")))
	for _, tt := range writes() {
		for _, name := range []string{"claim", "kept"} {
			err := tt.run(t.Context(), bounded(t, dir, 8), name)
			require.ErrorIs(t, err, ErrTooLarge, tt.name)
			require.ErrorContains(t, err, name+" is over its byte bound: 9 bytes, at most 8", tt.name)
		}
		requireEntries(t, dir, "kept")
		require.NoError(t, tt.run(t.Context(), bounded(t, dir, 9), "claim"), tt.name)
		require.NoError(t, dir.root.Remove("claim"))
	}
	data, err := dir.ReadBytes(t.Context(), "kept")
	require.NoError(t, err)
	require.Equal(t, "known", string(data))
}
