// Package process runs one command at a time with a deadline, a size cap on
// each captured stream, and cleanup of every process the command starts, on
// Linux and macOS. A [Supervisor] is immutable after [New] and safe for
// concurrent use; each [Supervisor.Run] owns its command's process group.
package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
}

// Result holds the command's captured output, each stream cut at the
// supervisor's limit. Run fills it on failure too. Output is never logged.
type Result struct {
	// PID is the process ID the command ran as. It has been reaped when Run
	// returns, so the system may already have reused it.
	PID            int
	Stdout, Stderr []byte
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

// WithGrace bounds how long Run waits after SIGTERM before SIGKILL, and how
// long it waits for the command's pipes to close after the command exits.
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

// New validates the policy. Defaults are 30s execution, 2s cleanup and 1 MiB per stream.
func New(options ...Option) (*Supervisor, error) {
	s := &Supervisor{timeout: 30 * time.Second, grace: 2 * time.Second, maxBytes: 1 << 20}
	for _, option := range options {
		option(s)
	}
	if s.timeout <= 0 || s.grace <= 0 || s.maxBytes <= 0 || s.maxBytes > 64<<20 {
		err := errors.New("subprocess deadlines and capture limits must be positive and bounded")
		return nil, err
	}
	return s, nil
}

// Run starts command in a new process group, waits for it, then kills any
// process left in the group. Its error matches:
//   - *exec.ExitError when the command exits nonzero or by a signal;
//   - ctx's error when ctx is done, and context.DeadlineExceeded when the
//     supervisor's timeout passes;
//   - [ErrOutputLimit] when a stream exceeds the cap;
//   - exec.ErrWaitDelay when the command exits but a process it started
//     still holds its output after the grace period;
//   - exec.ErrNotFound, among start errors, when Name is not found;
//   - [ErrUnsupportedPlatform] outside Linux and macOS.
//
// A command that leaves its process group, as a daemon does, escapes the
// cleanup.
func (s *Supervisor) Run(ctx context.Context, command Command) (Result, error) {
	var result Result
	if command.Name == "" {
		err := errors.New("subprocess executable is required")
		return result, err
	}
	deadline, cancelDeadline := context.WithTimeout(ctx, s.timeout)
	defer cancelDeadline()
	// work is also cancelled when a stream overflows, so that cmd.Cancel and
	// WaitDelay stop the group; only deadline's error is the caller's
	// cancellation or the timeout.
	work, stop := context.WithCancelCause(deadline)
	defer stop(nil)
	cmd := exec.CommandContext(work, command.Name, command.Args...)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = command.Dir, command.Env, command.ExtraFiles
	cmd.Stdin = bytes.NewReader(command.Input)
	cmd.WaitDelay = s.grace
	err := superviseGroup(cmd)
	if err != nil {
		return result, err
	}
	stopForOutput := func() { stop(ErrOutputLimit) }
	stdout, stderr := &capture{max: s.maxBytes, stop: stopForOutput}, &capture{max: s.maxBytes, stop: stopForOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Start()
	if err != nil {
		err = fmt.Errorf("start %s: %w", command.Name, err)
		return result, err
	}
	result.PID = cmd.Process.Pid
	waitErr := cmd.Wait()
	cleanupErr := killGroup(result.PID)
	result.Stdout, result.Stderr = stdout.data.Bytes(), stderr.data.Bytes()
	var outputErr error
	if stdout.exceeded || stderr.exceeded {
		outputErr = ErrOutputLimit
	}
	// Wait reports work's cancellation when the command exits cleanly after
	// an overflow stopped it; that stop is ErrOutputLimit, not the caller's.
	stoppedForOutput := deadline.Err() == nil && errors.Is(context.Cause(work), ErrOutputLimit)
	if stoppedForOutput && errors.Is(waitErr, context.Canceled) {
		waitErr = nil
	}
	err = errors.Join(waitErr, deadline.Err(), cleanupErr, outputErr)
	if err != nil {
		err = fmt.Errorf("execute %s: %w", command.Name, err)
		return result, err
	}
	return result, nil
}

type capture struct {
	stop     func()
	data     bytes.Buffer
	max      int
	exceeded bool
}

func (c *capture) Write(value []byte) (int, error) {
	remaining := c.max - c.data.Len()
	if len(value) > remaining {
		c.exceeded = true
		c.stop()
		written, err := c.data.Write(value[:remaining])
		err = errors.Join(ErrOutputLimit, err)
		return written, err
	}
	data, err := c.data.Write(value)
	return data, err
}

var _ io.Writer = (*capture)(nil)
