//go:build windows

package state

import (
	"errors"
	"fmt"
)

// writePlatform refuses a write before it creates anything. Windows syncs
// only a directory opened for writing, and os.Root opens one for reading, so
// a write would publish its document and then fail to make the entry durable.
func writePlatform() error {
	err := fmt.Errorf("state writes require Linux or macOS: Windows cannot sync a directory opened for reading: %w", errors.ErrUnsupported)
	return err
}
