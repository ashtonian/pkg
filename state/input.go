package state

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

// ReadFile returns the exact bytes of the regular file at path, at most
// maximum long, following symlinks. It refuses a FIFO, device or directory
// without blocking. A missing file's error matches os.ErrNotExist. A context
// that ends before the end of the file is reached returns its error and no data.
func ReadFile(ctx context.Context, path string, maximum int64) (data []byte, err error) {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return nil, ctxErr
	}
	if path == "" || maximum < 1 || maximum > 128<<20 {
		err = errors.New("file read requires a path and a bound through 128 MiB")
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	matched := !info.Mode().IsRegular() || info.Size() > maximum
	if matched {
		err = errors.New("input must be a bounded regular file")
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|nonblockingReadFlag(), 0)
	if err != nil {
		return nil, err
	}
	data, err = readAndCloseRegular(ctx, file, info, maximum)
	return data, err
}

// ReadFileAt is ReadFile for the leaf name in root. It refuses a symlink.
func ReadFileAt(ctx context.Context, root *os.Root, name string, maximum int64) ([]byte, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	if root == nil || !stateName(name) || maximum < 1 || maximum > 128<<20 {
		err = errors.New("rooted file read requires a directory, leaf name and bounded size")
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	matched := !info.Mode().IsRegular() || info.Size() > maximum
	if matched {
		err = errors.New("rooted input must be a bounded regular file")
		return nil, err
	}
	file, err := root.OpenFile(name, os.O_RDONLY|nonblockingReadFlag(), 0)
	if err != nil {
		return nil, err
	}
	fileAt, err := readAndCloseRegular(ctx, file, info, maximum)
	return fileAt, err
}

func readAndCloseRegular(ctx context.Context, file *os.File, info os.FileInfo, maximum int64) (data []byte, err error) {
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	mode := opened.Mode()
	if !mode.IsRegular() || !os.SameFile(info, opened) {
		err = errors.New("input file identity changed while opening")
		return nil, err
	}
	data, err = readBytes(ctx, file, maximum)
	return data, err
}
func readBytes(ctx context.Context, input io.Reader, maximum int64) ([]byte, error) {
	var data []byte
	buffer := make([]byte, min(int64(64<<10), maximum+1))
	for {
		err := ctx.Err()
		if err != nil {
			return nil, err
		}
		count, err := input.Read(buffer[:min(int64(len(buffer)), maximum+1-int64(len(data)))])
		data = append(data, buffer[:count]...)
		if int64(len(data)) > maximum {
			err = errors.New("input exceeds its file byte bound")
			return nil, err
		}
		if errors.Is(err, io.EOF) {
			return data, nil
		}
		if err != nil {
			err = fmt.Errorf("read input: %w", err)
			return nil, err
		}
	}
}
