package state

import (
	"errors"
	"fmt"
)

// maxDocumentBytes is the largest bound a [Dir] or a [ReadFile] takes.
const maxDocumentBytes = 128 << 20

// ErrTooLarge reports a file over the maxBytes of the read that asked for it,
// or a document over that of its write. The error that matches it names the
// file and the bound, and the size where it is known.
var ErrTooLarge = errors.New("over its byte bound")

// ErrNotRegular reports a directory, FIFO, device or socket where a read or a
// lock needs a regular file, or a symlink where it does not follow one. The
// error that matches it names the file.
var ErrNotRegular = errors.New("not a regular file")

// ErrPublished reports a write that failed after its document was in place: the
// directory could not be synced, so a power loss may still undo the write, or
// its temporary file could not be removed. A write's error that does not match
// it published nothing. Do not repeat what the document records because of it.
var ErrPublished = errors.New("is in place, but the write did not finish")

func tooLarge(name string, size, maxBytes int64) error {
	err := fmt.Errorf("state file %s is %w: %d bytes, at most %d", name, ErrTooLarge, size, maxBytes)
	return err
}

func notRegular(kind, name string) error {
	err := fmt.Errorf("state %s %s is %w", kind, name, ErrNotRegular)
	return err
}

func checkBound(maxBytes int64) error {
	if maxBytes < 1 || maxBytes > maxDocumentBytes {
		err := fmt.Errorf("state byte bound must be between 1 and %d, got %d", maxDocumentBytes, maxBytes)
		return err
	}
	return nil
}
