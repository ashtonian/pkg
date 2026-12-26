package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
)

// SyncRoot syncs root's directory, making its entry changes durable. It checks
// ctx before it starts and not again, and does not close root. On Windows,
// which syncs only a directory opened for writing, its error matches
// [errors.ErrUnsupported], as every write's does.
func SyncRoot(ctx context.Context, root *os.Root) error {
	if root == nil {
		err := errors.New("directory sync requires a root handle")
		return err
	}
	err := writePlatform()
	if err != nil {
		return err
	}
	err = ctx.Err()
	if err != nil {
		return err
	}
	err = syncDirectory(root)
	return err
}

func syncDirectory(root *os.Root) (err error) {
	directory, err := root.Open(".")
	if err != nil {
		err = fmt.Errorf("open state directory: %w", err)
		return err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	syncErr := directory.Sync()
	if syncErr != nil {
		err = fmt.Errorf("sync state directory: %w", syncErr)
		return err
	}
	return nil
}

// writePlatform refuses a write before it creates anything. Windows syncs
// only a directory opened for writing, and os.Root opens one for reading, so
// a write would publish its document and then fail to make the entry durable.
func writePlatform() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	err := fmt.Errorf("state writes require Linux or macOS: Windows cannot sync a directory opened for reading: %w", errors.ErrUnsupported)
	return err
}
