package state

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// SyncRoot syncs root's directory, making its entry changes durable. It does
// not close root. On Windows, which syncs only a directory opened for
// writing, its error matches [errors.ErrUnsupported], as every write's does.
func SyncRoot(ctx context.Context, root *os.Root) (err error) {
	if root == nil {
		err = errors.New("directory sync requires a root handle")
		return err
	}
	err = writePlatform()
	if err != nil {
		return err
	}
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return ctxErr
	}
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
	err = ctx.Err()
	return err
}
