//go:build unix

package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// stuck is how long a test lets a load wait on a pipe that should not hold
// it before it frees the load, so that the test fails instead of hanging.
const stuck = 10 * time.Second

// newPipe makes a named pipe to load as a config file, as a process
// substitution or a sidecar's pipe is. Whatever is still reading it when the
// test ends is let go.
func newPipe(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	t.Cleanup(func() { endReads(path) })
	return path
}

// endReads ends every read of the pipe at path, one waiting for a writer to
// open it included: a writer opens and closes it. Without a reader the open
// fails, and nothing needs ending.
func endReads(path string) {
	w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	_ = w.Close()
}

// loadPipe loads path on a goroutine and delivers the load's outcome.
func loadPipe(ctx context.Context, path string) <-chan pipeLoad {
	done := make(chan pipeLoad, 1)
	go func() {
		cfg, err := Load[configtest.PortConfig](ctx, WithFile(path))
		done <- pipeLoad{cfg: cfg, err: err}
	}()
	return done
}

type pipeLoad struct {
	cfg *configtest.PortConfig
	err error
}

// A pipe nobody writes to never yields its bytes. The load ends when its
// context does, as abandoned: nothing about the file failed.
func TestLoad_PipeWithNoWriterIsAbandonedWhenTheContextEnds(t *testing.T) {
	path := newPipe(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	free := time.AfterFunc(stuck, func() { endReads(path) })
	defer free.Stop()

	_, err := Load[configtest.PortConfig](ctx, WithFile(path))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrFileRead)
	require.EqualError(t, err, "loading config abandoned: context deadline exceeded")
}

// Nor does a pipe whose writer opened it and went quiet: the read has
// started, and still the load ends with its context.
func TestLoad_PipeWhoseWriterGoesQuietIsAbandonedWhenTheContextEnds(t *testing.T) {
	path := newPipe(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := loadPipe(ctx, path)

	// The open returns once the load has opened the pipe to read.
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	free := time.AfterFunc(stuck, func() { _ = w.Close() })
	defer free.Stop()
	cancel()
	got := <-done
	require.ErrorIs(t, got.err, context.Canceled)
	require.NotErrorIs(t, got.err, ErrFileRead)
	require.EqualError(t, got.err, "loading config abandoned: context canceled")
	_ = w.Close() // the read the load left behind ends here
}

// A pipe whose writer connects after the load has started still loads: an
// open that did not wait for it would read an empty file.
func TestLoad_ReadsAPipeWhoseWriterConnectsAfterTheLoadStarts(t *testing.T) {
	path := newPipe(t)
	done := loadPipe(t.Context(), path)

	// The open returns once the load has opened the pipe to read.
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = w.WriteString("port: 9001\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, 9001, got.cfg.Port)
}

// A pipe that has a writer loads, as --config <(cmd) gives. The load keeps
// no digest of it, since its bytes are gone once read and there is nothing
// to compare a later read with, and still requires the path of a reload.
func TestLoad_ReadsAPipeThatHasAWriter(t *testing.T) {
	path := newPipe(t)
	go func() {
		w, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		_, _ = w.WriteString("port: 9001\n")
		_ = w.Close()
	}()

	loader := NewLoader[configtest.PortConfig](WithFile(path))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 9001, loaded.Snapshot.Config.Port)
	_, held := loaded.FileDigest(path)
	assert.False(t, held)

	// It is still a file the load read, which a reload requires.
	require.NoError(t, os.Remove(path))
	_, err = loaded.Reload(t.Context())
	require.ErrorIs(t, err, ErrFileRead)
	require.ErrorIs(t, err, os.ErrNotExist)
}

// giveUp loads a pipe that yields nothing until the load's context ends.
func giveUp(t *testing.T, loader *Loader[configtest.PortConfig]) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	_, err := loader.Load(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// deliver writes a whole file to the pipe at path, once a load reads it.
func deliver(t *testing.T, path, file string) {
	t.Helper()
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = w.WriteString(file)
	require.NoError(t, err)
	require.NoError(t, w.Close())
}

// loadPort loads through loader, and fails the test instead of hanging on a
// pipe that yields nothing.
func loadPort(t *testing.T, loader *Loader[configtest.PortConfig]) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), stuck)
	defer cancel()
	loaded, err := loader.Load(ctx)
	require.NoError(t, err)
	return loaded.Snapshot.Config.Port
}

