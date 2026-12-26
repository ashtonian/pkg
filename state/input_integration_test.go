//go:build integration && (linux || darwin)

package state

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDocumentReadRejectsSpecialFiles(t *testing.T) {
	path := os.Getenv("STATE_SPECIAL_FILE_HELPER")
	if path != "" {
		var value any
		err := ReadJSON(t.Context(), path, 1024, &value)
		if err == nil {
			t.Fatal("special file accepted as a document")
		}
		return
	}
	path = filepath.Join(t.TempDir(), "input.pipe")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeNamedPipe)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDocumentReadRejectsSpecialFiles$")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "STATE_SPECIAL_FILE_HELPER="+path)
	output, err := cmd.CombinedOutput()
	require.NoError(t, ctx.Err(), "document open blocked before rejecting its source")
	require.NoError(t, err, "%s", output)
}

func TestManagedFileReadKeepsBoundedRegularSource(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "secret")
	link := filepath.Join(root, "current")
	require.NoError(t, os.WriteFile(file, []byte("managed-value\n"), 0o600))
	require.NoError(t, os.Symlink(file, link))
	data, err := ReadFile(t.Context(), link, 64)
	require.NoError(t, err)
	require.Equal(t, "managed-value\n", string(data))
	_, err = ReadFile(t.Context(), link, 3)
	require.Error(t, err)
	_, err = ReadFile(t.Context(), root, 64)
	require.Error(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ReadFile(ctx, link, 64)
	require.ErrorIs(t, err, context.Canceled)
}

// The context ends at each of a read's checks in turn, until one read outlasts
// them all. Every context error must come without data, and the read that
// reached the end of the file must return it.
func TestAContextErrorMeansNothingWasRead(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	content := []byte(`{"owner":"a"}`)
	file := filepath.Join(root.Name(), "claim.json")
	require.NoError(t, os.WriteFile(file, content, 0o600))
	tests := []struct {
		name string
		read func(ctx context.Context) ([]byte, error)
	}{
		{"ReadFile", func(ctx context.Context) ([]byte, error) {
			data, err := ReadFile(ctx, file, 1024)
			return data, err
		}},
		{"ReadFileAt", func(ctx context.Context) ([]byte, error) {
			data, err := ReadFileAt(ctx, root, "claim.json", 1024)
			return data, err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const enough = 20
			for check := 1; ; check++ {
				require.Less(t, check, enough, "the read never outlasted its context checks")
				ctx := &endsAtCheck{Context: t.Context(), check: check}
				data, readErr := tt.read(ctx)
				if readErr != nil {
					require.ErrorIs(t, readErr, context.Canceled)
					require.Nil(t, data, "the context ended at check %d", check)
					continue
				}
				require.Equal(t, content, data)

				// ReadJSON checks once more, between the read and the decode.
				ctx = &endsAtCheck{Context: t.Context(), check: check}
				target := map[string]string{"owner": "untouched"}
				require.ErrorIs(t, ReadJSON(ctx, file, 1024, &target), context.Canceled)
				require.Equal(t, map[string]string{"owner": "untouched"}, target)
				return
			}
		})
	}
}
