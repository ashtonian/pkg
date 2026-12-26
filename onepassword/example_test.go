package onepassword_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/onepassword"
	"github.com/ashtonian/pkg/process"
)

type fixtureRunner struct{}

func (fixtureRunner) Run(context.Context, process.Command) (process.Result, error) {
	r := process.Result{Stdout: []byte(`[{"id":"item","title":"example","vault":{"id":"vault"}}]`)}
	return r, nil
}

// A fixture runner stands in for the native CLI, as in tests.
func ExampleClient_List() {
	client, err := onepassword.New(onepassword.WithRunner(fixtureRunner{}))
	if err != nil {
		panic(err)
	}
	items, err := client.List(context.Background(), "example-vault")
	if err != nil {
		panic(err)
	}
	fmt.Println(items[0].Title)
	// Output: example
}

type overflowingRunner struct{}

func (overflowingRunner) Run(context.Context, process.Command) (process.Result, error) {
	return process.Result{}, process.ErrOutputLimit
}

// Branch on the failure classes. None carries op's diagnostics, which can hold
// secrets; an ErrExit is an *ExitError with op's exit code.
func ExampleClient_List_errors() {
	client, err := onepassword.New(onepassword.WithRunner(overflowingRunner{}))
	if err != nil {
		panic(err)
	}
	_, err = client.List(context.Background(), "example-vault")
	switch {
	case errors.Is(err, process.ErrOutputLimit):
		fmt.Println("raise Policy.MaxNativeBytes")
	case errors.Is(err, context.DeadlineExceeded):
		fmt.Println("raise Policy.ListTimeout, or unlock op sooner")
	case errors.Is(err, process.ErrUnsupportedPlatform):
		fmt.Println("run on Linux or macOS")
	case errors.Is(err, onepassword.ErrNotRunnable):
		fmt.Println("install op, or correct WithExecutable")
	case errors.Is(err, onepassword.ErrExit):
		fmt.Println("check op sign-in and vault access")
	case err != nil:
		fmt.Println("list the vault:", err)
	}
	// Output: raise Policy.MaxNativeBytes
}

// Native use: size the process supervisor from the same policy the client
// enforces, then read metadata, items and references. It needs an installed,
// signed-in op CLI, so it is compiled but not run.
func ExampleNewRunner() {
	ctx := context.Background()
	policy := onepassword.DefaultPolicy()
	runner, err := onepassword.NewRunner(policy)
	if err != nil {
		panic(err)
	}
	client, err := onepassword.New(onepassword.WithRunner(runner), onepassword.WithPolicy(policy))
	if err != nil {
		panic(err)
	}
	metadata, err := client.List(ctx, "Engineering")
	if err != nil {
		panic(err)
	}
	items, err := client.Get(ctx, "Engineering", metadata)
	if err != nil {
		panic(err)
	}
	for id, item := range items {
		fmt.Println(id, item.Title, len(item.Fields))
	}
	token, err := client.Read(ctx, "op://Engineering/deploy/token")
	if err != nil {
		panic(err)
	}
	_ = token // sensitive: never log it
}
