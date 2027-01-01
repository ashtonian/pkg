package state

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

// ReadFile returns the exact bytes of the regular file at path, at most
// maxBytes long, following symlinks wherever they lead, which no [Dir] does. It
// is for a file another program manages. A larger file's error matches
// [ErrTooLarge]. It refuses a FIFO, device or directory without blocking, with
// [ErrNotRegular]. A missing file's error matches os.ErrNotExist. A context
// that ends before the end of the file is reached returns its error and no data.
func ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	if path == "" {
		err = errors.New("state path must not be empty")
		return nil, err
	}
	err = checkBound(maxBytes)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	err = checkInput(info, path, maxBytes)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|nonblockingReadFlag(), 0)
	if err != nil {
		return nil, err
	}
	data, err := readAndCloseRegular(ctx, file, path, info, maxBytes)
	return data, err
}

func regular(info os.FileInfo) bool {
	mode := info.Mode()
	ok := mode.IsRegular()
	return ok
}

// checkInput refuses what a read was asked for before it is opened: opening a
// device can have effects of its own.
func checkInput(info os.FileInfo, name string, maxBytes int64) error {
	if !regular(info) {
		err := notRegular("file", name)
		return err
	}
	size := info.Size()
	if size > maxBytes {
		err := tooLarge(name, size, maxBytes)
		return err
	}
	return nil
}

func readAndCloseRegular(ctx context.Context, file *os.File, name string, info os.FileInfo, maxBytes int64) (data []byte, err error) {
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !regular(opened) || !os.SameFile(info, opened) {
		err = fmt.Errorf("state file %s changed while it was opened", name)
		return nil, err
	}
	size := opened.Size()
	data, err = readBytes(ctx, file, name, size, maxBytes)
	return data, err
}

// readChunk is the most one read asks for, so that a context that ends stops
// the read of a large file.
const readChunk = 64 << 10

// readBytes reads input, the file called name, whose size was size when it was
// opened.
func readBytes(ctx context.Context, input io.Reader, name string, size, maxBytes int64) ([]byte, error) {
	// One byte more than the size shows the end without growing data.
	data := make([]byte, 0, min(size, maxBytes)+1)
	for {
		err := ctx.Err()
		if err != nil {
			return nil, err
		}
		free := data[len(data):cap(data)]
		count, err := input.Read(free[:min(len(free), readChunk)])
		data = data[:len(data)+count]
		if int64(len(data)) > maxBytes {
			// The file grew after its size was checked, by an amount not known.
			err = fmt.Errorf("state file %s is %w: at most %d bytes", name, ErrTooLarge, maxBytes)
			return nil, err
		}
		if errors.Is(err, io.EOF) {
			return data, nil
		}
		if err != nil {
			err = fmt.Errorf("read input: %w", err)
			return nil, err
		}
		if len(data) == cap(data) {
			data = slices.Grow(data, readChunk)
		}
	}
}
