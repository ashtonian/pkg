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
		require.ErrorIs(t, err, ErrNotRegular)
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
	require.ErrorIs(t, err, ErrTooLarge)
	_, err = ReadFile(t.Context(), root, 64)
	require.ErrorIs(t, err, ErrNotRegular)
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

// A caller can raise the bound for a file over it and report anything else, and
// can tell from the text which of several files a read refused.
func TestReadErrorsTellTheirCausesApart(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	big := filepath.Join(root.Name(), "big.json")
	require.NoError(t, os.WriteFile(big, make([]byte, 100), 0o600))
	directory := filepath.Join(root.Name(), "directory")
	require.NoError(t, os.Mkdir(directory, 0o700))

	_, tooLarge := ReadFile(t.Context(), big, 10)
	_, tooLargeAt := ReadFileAt(t.Context(), root, "big.json", 10)
	_, notRegular := ReadFile(t.Context(), directory, 10)
	_, notRegularAt := ReadFileAt(t.Context(), root, "directory", 10)
	require.EqualError(t, tooLarge, "state file "+big+" is over its byte bound: 100 bytes, at most 10")
	require.EqualError(t, tooLargeAt, "state file big.json is over its byte bound: 100 bytes, at most 10")
	require.EqualError(t, notRegular, "state file "+directory+" is not a regular file")
	require.EqualError(t, notRegularAt, "state file directory is not a regular file")
	for _, readErr := range []error{tooLarge, tooLargeAt} {
		require.ErrorIs(t, readErr, ErrTooLarge)
		require.NotErrorIs(t, readErr, ErrNotRegular)
	}
	for _, readErr := range []error{notRegular, notRegularAt} {
		require.ErrorIs(t, readErr, ErrNotRegular)
		require.NotErrorIs(t, readErr, ErrTooLarge)
	}
}

// growsAtCheck is a context that appends to file when its error is read for the
// check-th time, as another process does partway through a read.
type growsAtCheck struct {
	context.Context
	t             *testing.T
	file          string
	check, checks int
}

func (c *growsAtCheck) Err() error {
	c.checks++
	if c.checks == c.check {
		require.NoError(c.t, os.WriteFile(c.file, make([]byte, 100), 0o600))
	}
	return nil
}

// A file that passes its bound after its size was checked is still too large.
// How large is not known: the read stops one byte over.
func TestAFileThatGrowsDuringAReadIsTooLarge(t *testing.T) {
	file := filepath.Join(t.TempDir(), "log")
	require.NoError(t, os.WriteFile(file, []byte("short"), 0o600))
	ctx := &growsAtCheck{Context: t.Context(), t: t, file: file, check: 2}
	data, err := ReadFile(ctx, file, 10)
	require.ErrorIs(t, err, ErrTooLarge)
	require.EqualError(t, err, "state file "+file+" is over its byte bound: at most 10 bytes")
	require.Nil(t, data)
}

// Both decode errors name the file, by the path or name the caller gave.
func TestDecodeErrorsNameTheirFile(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	for name, content := range map[string]string{"broken.json": "{", "two.json": `{} {}`} {
		file := filepath.Join(root.Name(), name)
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		var target map[string]any
		for call, readErr := range map[string]error{
			"ReadJSON":       ReadJSON(t.Context(), file, 64, &target),
			"ReadJSONStrict": ReadJSONStrict(t.Context(), file, 64, &target),
		} {
			require.ErrorContains(t, readErr, "decode state "+file+": ", call)
		}
		for call, readErr := range map[string]error{
			"ReadJSONAt":       ReadJSONAt(t.Context(), root, name, 64, &target),
			"ReadJSONStrictAt": ReadJSONStrictAt(t.Context(), root, name, 64, &target),
		} {
			require.ErrorContains(t, readErr, "decode state "+name+": ", call)
		}
	}
	var target map[string]any
	strictErr := ReadJSONStrictAt(t.Context(), root, "two.json", 64, &target)
	require.EqualError(t, strictErr, "decode state two.json: it must contain exactly one JSON document")
}

// ReadJSONAt takes the fields ReadJSON does, from the handle's directory, and
// follows no symlink.
func TestReadJSONAtIsLenientAndRooted(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer func() { require.NoError(t, root.Close()) }()
	require.NoError(t, WriteBytesAt(t.Context(), root, "claim.json", 64, []byte(`{"owner":"a","unknown":true}`)))
	var target struct {
		Owner string `json:"owner"`
	}
	require.NoError(t, ReadJSONAt(t.Context(), root, "claim.json", 64, &target))
	require.Equal(t, "a", target.Owner)
	require.NoError(t, root.Symlink("claim.json", "link.json"))
	require.ErrorIs(t, ReadJSONAt(t.Context(), root, "link.json", 64, &target), ErrNotRegular)
	require.ErrorIs(t, ReadJSONAt(t.Context(), root, "absent.json", 64, &target), os.ErrNotExist)
}