// Loads that gave up on a pipe leave one read between them, and the next
// load takes it over: were each to leave its own, they would share the file
// and the load would read part of it or none. Once taken, the read is over,
// and the load after it waits for the next delivery.
func TestLoader_NextLoadTakesOverTheReadOfAPipe(t *testing.T) {
	path := newPipe(t)
	loader := NewLoader[configtest.PortConfig](WithFile(path))
	for range 5 {
		giveUp(t, loader)
	}
	deliver(t, path, "port: 9001\n")
	assert.Equal(t, 9001, loadPort(t, loader))

	giveUp(t, loader)
	deliver(t, path, "port: 9002\n")
	assert.Equal(t, 9002, loadPort(t, loader))
}

// A load that gives up with the file half written loses none of it.
func TestLoader_NextLoadReadsTheWholeOfAHalfWrittenPipe(t *testing.T) {
	path := newPipe(t)
	loader := NewLoader[configtest.PortConfig](WithFile(path))
	giveUp(t, loader)

	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = w.WriteString("port: 90")
	require.NoError(t, err)
	giveUp(t, loader)
	_, err = w.WriteString("01\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	assert.Equal(t, 9001, loadPort(t, loader))
}

// --config <(cmd) names a descriptor of a pipe that has no name of its own.
// A cmd slower than the load's deadline is loaded by the next load.
func TestLoader_NextLoadTakesOverTheReadOfADescriptor(t *testing.T) {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	loader := NewLoader[configtest.PortConfig](WithFile(fmt.Sprintf("/dev/fd/%d", r.Fd())))
	giveUp(t, loader)

	_, err = w.WriteString("port: 9001\n")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	assert.Equal(t, 9001, loadPort(t, loader))
}

// A read left on a pipe that is gone holds no later load: what is at the
// path now is what loads.
func TestLoader_ReadsWhatReplacedAPipe(t *testing.T) {
	path := newPipe(t)
	replaced := filepath.Join(filepath.Dir(path), "replaced.yaml")
	loader := NewLoader[configtest.PortConfig](WithFile(path))
	giveUp(t, loader)
	require.NoError(t, os.Rename(path, replaced))
	defer endReads(replaced)

	require.NoError(t, syscall.Mkfifo(path, 0o600))
	giveUp(t, loader)
	deliver(t, path, "port: 9001\n")
	assert.Equal(t, 9001, loadPort(t, loader))

	giveUp(t, loader)
	endReads(path)
	require.NoError(t, os.Remove(path))
	configtest.WriteFile(t, path, "port: 9002\n")
	assert.Equal(t, 9002, loadPort(t, loader))
}

// Loads that wait on a pipe together wait for one read, and each parses the
// whole file under its own bound.
func TestPipeReads_LoadsWaitingTogetherShareOneRead(t *testing.T) {
	path := newPipe(t)
	info, err := os.Stat(path)
	require.NoError(t, err)
	reads := &pipeReads{}
	first := reads.join(path, info, DefaultMaxFileBytes)
	assert.Same(t, first, reads.join(path, info, DefaultMaxFileBytes))
	deliver(t, path, "port: 9001\n")

	got, err := reads.read(t.Context(), path, info, 4)
	require.NoError(t, err)
	require.EqualError(t, got.err, path+" holds more than 4 bytes, the most a load reads of one config file (see WithMaxFileBytes)")
	assert.Nil(t, reads.out, "the read was taken")
}

// A pipe ends when its writer closes it, also as the read begins to wait for
// more. macOS does not wake a few in a thousand such reads, so this takes many
// deliveries.
func TestReadBounded_NamedPipeEndsWithItsWriter(t *testing.T) {
	for _, file := range []string{"", "port: 9001\n"} {
		t.Run(fmt.Sprintf("%d bytes", len(file)), func(t *testing.T) {
			path := newPipe(t)
			for i := range 2000 {
				untilClose := time.Duration(i%100) * 200 * time.Nanosecond
				got := readDelivery(t, path, file, untilClose)
				require.Equal(t, file, got, "delivery %d", i)
			}
		})
	}
}

// readDelivery reads the pipe at path while a writer sends file and closes
// the pipe untilClose later.
func readDelivery(t *testing.T, path, file string, untilClose time.Duration) string {
	t.Helper()
	type result struct {
		data []byte
		err  error
	}
	ended := make(chan result, 1)
	go func() {
		data, err := readBounded(path, DefaultMaxFileBytes)
		ended <- result{data: data, err: err}
	}()
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = w.WriteString(file)
	require.NoError(t, err)
	// A sleep is too coarse to close the pipe as the read begins to wait.
	written := time.Now()
	for time.Since(written) < untilClose {
	}
	require.NoError(t, w.Close())
	select {
	case read := <-ended:
		require.NoError(t, read.err)
		data := string(read.data)
		return data
	case <-time.After(stuck):
		t.Fatal("the writer closed the pipe, and the read did not end")
		return ""
	}
}

// openPipe returns the path a shell gives a program for <(cmd): a descriptor
// of a pipe that has no name, to which cmd wrote content.
func openPipe(t *testing.T, content string) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	_, err = w.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	path := fmt.Sprintf("/dev/fd/%d", r.Fd())
	return path
}

