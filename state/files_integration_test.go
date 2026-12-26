//go:build integration && !windows

package state

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

// The context ends at each of a write's checks in turn, until one write
// outlasts them all. Every context error must mean nothing was published.
func TestAContextErrorMeansNothingWasPublished(t *testing.T) {
	document := map[string]string{"owner": "a"}
	content := []byte("a\n")
	tests := []struct {
		name  string
		write func(ctx context.Context, root *os.Root) error
	}{
		{"WriteJSON", func(ctx context.Context, root *os.Root) error {
			err := WriteJSON(ctx, filepath.Join(root.Name(), "claim"), document)
			return err
		}},
		{"WriteJSONBounded", func(ctx context.Context, root *os.Root) error {
			err := WriteJSONBounded(ctx, filepath.Join(root.Name(), "claim"), 1024, document)
			return err
		}},
		{"CreateJSONBounded", func(ctx context.Context, root *os.Root) error {
			err := CreateJSONBounded(ctx, filepath.Join(root.Name(), "claim"), 1024, document)
			return err
		}},
		{"WriteJSONAt", func(ctx context.Context, root *os.Root) error {
			err := WriteJSONAt(ctx, root, "claim", 1024, document)
			return err
		}},
		{"CreateJSONAt", func(ctx context.Context, root *os.Root) error {
			err := CreateJSONAt(ctx, root, "claim", 1024, document)
			return err
		}},
		{"WriteBytesAt", func(ctx context.Context, root *os.Root) error {
			err := WriteBytesAt(ctx, root, "claim", 1024, content)
			return err
		}},
		{"CreateBytesAt", func(ctx context.Context, root *os.Root) error {
			err := CreateBytesAt(ctx, root, "claim", 1024, content)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			require.NoError(t, err)
			defer func() { require.NoError(t, root.Close()) }()
			const enough = 20
			for check := 1; ; check++ {
				require.Less(t, check, enough, "the write never outlasted its context checks")
				writeErr := tt.write(&endsAtCheck{Context: t.Context(), check: check}, root)
				entries, readErr := os.ReadDir(root.Name())
				require.NoError(t, readErr)
				if writeErr == nil {
					require.Greater(t, check, 1, "the write never checked its context")
					require.Len(t, entries, 1)
					return
				}
				require.ErrorIs(t, writeErr, context.Canceled)
				require.Empty(t, entries, "the context ended at check %d", check)
			}
		})
	}
}

func TestSyncRootChecksItsContextOnceBeforeItStarts(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	require.ErrorIs(t, SyncRoot(&endsAtCheck{Context: t.Context(), check: 1}, root), context.Canceled)
	require.NoError(t, SyncRoot(&endsAtCheck{Context: t.Context(), check: 2}, root))
}

func TestDurableStateReplacement(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state", "cache.json")
	var target map[string]string
	err := ReadJSON(t.Context(), file, 1024, &target)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, WriteJSON(t.Context(), file, map[string]string{"state": "first"}))
	require.NoError(t, WriteJSON(t.Context(), file, map[string]string{"state": "second"}))
	require.NoError(t, ReadJSON(t.Context(), file, 1024, &target))
	require.Equal(t, map[string]string{"state": "second"}, target)
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	require.Error(t, ReadJSON(t.Context(), file, 1, &target))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, WriteJSON(ctx, file, target), context.Canceled)
	require.NoError(t, ReadJSON(t.Context(), file, 1024, &target))
	require.Equal(t, "second", target["state"])
	files, err := os.ReadDir(filepath.Dir(file))
	require.NoError(t, err)
	require.Len(t, files, 1)
}
func TestInvalidStateIsNotAnEmptySuccess(t *testing.T) {
	file := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(file, []byte("{broken"), 0o600))
	var target map[string]string
	err := ReadJSON(t.Context(), file, 1024, &target)
	var syntax *json.SyntaxError
	require.True(t, errors.As(err, &syntax))
}

func TestStrictStateRejectsUnknownSchemaFields(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plan.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"version":1,"unknown":true}`), 0o600))
	var target struct {
		Version int `json:"version"`
	}
	require.ErrorContains(t, ReadJSONStrict(t.Context(), file, 1024, &target), "unknown field")
	require.NoError(t, ReadJSON(t.Context(), file, 1024, &target))
	require.NoError(t, os.WriteFile(file, []byte(`{"version":1} {"version":2}`), 0o600))
	require.Error(t, ReadJSONStrict(t.Context(), file, 1024, &target))
}

func TestBoundedStateWritePreservesReadableReceipt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state", "receipt.json")
	require.NoError(t, WriteJSONBounded(t.Context(), file, 128, map[string]string{"state": "known"}))
	require.Error(t, WriteJSONBounded(t.Context(), file, 8, map[string]string{"state": "replacement"}))
	var saved map[string]string
	require.NoError(t, ReadJSON(t.Context(), file, 128, &saved))
	require.Equal(t, "known", saved["state"])
	absent := filepath.Join(t.TempDir(), "not-created", "receipt.json")
	require.Error(t, WriteJSONBounded(t.Context(), absent, 8, saved))
	_, err := os.Stat(filepath.Dir(absent))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestNewRunStateNeverReplacesAnExistingReceiptOrSymlink(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "receipt.json")
	first := map[string]string{"run": "first"}
	require.NoError(t, CreateJSONBounded(t.Context(), file, 1024, first))
	require.ErrorIs(t, CreateJSONBounded(t.Context(), file, 1024, map[string]string{"run": "second"}), os.ErrExist)
	var value map[string]string
	require.NoError(t, ReadJSON(t.Context(), file, 1024, &value))
	require.Equal(t, first, value)
	link := filepath.Join(directory, "link.json")
	require.NoError(t, os.Symlink(file, link))
	require.ErrorIs(t, CreateJSONBounded(t.Context(), link, 1024, first), os.ErrExist)
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

func TestRootedStateRejectsEscapesSymlinksAndReplacementOfNewRuns(t *testing.T) {
	directory := t.TempDir()
	root, err := os.OpenRoot(directory)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	value := map[string]string{"owner": "first"}
	require.NoError(t, CreateJSONAt(t.Context(), root, "claim.json", 1024, value))
	require.ErrorIs(t, CreateJSONAt(t.Context(), root, "claim.json", 1024, value), os.ErrExist)
	var read map[string]string
	require.NoError(t, ReadJSONStrictAt(t.Context(), root, "claim.json", 1024, &read))
	require.Equal(t, value, read)
	require.NoError(t, root.Symlink("claim.json", "link.json"))
	require.Error(t, ReadJSONStrictAt(t.Context(), root, "link.json", 1024, &read))
	for _, name := range []string{"../outside.json", "/outside.json", "a/b.json", ".", "..", ""} {
		require.Error(t, CreateJSONAt(t.Context(), root, name, 1024, value))
		require.Error(t, WriteJSONAt(t.Context(), root, name, 1024, value))
	}
	require.NoError(t, WriteJSONAt(t.Context(), root, "claim.json", 1024, map[string]string{"owner": "second"}))
	require.NoError(t, ReadJSONStrictAt(t.Context(), root, "claim.json", 1024, &read))
	require.Equal(t, "second", read["owner"])
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}
