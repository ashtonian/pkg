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
func ExampleDir_Lock() {
	directory, err := os.MkdirTemp("", "state-example-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	dir, err := state.OpenDir(directory)
	if err != nil {
		panic(err)
	}
	defer func() { _ = dir.Close() }()

	ctx := context.Background()
	lock, err := dir.Lock(ctx, "controller.lock")
	if err != nil {
		panic(err)
	}
	defer func() { _ = lock.Close() }()

	_, err = dir.Lock(ctx, "controller.lock")
	fmt.Println(errors.Is(err, state.ErrLocked))
	// Output: true
}

// Wait for another holder to finish, for as long as the context allows.
func ExampleDir_LockWait() {
	directory, err := os.MkdirTemp("", "state-example-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	dir, err := state.OpenDir(directory)
	if err != nil {
		panic(err)
	}
	defer func() { _ = dir.Close() }()

	holder, err := dir.Lock(context.Background(), "controller.lock")
	if err != nil {
		panic(err)
	}
	defer func() { _ = holder.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = dir.LockWait(ctx, "controller.lock")
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	// Output: true
}
