//go:build linux || darwin

package process_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ashtonian/pkg/process"
)

// Give each Run a deadline, a grace period for cleanup and a cap on each
// stream; pass input on stdin and read the captured output.
func ExampleSupervisor_Run() {
	supervisor, err := process.New(
		process.WithTimeout(10*time.Second),
		process.WithGrace(time.Second),
		process.WithMaxOutputBytes(64<<10),
	)
	if err != nil {
		panic(err)
	}
	result, err := supervisor.Run(context.Background(), process.Command{
		Name:  "sh",
		Args:  []string{"-c", `read name; printf 'hello %s' "$name"`},
		Input: []byte("world\n"),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(string(result.Stdout))
	// Output: hello world
}

// A stream over the cap stops the command; the result keeps the output up
// to the cap.
func ExampleSupervisor_Run_outputLimit() {
	supervisor, err := process.New(process.WithMaxOutputBytes(4))
	if err != nil {
		panic(err)
	}
	result, err := supervisor.Run(context.Background(), process.Command{Name: "printf", Args: []string{"123456789"}})
	fmt.Println(errors.Is(err, process.ErrOutputLimit), string(result.Stdout))
	// Output: true 1234
}

// Output shows a long command's progress to whoever started it; nothing is
// kept in the result.
func ExampleSupervisor_Run_follow() {
	supervisor, err := process.New(process.WithTimeout(10 * time.Minute))
	if err != nil {
		panic(err)
	}
	_, err = supervisor.Run(context.Background(), process.Command{
		Name:   "sh",
		Args:   []string{"-c", "echo copying; echo done"},
		Output: os.Stdout,
	})
	if err != nil {
		panic(err)
	}
	// Output:
	// copying
	// done
}

// The error says why a run failed; the result has the exit code and stderr.
func ExampleSupervisor_Run_exitStatus() {
	supervisor, err := process.New()
	if err != nil {
		panic(err)
	}
	result, err := supervisor.Run(context.Background(), process.Command{Name: "sh", Args: []string{"-c", "echo denied >&2; exit 3"}})
	failure, failed := errors.AsType[*process.Error](err)
	if failed {
		fmt.Printf("%s %d: %s", failure.Reason, result.ExitCode, result.Stderr)
	}
	// Output: exit 3: denied
}
