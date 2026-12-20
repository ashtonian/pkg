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

// Branch on the failure classes. Any other native failure reads as an access
// error, without op's diagnostics, which can hold secrets.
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
	case err != nil:
		fmt.Println("check op sign-in and vault access")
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
