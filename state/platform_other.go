//go:build !linux && !darwin

package state

import (
	"errors"
	"fmt"
	"os"
)

// lockPlatform refuses LockFile before it creates anything: the lock is
// flock(2), which only Linux and macOS give it here.
func lockPlatform() error {
	err := fmt.Errorf("state locks require Linux or macOS: %w", errors.ErrUnsupported)
	return err
}

func lockDescriptor(*os.File) (int, error) {
	err := lockPlatform()
	return 0, err
}

func unlock(int) error {
	err := lockPlatform()
	return err
}

func nonblockingReadFlag() int { return 0 }
