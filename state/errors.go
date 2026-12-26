package state

import (
	"errors"
	"fmt"
	"os"
)

// maxDocumentBytes is the largest bound a read or write takes.
const maxDocumentBytes = 128 << 20

// ErrTooLarge reports a file over the maxBytes of the read that asked for it,
// or a document over that of its write. The error that matches it names the
// file and the bound, and the size where it is known.
var ErrTooLarge = errors.New("over its byte bound")

// ErrNotRegular reports a directory, FIFO, device or socket where a read or a
// lock needs a regular file, or a symlink where it does not follow one. The
// error that matches it names the file.
var ErrNotRegular = errors.New("not a regular file")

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

func checkLeaf(root *os.Root, name string) error {
	if root == nil {
		err := errors.New("state root must not be nil")
		return err
	}
	if !stateName(name) {
		err := fmt.Errorf("state name %q must be one leaf name", name)
		return err
	}
	return nil
}
