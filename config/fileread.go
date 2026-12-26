package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math"
	"os"
)

// DefaultMaxFileBytes is the most a load reads of one config file unless
// [WithMaxFileBytes] raises it: 16 MiB.
const DefaultMaxFileBytes int64 = 16 << 20

// WithMaxFileBytes sets the most a load reads of one config file, in place
// of [DefaultMaxFileBytes]. A file that holds more fails the load with
// [ErrFileRead], before any of it is parsed. The bound can be raised, not
// removed: an n below one fails the load with [ErrOption].
func WithMaxFileBytes(n int64) Option {
	option := func(o *options) {
		o.maxFileBytes = n
	}
	return option
}

// checkMaxFileBytes refuses a bound within which no file could be read.
func (o *options) checkMaxFileBytes() error {
	if o.maxFileBytes < 1 {
		err := fmt.Errorf("%w: WithMaxFileBytes(%d) is below one byte; the bound can be raised, not removed", ErrOption, o.maxFileBytes)
		return err
	}
	return nil
}

// loadedFiles is the config files a load read, by path.
type loadedFiles map[string]loadedFile

// loadedFile is what a load keeps of a config file it read.
type loadedFile struct {
	// regular is false for a path that is not a regular file, a pipe say.
	// Such a path yields its bytes once, to the load that reads it: nothing
	// can be compared with them later, so no digest of them is kept.
	regular bool
	// digest is the SHA-256 of the exact bytes the load parsed from a
	// regular file.
	digest [sha256.Size]byte
}

// fileRead is one read of a config file.
type fileRead struct {
	data    []byte
	regular bool
	// err is why the file could not be read.
	err error
}

// readConfigFile reads the config file at path, at most limit bytes of it.
// The error it returns is the load's, abandoned because ctx ended; the
// read's own failure is in the fileRead.
//
// A regular file is read in place. Any other path may never yield its bytes:
// a pipe blocks in open until a writer opens it, and in read until that
// writer writes or closes. An open cannot be interrupted, a read only where
// the platform reads a pipe through the poller (Linux does, macOS does not),
// and opening it without blocking would read an absent writer as an empty
// file. So such a path is read on a goroutine, and a load whose context ends
// stops waiting for it. The read goes on: its goroutine, a thread while it
// waits in open and the descriptor once that returns stay until a writer
// has opened the pipe and closed it, and it takes what that writer sends.
func readConfigFile(ctx context.Context, path string, limit int64) (fileRead, error) {
	info, err := os.Stat(path)
	// A path that cannot be examined is opened in place for the error an
	// open gives; a directory fails its first read.
	mayBlock := err == nil && !info.Mode().IsRegular() && !info.IsDir()
	if !mayBlock {
		data, readErr := readBounded(path, limit)
		regular := err == nil && info.Mode().IsRegular()
		read := fileRead{data: data, regular: regular, err: readErr}
		return read, nil
	}
	done := make(chan fileRead, 1)
	go func() {
		data, readErr := readBounded(path, limit)
		done <- fileRead{data: data, err: readErr}
	}()
	select {
	case read := <-done:
		return read, nil
	case <-ctx.Done():
		stopped := abandoned(ctx)
		return fileRead{}, stopped
	}
}

// readBounded reads the file at path whole, or fails once it has read more
// than limit bytes of it.
func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // nothing was written through it

	// One byte past the limit tells a file of exactly limit bytes from a
	// longer one.
	most := limit
	if most < math.MaxInt64 {
		most++
	}
	bounded := io.LimitReader(f, most)
	data, err := io.ReadAll(bounded)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		err = fmt.Errorf("%s holds more than %d bytes, the most a load reads of one config file (see WithMaxFileBytes)", path, limit)
		return nil, err
	}
	return data, nil
}
