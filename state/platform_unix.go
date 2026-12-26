//go:build linux || darwin

package state

import (
	"errors"
	"os"
	"syscall"
)

func lockPlatform() error { return nil }

// lockDescriptor locks file and returns a second descriptor for it. flock(2)
// ties the lock to the open file the two share, so the lock outlives file.
func lockDescriptor(file *os.File) (int, error) {
	// A command started between the two calls would inherit the descriptor, and
	// the lock with it.
	syscall.ForkLock.RLock()
	descriptor, err := syscall.Dup(int(file.Fd()))
	if err == nil {
		syscall.CloseOnExec(descriptor)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		err = os.NewSyscallError("dup", err)
		return 0, err
	}
	err = syscall.Flock(descriptor, syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return descriptor, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrLocked
	} else {
		err = os.NewSyscallError("flock", err)
	}
	err = errors.Join(err, syscall.Close(descriptor))
	return 0, err
}

// unlock releases the lock before it closes the descriptor: a child between
// fork and exec holds a copy, which would keep the lock past the close.
func unlock(descriptor int) error {
	unlockErr := os.NewSyscallError("flock", syscall.Flock(descriptor, syscall.LOCK_UN))
	closeErr := os.NewSyscallError("close", syscall.Close(descriptor))
	err := errors.Join(unlockErr, closeErr)
	return err
}

func nonblockingReadFlag() int { return syscall.O_NONBLOCK }
