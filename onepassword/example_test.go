package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ashtonian/pkg/onepassword"
	"github.com/ashtonian/pkg/process"
)

type fixtureRunner struct{}

func (fixtureRunner) Run(context.Context, process.Command) (process.Result, error) {
	r := process.Result{Stdout: []byte(`[{"id":"item","title":"example","vault":{"id":"vault"}}]`)}
	return r, nil
}

// A fixture runner stands in for op, as in tests.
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

// With no options, New runs the op in PATH with the default policy. This needs an
// installed, signed-in op, so it is compiled but not run.
func ExampleNew() {
	ctx := context.Background()
	client, err := onepassword.New()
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

// New checks its options and runs nothing, so a policy that is out of bounds
// fails before op is needed.
func ExampleWithPolicy() {
	policy := onepassword.DefaultPolicy()
	policy.ListTimeout = 10 * time.Minute
	policy.BatchSize = 500
	_, err := onepassword.New(onepassword.WithPolicy(policy))
	fmt.Println(err)
	// Output: onepassword: Policy.BatchSize must be between 1 and 128, got 500
}

// Give New a supervisor of its own only to set what the policy does not, such
// as the grace period between SIGTERM and SIGKILL.
func ExampleNewRunner() {
	policy := onepassword.DefaultPolicy()
	runner, err := onepassword.NewRunner(policy, process.WithGrace(5*time.Second))
	if err != nil {
		panic(err)
	}
	client, err := onepassword.New(onepassword.WithRunner(runner), onepassword.WithPolicy(policy))
	if err != nil {
		panic(err)
	}
	_ = client
}

// A printed field shows [REDACTED] in place of its value, which code reads from
// Value.
func ExampleField() {
	field := onepassword.Field{ID: "token", Label: "deploy token", Value: "example-secret"}
	fmt.Println(field)
	fmt.Println(len(field.Value))
	// Output:
	// {token   <nil> deploy token [REDACTED]}
	// 14
}
