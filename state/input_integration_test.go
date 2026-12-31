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
	pipe := os.Getenv("STATE_SPECIAL_FILE_HELPER")
	if pipe != "" {
		_, err := ReadFile(t.Context(), pipe, 1024)
		require.ErrorIs(t, err, ErrNotRegular)
		return
	}
	pipe = filepath.Join(t.TempDir(), "input.pipe")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	info, err := os.Stat(pipe)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeNamedPipe)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDocumentReadRejectsSpecialFiles$")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "STATE_SPECIAL_FILE_HELPER="+pipe)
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
	dir := openDir(t)
	content := []byte(`{"owner":"a"}`)
	require.NoError(t, dir.WriteBytes(t.Context(), "claim.json", content))
	tests := []struct {
		name string
		read func(ctx context.Context) ([]byte, error)
	}{
		{"ReadFile", func(ctx context.Context) ([]byte, error) {
			data, err := ReadFile(ctx, path(dir, "claim.json"), 1024)
			return data, err
		}},
		{"ReadBytes", func(ctx context.Context) ([]byte, error) {
			data, err := dir.ReadBytes(ctx, "claim.json")
			return data, err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const enough = 20
			for check := 1; ; check++ {
				require.Less(t, check, enough, "the read never outlasted its context checks")
				data, readErr := tt.read(&endsAtCheck{Context: t.Context(), check: check})
				if readErr == nil {
					require.Equal(t, content, data)
					return
				}
				require.ErrorIs(t, readErr, context.Canceled)
				require.Nil(t, data, "the context ended at check %d", check)
			}
		})
	}
}

// A JSON read checks its context once more than ReadBytes, between the read
// and the decode, so every context error leaves the target alone.
func TestAContextErrorMeansNothingWasDecoded(t *testing.T) {
	dir := openDir(t)
	require.NoError(t, dir.WriteBytes(t.Context(), "claim.json", []byte(`{"owner":"a"}`)))
	reading := &endsAtCheck{Context: t.Context(), check: 1000}
	_, err := dir.ReadBytes(reading, "claim.json")
	require.NoError(t, err)
	for name, read := range map[string]func(context.Context, string, any) error{
		"ReadJSON":       dir.ReadJSON,
		"ReadJSONStrict": dir.ReadJSONStrict,
	} {
		target := map[string]string{"owner": "untouched"}
		readErr := read(&endsAtCheck{Context: t.Context(), check: reading.checks + 1}, "claim.json", &target)
		require.ErrorIs(t, readErr, context.Canceled, name)
		require.Equal(t, map[string]string{"owner": "untouched"}, target, name)
	}
}

// A caller can raise the bound for a file over it and report anything else, and
// can tell from the text which of several files a read refused.
func TestReadErrorsTellTheirCausesApart(t *testing.T) {
	dir := openDir(t)
	big, directory := path(dir, "big.json"), path(dir, "directory")
	require.NoError(t, os.WriteFile(big, make([]byte, 100), 0o600))
	require.NoError(t, os.Mkdir(directory, 0o700))

	_, tooLarge := ReadFile(t.Context(), big, 10)
	_, tooLargeIn := bounded(t, dir, 10).ReadBytes(t.Context(), "big.json")
	_, notRegular := ReadFile(t.Context(), directory, 10)
	_, notRegularIn := dir.ReadBytes(t.Context(), "directory")
	require.EqualError(t, tooLarge, "state file "+big+" is over its byte bound: 100 bytes, at most 10")
	require.EqualError(t, tooLargeIn, "state file big.json is over its byte bound: 100 bytes, at most 10")
	require.EqualError(t, notRegular, "state file "+directory+" is not a regular file")
	require.EqualError(t, notRegularIn, "state file directory is not a regular file")
	for _, readErr := range []error{tooLarge, tooLargeIn} {
		require.ErrorIs(t, readErr, ErrTooLarge)
		require.NotErrorIs(t, readErr, ErrNotRegular)
	}
	for _, readErr := range []error{notRegular, notRegularIn} {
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

func TestDecodeErrorsNameTheirFile(t *testing.T) {
	dir := openDir(t)
	for name, content := range map[string]string{"broken.json": "{", "two.json": `{} {}`} {
		require.NoError(t, dir.WriteBytes(t.Context(), name, []byte(content)))
		var target map[string]any
		require.ErrorContains(t, dir.ReadJSON(t.Context(), name, &target), "decode state "+name+": ")
		require.ErrorContains(t, dir.ReadJSONStrict(t.Context(), name, &target), "decode state "+name+": ")
	}
	var target map[string]any
	strictErr := dir.ReadJSONStrict(t.Context(), "two.json", &target)
	require.EqualError(t, strictErr, "decode state two.json: it must contain exactly one JSON document")
}
