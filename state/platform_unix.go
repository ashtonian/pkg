//go:build linux || darwin

package state

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func lockPlatform() error { return nil }

func lockController(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = fmt.Errorf("%w: %w", ErrLocked, err)
		return err
	}
	if err != nil {
		err = fmt.Errorf("locking state file: %w", err)
		return err
	}
	return nil
}

func nonblockingReadFlag() int { return syscall.O_NONBLOCK }
