//go:build linux || darwin

package state_test

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/ashtonian/pkg/state"
)

// Hold a lock for as long as the program runs, and recognise another holder.
// Keep the returned file referenced: closing it, or letting the garbage
// collector close it, releases the lock.
func ExampleLockFile() {
	directory, err := os.MkdirTemp("", "state-example-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	root, err := os.OpenRoot(directory)
	if err != nil {
		panic(err)
	}
	defer func() { _ = root.Close() }()

	ctx := context.Background()
	lock, err := state.LockFile(ctx, root, "controller.lock")
	if err != nil {
		panic(err)
	}
	defer func() { _ = lock.Close() }()

	_, err = state.LockFile(ctx, root, "controller.lock")
	fmt.Println(errors.Is(err, state.ErrLocked))
	// Output: true
}
