//go:build !windows

package state_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/ashtonian/pkg/state"
)

type receipt struct {
	Phase string `json:"phase"`
}

// Replace a document atomically, then read it back strictly, through a
// directory handle that a rename of the directory's path cannot redirect.
func ExampleWriteJSONAt() {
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
	err = state.WriteJSONAt(ctx, root, "receipt.json", 1<<20, receipt{Phase: "prepared"})
	if err != nil {
		panic(err)
	}
	err = state.WriteJSONAt(ctx, root, "receipt.json", 1<<20, receipt{Phase: "applied"})
	if err != nil {
		panic(err)
	}
	var got receipt
	err = state.ReadJSONStrictAt(ctx, root, "receipt.json", 1<<20, &got)
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Phase)
	// Output: applied
}

// Create a document only if no entry has its name, and tell "already there"
// apart from a failure.
func ExampleCreateJSONAt() {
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
	for _, phase := range []string{"first", "second"} {
		err = state.CreateJSONAt(ctx, root, "run.json", 1<<20, receipt{Phase: phase})
		switch {
		case errors.Is(err, fs.ErrExist):
			fmt.Println(phase, "found an existing run")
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
