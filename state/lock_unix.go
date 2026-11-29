//go:build linux || darwin

package state

import (
	"fmt"
	"os"
	"syscall"
)

func lockController(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		err = fmt.Errorf("local controller already active or lock unavailable: %w", err)
		return err
	}
	return nil
}
