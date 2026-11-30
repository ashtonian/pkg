package state

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// SyncRoot durably records directory-entry changes; the caller retains the directory handle.
func SyncRoot(ctx context.Context, root *os.Root) (err error) {
	if root == nil {
		err = errors.New("directory sync requires a root handle")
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
