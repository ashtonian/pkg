//go:build integration && (linux || darwin)

package state

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestControllerOwnershipRetainsItsFileIdentity(t *testing.T) {
	root := openRoot(t)
	first, err := LockFile(t.Context(), root, "controller.lock")
	require.NoError(t, err)
	_, err = LockFile(t.Context(), root, "controller.lock")
	require.ErrorIs(t, err, ErrLocked)
	require.EqualError(t, err, "lock state file controller.lock: state lock is already held")
	require.NoError(t, first.Close())
	second, err := LockFile(t.Context(), root, "controller.lock")
	require.NoError(t, err)

	// The first holder's descriptor number can be the second's by now.
	require.ErrorIs(t, first.Close(), os.ErrClosed)
	_, err = LockFile(t.Context(), root, "controller.lock")
	require.ErrorIs(t, err, ErrLocked)
	require.NoError(t, second.Close())

	_, err = LockFile(t.Context(), root, "../controller.lock")
	require.Error(t, err)
	require.NoError(t, root.Symlink("controller.lock", "alias.lock"))
	require.NoError(t, root.Mkdir("directory.lock", 0o700))
	for _, name := range []string{"alias.lock", "directory.lock"} {
		_, err = LockFile(t.Context(), root, name)
		require.ErrorIs(t, err, ErrNotRegular)
		require.EqualError(t, err, "state lock "+name+" is not a regular file")
	}
}

// macOS fails one of two opens that create the same file at once, unless the
// lock tries again.
func TestCallersThatCreateTheLockTogetherOnlyFindItHeld(t *testing.T) {
	root := openRoot(t)
	for round := range 200 {
		name := strconv.Itoa(round) + ".lock"
		start := make(chan struct{})
		var callers sync.WaitGroup
		errs := make([]error, 4)
		for caller := range errs {
			callers.Go(func() {
				<-start
				lock, err := LockFile(t.Context(), root, name)
				if err == nil {
					err = lock.Close()
				}
				errs[caller] = err
			})
		}
		close(start)
		callers.Wait()
		for _, err := range errs {
			if err != nil {
				require.ErrorIs(t, err, ErrLocked)
			}
		}
	}
}

func TestARemovedDirectoryHasNoLock(t *testing.T) {
	root := openRoot(t)
	require.NoError(t, os.Remove(root.Name()))
	_, err := LockFile(t.Context(), root, "run.lock")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestLockFileKeepsTheLockPrivate(t *testing.T) {
	root := openRoot(t)
	file := filepath.Join(root.Name(), "run.lock")
	require.NoError(t, os.WriteFile(file, []byte("kept"), 0o644))
	lock, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	require.NoError(t, lock.Close())
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	content, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "kept", string(content))
}

// The zero Lock holds nothing, and closing it must not close descriptor 0.
func TestAZeroLockHoldsNothing(t *testing.T) {
	var lock Lock
	require.ErrorIs(t, lock.Close(), os.ErrClosed)
}

// A lock nobody refers to any more stays held: losing the variable is a leak,
// not a silent release.
func TestADroppedLockStaysHeld(t *testing.T) {
	root := openRoot(t)
	_, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	for range 3 {
		runtime.GC()
	}
	_, err = LockFile(t.Context(), root, "run.lock")
	require.ErrorIs(t, err, ErrLocked)
}

// A command started while the lock is held has no copy of its descriptor, so a
// holder that dies releases the lock though the command lives on. Closing the
// descriptor alone, as a death does, leaves out the unlock in Close.
func TestACommandDoesNotInheritTheLock(t *testing.T) {
	root := openRoot(t)
	lock, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	command := exec.CommandContext(t.Context(), "sleep", "60")
	require.NoError(t, command.Start())
	defer func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}()
	require.NoError(t, syscall.Close(lock.descriptor))
	next, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	require.NoError(t, next.Close())
}

// A waiter tries again and again for a lock it does not hold, so an attempt
// changes the file only when its mode is wrong.
func TestALockAttemptSetsTheModeOnlyWhenItDiffers(t *testing.T) {
	root := openRoot(t)
	holder, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	created, err := root.Stat("run.lock")
	require.NoError(t, err)
	time.Sleep(20 * time.Millisecond) // more than the change time's resolution
	_, err = LockFile(t.Context(), root, "run.lock")
	require.ErrorIs(t, err, ErrLocked)
	attempted, err := root.Stat("run.lock")
	require.NoError(t, err)
	require.Equal(t, changeTime(t, created), changeTime(t, attempted))
	require.NoError(t, holder.Close())

	require.NoError(t, root.Chmod("run.lock", 0o644))
	lock, err := LockFile(t.Context(), root, "run.lock")
	require.NoError(t, err)
	require.NoError(t, lock.Close())
	locked, err := root.Stat("run.lock")
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), locked.Mode())
}

func TestLockFileWaitTakesALockSoonAfterItsRelease(t *testing.T) {
	root := openRoot(t)
	for _, held := range []time.Duration{0, time.Millisecond, 100 * time.Millisecond, time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			holder, err := LockFile(t.Context(), root, "run.lock")
			require.NoError(t, err)
			start := time.Now()
			go func() {
				time.Sleep(held)
				_ = holder.Close()
			}()
			lock, err := LockFileWait(t.Context(), root, "run.lock")
			require.NoError(t, err)
			require.NoError(t, lock.Close())
			waited := time.Since(start)
			require.GreaterOrEqual(t, waited, held)
			require.LessOrEqual(t, waited, held+longestLockWait)
		})
	}
}

func TestLockFileWaitEndsWithItsContext(t *testing.T) {
	root := openRoot(t)
	synctest.Test(t, func(t *testing.T) {
		holder, err := LockFile(t.Context(), root, "run.lock")
		require.NoError(t, err)
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 1234*time.Millisecond)
		defer cancel()
		lock, err := LockFileWait(ctx, root, "run.lock")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, ErrLocked)
		require.Nil(t, lock)
		require.Equal(t, 1234*time.Millisecond, time.Since(start), "the context ends a wait at once")
		require.NoError(t, holder.Close())
	})
}

// Only a held lock is waited for.
func TestLockFileWaitReturnsAnyOtherErrorAtOnce(t *testing.T) {
	root := openRoot(t)
	require.NoError(t, root.Mkdir("run.lock", 0o700))
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := LockFileWait(t.Context(), root, "run.lock")
		require.ErrorIs(t, err, ErrNotRegular)
		require.Zero(t, time.Since(start))
	})
}

func openRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	return root
}
