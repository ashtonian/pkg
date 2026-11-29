package state

import (
	"context"
	"errors"
	"os"
)

// LockFile holds nonblocking process-lifetime ownership until the returned file closes.
// Cooperating controllers must share the same trusted directory and leaf identity.
func LockFile(ctx context.Context, root *os.Root, name string) (file *os.File, err error) {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return nil, ctxErr
	}
	if root == nil || !stateName(name) {
		err = errors.New("controller lock requires a rooted leaf name")
		return nil, err
	}
	info, lstatErr := root.Lstat(name)
	matched := lstatErr == nil && !info.Mode().IsRegular()
	if matched {
		err = errors.New("controller lock must be a regular file")
		return nil, err
	} else if lstatErr != nil && !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, lstatErr
	}
	file, err = root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func(owned *os.File) {
		if err != nil {
			err = errors.Join(err, owned.Close())
			file = nil
		}
	}(file)
	err = file.Chmod(0o600)
	if err != nil {
		return file, err
	}
	opened, err := file.Stat()
	if err != nil {
		return file, err
	}
	entry, err := root.Lstat(name)
	if err != nil {
		return file, err
	}
	matched = !opened.Mode().IsRegular() || !entry.Mode().IsRegular() || !os.SameFile(opened, entry)
	if matched {
		err = errors.New("controller lock identity changed")
		return file, err
	}
	err = lockController(file)
	if err != nil {
		return file, err
	}
	return file, nil
}
