package config

import (
	"errors"
	"io"
	"os"
	"syscall"
	"time"
)

// A read of a named pipe that has nothing yet waits minPipeRetry before it
// asks again, and twice as long each time after that, up to maxPipeRetry.
const (
	minPipeRetry = 100 * time.Microsecond
	maxPipeRetry = 10 * time.Millisecond
)

// readAll reads f to its end, at most limit bytes of it.
//
// macOS can lose the end of a named pipe: a read that begins to wait as the
// last writer closes the pipe is never woken, though all of the file has
// arrived (https://go.dev/issue/24164). So a named pipe is not waited on but
// asked again until it has something or has ended.
func readAll(f *os.File, limit int64) ([]byte, error) {
	descriptor := int(f.Fd())
	var stat syscall.Stat_t
	err := syscall.Fstat(descriptor, &stat)
	if err != nil {
		err = &os.PathError{Op: "stat", Path: f.Name(), Err: err}
		return nil, err
	}
	var source io.Reader = f
	// The pipe of <(cmd) is on no device, and its end is not lost.
	isNamedPipe := stat.Mode&syscall.S_IFMT == syscall.S_IFIFO && stat.Dev != 0
	if isNamedPipe {
		err = syscall.SetNonblock(descriptor, true)
		if err != nil {
			err = &os.PathError{Op: "set nonblock", Path: f.Name(), Err: err}
			return nil, err
		}
		// A path such as /dev/fd/3 shares this mode with the program's own
		// descriptor.
		defer func() { _ = syscall.SetNonblock(descriptor, false) }()
		source = retryReader{f}
	}
	bounded := io.LimitReader(source, limit)
	data, err := io.ReadAll(bounded)
	return data, err
}

// retryReader reads a descriptor that does not block.
type retryReader struct{ f *os.File }

func (r retryReader) Read(p []byte) (int, error) {
	wait := minPipeRetry
	for {
		n, err := r.f.Read(p)
		if !errors.Is(err, syscall.EAGAIN) {
			return n, err
		}
		time.Sleep(wait)
		wait = min(2*wait, maxPipeRetry)
	}
}
