package onepassword_test

import (
	"context"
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
