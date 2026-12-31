package state

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync/atomic"
	"time"
)

// ErrLocked reports that another holder, in this process or another, has the
// lock [LockFile] asked for.
var ErrLocked = errors.New("state lock is already held")

// LockFileWait's step between tries starts at the first and doubles up to the
// longest.
const (
	firstLockWait   = 10 * time.Millisecond
	longestLockWait = 250 * time.Millisecond
)

// Lock is a held lock from [LockFile] or [LockFileWait]. It lasts until Close
// or the end of the process: a Lock dropped without Close stays held, and keeps
// its descriptor open. Its methods are safe for concurrent use.
type Lock struct {
	descriptor int
	held       atomic.Bool
}

// Close releases the lock and leaves its file in place. A second Close releases
// nothing and returns [os.ErrClosed].
func (l *Lock) Close() error {
	held := l.held.Swap(false)
	if !held {
		return os.ErrClosed
	}
	err := unlock(l.descriptor)
	if err != nil {
		err = fmt.Errorf("release state lock: %w", err)
		return err
	}
	return nil
}

// LockFile takes an exclusive lock on the leaf name in root, creating the file
// with mode 0600, without waiting: when another holder has it, the error
// matches [ErrLocked]. Commands the process starts do not inherit the lock.
//
// Cooperating processes must lock the same file in the same trusted directory.
// A name that is a symlink or not a regular file is refused with
// [ErrNotRegular]. Outside Linux and macOS it creates nothing and its error
// matches [errors.ErrUnsupported].
func LockFile(ctx context.Context, root *os.Root, name string) (lock *Lock, err error) {
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	err = checkLeaf(root, name)
	if err != nil {
		return nil, err
	}
	err = lockPlatform()
	if err != nil {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && !regular(info) {
		err = notRegular("lock", name)
		return nil, err
	}
	file, err := openLock(root, name)
	if err != nil {
		return nil, err
	}
	// The lock holds a descriptor of its own, so this one closes either way.
	defer func() {
		closeErr := file.Close()
		if closeErr == nil {
			return
		}
		err = errors.Join(err, closeErr)
		if lock != nil {
			err = errors.Join(err, lock.Close())
			lock = nil
		}
	}()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	entry, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !regular(opened) || !regular(entry) || !os.SameFile(opened, entry) {
		err = fmt.Errorf("state lock %s changed while it was opened", name)
		return nil, err
	}
	// Only when it differs: a waiter tries again and again, and each chmod
	// would rewrite the change time of a file another holder has locked.
	mode := opened.Mode()
	if mode != 0o600 {
		err = file.Chmod(0o600)
		if err != nil {
			return nil, err
		}
	}
	descriptor, err := lockDescriptor(file)
	if err != nil {
		err = fmt.Errorf("lock state file %s: %w", name, err)
		return nil, err
	}
	lock = &Lock{descriptor: descriptor}
	lock.held.Store(true)
	return lock, nil
}

// openLock opens name in root, creating it if need be. When two callers create
// it at once, macOS fails the slower one with ENOENT: its openat looks the name
// up again without the directory it was given. The file is there by then, so a
// second try opens it.
func openLock(root *os.Root, name string) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		file, err = root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	}
	return file, err
}

// LockFileWait is LockFile that waits for the lock while another holder has it,
// until ctx ends, whose error it then returns. Any other error ends the wait.
//
// It tries at once, then after a step that starts at 10 ms and doubles up to
// 250 ms, each wait drawn at random from the upper half of its step. The lock
// goes to whoever tries first after a release: waiters have no order.
func LockFileWait(ctx context.Context, root *os.Root, name string) (*Lock, error) {
	step := firstLockWait
	for {
		lock, err := LockFile(ctx, root, name)
		if !errors.Is(err, ErrLocked) {
			return lock, err
		}
		half := step / 2
		timer := time.NewTimer(half + rand.N(half))
		select {
		case <-ctx.Done():
			timer.Stop()
			err = fmt.Errorf("wait for state lock %s: %w", name, ctx.Err())
			return nil, err
		case <-timer.C:
		}
		step = min(2*step, longestLockWait)
	}
}
