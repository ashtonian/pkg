//go:build linux || darwin

package state_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ashtonian/pkg/state"
)

// Hold a lock for as long as the program runs, and recognise another holder.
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

// Wait for another holder to finish, for as long as the context allows.
func ExampleLockFileWait() {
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

	holder, err := state.LockFile(context.Background(), root, "controller.lock")
	if err != nil {
		panic(err)
	}
	defer func() { _ = holder.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = state.LockFileWait(ctx, root, "controller.lock")
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	// Output: true
}
