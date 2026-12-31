//go:build !windows

package state_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/ashtonian/pkg/state"
)

type receipt struct {
	Phase string `json:"phase"`
}

// Replace a document atomically, then read it back strictly, through a
// directory that a rename of its path cannot redirect.
func ExampleDir_WriteJSON() {
	directory, err := os.MkdirTemp("", "state-example-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	dir, err := state.OpenDir(directory, state.WithMaxBytes(64<<10))
	if err != nil {
		panic(err)
	}
	defer func() { _ = dir.Close() }()

	ctx := context.Background()
	err = dir.WriteJSON(ctx, "receipt.json", receipt{Phase: "prepared"})
	if err != nil {
		panic(err)
	}
	err = dir.WriteJSON(ctx, "receipt.json", receipt{Phase: "applied"})
	if err != nil {
		panic(err)
	}
	var got receipt
	err = dir.ReadJSONStrict(ctx, "receipt.json", &got)
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Phase)
	// Output: applied
}

// Create a document only if no entry has its name, and tell "already there"
// and "there, but perhaps not durable" apart from a failure.
func ExampleDir_CreateJSON() {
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
	for _, phase := range []string{"first", "second"} {
		err = dir.CreateJSON(ctx, "run.json", receipt{Phase: phase})
		switch {
		case errors.Is(err, fs.ErrExist):
			fmt.Println(phase, "found an existing run")
		case errors.Is(err, state.ErrPublished):
			fmt.Println(phase, "created the run:", err)
		case err != nil:
			panic(err)
		default:
			fmt.Println(phase, "created the run")
		}
	}
	// Output:
	// first created the run
	// second found an existing run
}

// Remove what crashed writes left behind when the program starts.
func ExampleDir_Sweep() {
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

	removed, err := dir.Sweep(context.Background(), time.Hour)
	if err != nil {
		panic(err)
	}
	fmt.Println(removed)
	// Output: 0
}

// Key order and whitespace do not change a digest; a document with a
// duplicate member name has none.
func ExampleJSONDigest() {
	compact, err := state.JSONDigest([]byte(`{"phase":"applied","size":9007199254740993}`))
	if err != nil {
		panic(err)
	}
	indented, err := state.JSONDigest([]byte("{\n  \"size\": 9007199254740993,\n  \"phase\": \"applied\"\n}\n"))
	if err != nil {
		panic(err)
	}
	fmt.Println(compact == indented, state.ValidSHA256(compact))
	_, err = state.JSONDigest([]byte(`{"phase":"applied","phase":"prepared"}`))
	fmt.Println(err != nil)
	// Output:
	// true true
	// true
}