// A pipe that yields nothing is not an empty file: its writer failed, or an
// earlier load read it. Loading it would leave every key it set at its
// default, so it fails the load, optional or required.
func TestLoad_PipeThatYieldsNothingFails(t *testing.T) {
	tests := []struct {
		name string
		file func(string) Option
	}{
		{"optional", WithFile},
		{"required", WithRequiredFile},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := openPipe(t, "")
			_, err := Load[configtest.PortConfig](t.Context(), tt.file(path))
			require.ErrorIs(t, err, ErrFileRead)
			require.EqualError(t, err, "config file read: "+path+" is a pipe that yielded nothing: its writer failed, or an earlier load read it")

			path = openPipe(t, "port: 9001\n")
			loader := NewLoader[configtest.PortConfig](tt.file(path))
			assert.Equal(t, 9001, loadPort(t, loader))
			// Loader.Load starts over, so it has nothing to keep.
			_, err = loader.Load(t.Context())
			require.ErrorIs(t, err, ErrFileRead)
		})
	}
}

// What says nothing but is not a spent pipe sets nothing, as an empty file
// does.
func TestLoad_BlankPipeAndNullDeviceSetNothing(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{"a blank line", openPipe(t, "\n")},
		{"a comment", openPipe(t, "# port: 9001\n")},
		{"the null device", os.DevNull},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Load[configtest.PortConfig](t.Context(), WithRequiredFile(tt.path))
			require.NoError(t, err)
			assert.Equal(t, 8080, got.Port)
		})
	}
}

// scribblingParser reads YAML and then overwrites the bytes it was given, as
// a parser that decodes in place may.
type scribblingParser struct{ Parser }

func (p scribblingParser) Unmarshal(data []byte) (map[string]any, error) {
	tree, err := p.Parser.Unmarshal(data)
	clear(data)
	return tree, err
}

// A reload of a spent pipe keeps what the pipe held, however many reloads
// came before it and whatever the parser did with the bytes.
func TestLoaded_ReloadKeepsWhatASpentPipeHeld(t *testing.T) {
	path := openPipe(t, "port: 9001\n")
	loader := NewLoader[configtest.PortConfig](WithRequiredFile(path), WithFileParser("", scribblingParser{YAMLParser()}))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)
	for range 3 {
		loaded, err = loaded.Reload(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 9001, loaded.Snapshot.Config.Port)
	}
}

// The bytes a Loaded keeps of a pipe may be a decrypted file. Printing it
// shows them neither as text nor as the numbers a byte slice prints as.
func TestLoaded_PrintingDoesNotShowWhatAPipeHeld(t *testing.T) {
	path := openPipe(t, "port: 9001\n")
	loaded, err := NewLoader[configtest.PortConfig](WithRequiredFile(path)).Load(t.Context())
	require.NoError(t, err)
	held, _ := loaded.files[path].piped()
	require.Equal(t, "port: 9001\n", string(held))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x"} {
		printed := fmt.Sprintf(verb, loaded.files) + fmt.Sprintf(verb, loaded.files[path])
		assert.NotContains(t, printed, "port", verb)
		assert.NotContains(t, printed, "112 111 114 116", verb)
		assert.NotContains(t, printed, "0x70, 0x6f, 0x72, 0x74", verb)
		assert.NotContains(t, printed, "706f7274", verb)
	}
}
