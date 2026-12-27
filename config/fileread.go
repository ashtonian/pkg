package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"sync"
	"sync/atomic"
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
	// piped is what the load parsed from a pipe, for a reload that finds
	// the pipe spent; nil for any other path.
	piped pipedFile
}

// pipedFile returns a copy of the bytes a pipe held, which a parser may then
// change, and whether this is the first load to ask for them again. It is a
// function so that printing what holds it, a Loaded say, prints an address
// under every verb and not the file, which may be a decrypted one.
type pipedFile func() (data []byte, first bool)

func newPipedFile(data []byte) pipedFile {
	held := bytes.Clone(data)
	var asked atomic.Bool
	piped := func() ([]byte, bool) {
		file := bytes.Clone(held)
		first := !asked.Swap(true)
		return file, first
	}
	return piped
}

// fileRead is one read of a config file.
type fileRead struct {
	data    []byte
	regular bool
	// piped is what a pipe held, for the reloads after this load.
	piped pipedFile
	// spent is set by the first reload to parse again what a pipe held, as
	// the pipe yielded nothing. Its later reloads find it so too, on every
	// poll of a process substitution, and would say nothing new.
	spent bool
	// err is why the file could not be read.
	err error
}

// read reads the config file, at most limit bytes of it. The error it
// returns is the load's, abandoned because ctx ended; the read's own failure
// is in the fileRead.
//
// A regular file is read in place. Any other path may never yield its bytes,
// so it is read as pipeReads describes.
func (f fileSource) read(ctx context.Context, limit int64) (fileRead, error) {
	info, err := os.Stat(f.path)
	// A path that cannot be examined is opened in place for the error an
	// open gives; a directory fails its first read.
	mayBlock := err == nil && !info.Mode().IsRegular() && !info.IsDir()
	if mayBlock {
		read, stopped := f.pipe.read(ctx, f.path, info, limit)
		if stopped != nil {
			return fileRead{}, stopped
		}
		isPipe := info.Mode()&fs.ModeNamedPipe != 0
		if isPipe {
			read = f.fromPipe(read)
		}
		return read, nil
	}
	f.pipe.forget()
	data, readErr := readBounded(f.path, limit)
	regular := err == nil && info.Mode().IsRegular()
	read := fileRead{data: data, regular: regular, err: readErr}
	return read, nil
}

// fromPipe judges a read of a pipe, which yields its bytes once: a second
// read of --config <(cmd) finds none, and neither does the first when cmd
// failed. No bytes is therefore not an empty file, which would load and leave
// every key it set at its default.
//
// A reload parses what the pipe held for the load it follows, since a spent
// pipe cannot say it again. Any other load fails.
func (f fileSource) fromPipe(read fileRead) fileRead {
	switch {
	case read.err != nil:
		return read
	case len(read.data) > 0:
		read.piped = newPipedFile(read.data)
	case f.held != nil:
		read.data, read.spent = f.held()
		read.piped = f.held
	default:
		read.err = fmt.Errorf("%s is a pipe that yielded nothing: its writer failed, or an earlier load read it", f.path)
	}
	return read
}

// pipeReads keeps a config path that is not a regular file, a pipe say, to
// one read at a time, across the loads of every Loader given the option that
// names it.
//
// A pipe blocks in open until a writer opens it, and in read until that
// writer writes or closes. An open cannot be interrupted, a read only where
// the platform reads a pipe through the poller (Linux does, macOS does not),
// and opening it without blocking would read an absent writer as an empty
// file. So the path is read on a goroutine, and a load whose context ends
// stops waiting for it.
//
// The read goes on, and is the next load's: a second read of the pipe would
// share the writer's bytes with it, and each would parse part of the file.
type pipeReads struct {
	mu sync.Mutex
	// out is the read no load has taken yet, or nil.
	out *pipeRead
}

// pipeRead is one read of such a path. data and err are set once done is
// closed.
type pipeRead struct {
	// info is the file at the path when the read began.
	info fs.FileInfo
	done chan struct{}
	data []byte
	err  error
}

// read waits for the path's read and takes what it returned. A load whose
// context has ended leaves it for the next one, returned or not.
func (p *pipeReads) read(ctx context.Context, path string, info fs.FileInfo, limit int64) (fileRead, error) {
	pending := p.join(path, info, limit)
	select {
	case <-pending.done:
	case <-ctx.Done():
	}
	stopped := abandoned(ctx)
	if stopped != nil {
		return fileRead{}, stopped
	}
	p.take(pending)
	// Loads waiting together each parse the bytes, and a parser may change
	// what it is given.
	data := bytes.Clone(pending.data)
	read := fileRead{data: data, err: pending.err}
	// The load that began the read may have had a higher bound.
	if int64(len(data)) > limit {
		read.data = nil
		read.err = overBound(path, limit)
	}
	return read, nil
}

// join returns the read no load has taken, or begins one. One begun on a
// file since replaced at the path is dropped: its writer can no longer be
// reached there, or what it read is not the file's.
func (p *pipeReads) join(path string, info fs.FileInfo, limit int64) *pipeRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out != nil && os.SameFile(p.out.info, info) {
		return p.out
	}
	begun := &pipeRead{info: info, done: make(chan struct{})}
	p.out = begun
	go func() {
		defer close(begun.done)
		begun.data, begun.err = readBounded(path, limit)
	}()
	return begun
}

// take makes the next load begin a read of its own.
func (p *pipeReads) take(taken *pipeRead) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out == taken {
		p.out = nil
	}
}

// forget drops a read no load has taken: the path no longer names a pipe.
func (p *pipeReads) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out = nil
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
		err = overBound(path, limit)
		return nil, err
	}
	return data, nil
}

// overBound is why a load refuses a file that holds more than limit bytes.
func overBound(path string, limit int64) error {
	err := fmt.Errorf("%s holds more than %d bytes, the most a load reads of one config file (see WithMaxFileBytes)", path, limit)
	return err
}
