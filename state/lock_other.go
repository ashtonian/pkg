//go:build !linux && !darwin

package state

import (
	"errors"
	"os"
)

func lockController(*os.File) error {
	err := errors.New("local controller ownership requires Linux or macOS")
	return err
}
