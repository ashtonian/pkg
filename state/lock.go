package state

import (
	"context"
	"errors"
	"os"
)

// ErrLocked reports that another open lock file holds the lock LockFile
// asked for, in this process or another.
var ErrLocked = errors.New("state lock is already held")

// LockFile takes an exclusive lock on the rooted file name, creating it with
// mode 0600, without waiting: when another holder has it, the error matches
// [ErrLocked]. The lock lasts until the returned file is closed, the process
// exits, or the file becomes unreachable and the garbage collector closes it,
// so keep the file referenced for as long as the lock must hold, as with
// defer lock.Close() in main. Cooperating processes must lock the same file
// in the same trusted directory; a name that is a symlink or not a regular
// file is refused. Outside Linux and macOS it creates nothing and its error
// matches [errors.ErrUnsupported].
func LockFile(ctx context.Context, root *os.Root, name string) (file *os.File, err error) {
	ctxErr := ctx.Err()
	if ctxErr != nil {
		return nil, ctxErr
	}
	if root == nil || !stateName(name) {
		err = errors.New("controller lock requires a rooted leaf name")
		return nil, err
	}
	err = lockPlatform()
	if err != nil {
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
