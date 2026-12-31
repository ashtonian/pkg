// Package process runs one command at a time with a deadline, a size cap on
// each captured stream, and process group cleanup on
// Linux and macOS. A [Supervisor] is immutable after [New] and safe for
// concurrent use; each [Supervisor.Run] owns its command's process group.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// ErrOutputLimit indicates a subprocess exceeded its capture bound.
var ErrOutputLimit = errors.New("subprocess output exceeds capture limit")

// ErrUnsupportedPlatform indicates process-group supervision is unavailable.
var ErrUnsupportedPlatform = errors.New("subprocess supervision requires Linux or macOS")

// Command declares one process to run. It runs no shell: Name and Args are
// the executable and its arguments as given.
type Command struct {
	// Name is the executable, looked up in PATH when it has no separator.
	Name string
	// Args are the arguments after Name.
	Args []string
	// Input is the command's whole standard input.
	Input []byte
	// Dir is the working directory; empty inherits the caller's.
	Dir string
	// Env is the whole environment; nil inherits the caller's, and an empty
	// slice passes none.
	Env []string
	// ExtraFiles are inherited as descriptors 3 and up. The caller owns and
	// closes them; Run does not.
	ExtraFiles []*os.File
	// Output, when set, takes stdout and stderr as the command writes them,
	// for a command someone follows. The Result then holds neither, and
	// WithMaxOutputBytes has no part in it. An *os.File, such as os.Stdout,
	// goes to the command itself, which sees a terminal if it is one. Any other
	// writer gets both streams from one goroutine, in the order they were
	// written; its error stops the command, and Run waits for its Write to
	// return.
	Output io.Writer
}

// Result holds the command's captured output, each stream cut at the
// supervisor's limit, or neither when the Command has an Output, and how it
// ended. Run fills it on failure too. Output is never logged.
type Result struct {
	// PID is the process ID the command ran as. It has been reaped when Run
	// returns, so the system may already have reused it.
	PID            int
	Stdout, Stderr []byte
	// ExitCode is the command's exit status, or -1 when it has none: it did not
	// start, or a signal ended it.
	ExitCode int
	// Duration is how long Run took from the command's start until it had
	// exited, its output was closed and its process group was gone.
	Duration time.Duration
}

// Supervisor owns timeout, process-group cleanup and output bounds for each Run.
type Supervisor struct {
	timeout, grace time.Duration
	maxBytes       int
}

// Option changes a supervisor's validated execution policy.
type Option func(*Supervisor)

// WithTimeout sets the deadline for the command. When it passes, Run sends
// SIGTERM to the process group and waits up to the grace period before
// killing it, so Run can return as late as timeout plus grace.
func WithTimeout(timeout time.Duration) Option {
	option := func(s *Supervisor) { s.timeout = timeout }
	return option
}

// WithGrace bounds how long Run waits for the process group to stop and close
// its output: after SIGTERM, before SIGKILL, and after the command exits,
// before it kills the processes the command left.
func WithGrace(grace time.Duration) Option {
	option := func(s *Supervisor) { s.grace = grace }
	return option
}

// WithMaxOutputBytes caps stdout and stderr, each on its own, at most 64 MiB.
// A stream that exceeds it stops the command, as a cancellation would, and
// Run's error matches [ErrOutputLimit].
func WithMaxOutputBytes(limit int) Option {
	option := func(s *Supervisor) { s.maxBytes = limit }
	return option
}

// maxOutputLimit is the most WithMaxOutputBytes accepts.
const maxOutputLimit = 64 << 20

// New validates the policy, naming the first option it refuses. Defaults are
// 30s execution, 2s cleanup and 1 MiB per stream. Outside Linux and macOS it
// returns [ErrUnsupportedPlatform].
func New(options ...Option) (*Supervisor, error) {
	s := &Supervisor{timeout: 30 * time.Second, grace: 2 * time.Second, maxBytes: 1 << 20}
	for _, option := range options {
		option(s)
	}
	if s.timeout <= 0 {
		err := fmt.Errorf("process: timeout must be positive, got %s", s.timeout)
		return nil, err
	}
	if s.grace <= 0 {
		err := fmt.Errorf("process: grace must be positive, got %s", s.grace)
		return nil, err
	}
	if s.maxBytes < 1 || s.maxBytes > maxOutputLimit {
		err := fmt.Errorf("process: max output bytes must be between 1 and %d, got %d", maxOutputLimit, s.maxBytes)
		return nil, err
	}
	err := platform()
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Run starts command in a new process group, waits for it, then kills any
// process left in the group. It reaps the command only after its last signal
// to the group, so a signal never reaches another group that reused the ID.
//
// A run that fails returns an *[Error], whose Reason says why. It matches:
//   - *exec.ExitError when the command exits nonzero or by a signal;
//   - ctx's error when ctx is done, and context.DeadlineExceeded when the
//     supervisor's timeout passes; a ctx that is done already starts nothing,
//     and the Result has no PID;
//   - [ErrOutputLimit] when a stream exceeds the cap;
//   - the Output writer's error when a write to it fails;
//   - exec.ErrWaitDelay when the command exits but a process it started
//     still holds its output after the grace period, which Run cannot tell
//     when Output is an *os.File;
//   - exec.ErrNotFound, among start errors, when Name is not found.
//
// A command that leaves its process group, as a daemon does, escapes the
// cleanup.
func (s *Supervisor) Run(ctx context.Context, command Command) (Result, error) {
	if command.Name == "" {
		err := errors.New("subprocess executable is required")
		notRun := Result{ExitCode: -1}
		return notRun, err
	}
	result, err := s.run(ctx, command)
	return result, err
}
