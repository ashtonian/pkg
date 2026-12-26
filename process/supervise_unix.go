//go:build linux || darwin

package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// run starts command as the leader of a new process group and supervises it.
// Only the final cmd.Wait reaps the leader, after the last signal to the
// group: until then the leader, running or a zombie, holds its PID and so the
// group ID, and a signal cannot reach a group that reused the ID.
func (s *Supervisor) run(ctx context.Context, command Command) (Result, error) {
	var result Result
	err := ctx.Err()
	if err != nil {
		err = fmt.Errorf("execute %s: %w", command.Name, err)
		return result, err
	}
	deadline, cancelDeadline := context.WithTimeout(ctx, s.timeout)
	defer cancelDeadline()
	// work also ends when a stream overflows; only deadline's error is the
	// caller's cancellation or the timeout.
	work, stop := context.WithCancel(deadline)
	defer stop()

	pipes, err := openPipes()
	if err != nil {
		return result, err
	}
	cmd := exec.Command(command.Name, command.Args...) //nolint:noctx // run signals the group itself; exec's context kill could race the reap
	cmd.Dir, cmd.Env, cmd.ExtraFiles = command.Dir, command.Env, command.ExtraFiles
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipes.childStdin, pipes.childStdout, pipes.childStderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startErr := cmd.Start()
	childCloseErr := pipes.closeChildEnds()
	if startErr != nil {
		parentCloseErr := pipes.closeParentEnds()
		err = fmt.Errorf("start %s: %w", command.Name, startErr)
		err = errors.Join(err, childCloseErr, parentCloseErr)
		return result, err
	}
	result.PID = cmd.Process.Pid

	exited := make(chan error, 1)
	go func() { exited <- awaitExit(result.PID) }()
	stdout := &capture{max: s.maxBytes, stop: stop}
	stderr := &capture{max: s.maxBytes, stop: stop}
	var output sync.WaitGroup
	output.Go(func() { stdout.collect(pipes.stdout) })
	output.Go(func() { stderr.collect(pipes.stderr) })
	outputClosed := make(chan struct{})
	go func() {
		output.Wait()
		close(outputClosed)
	}()
	var input sync.WaitGroup
	var inputErr error
	input.Go(func() { inputErr = feed(pipes.stdin, command.Input) })

	outcome := s.supervise(work, cmd.Process, exited, outputClosed)
	// Read once, here: a deadline that passes during the cleanup below did not
	// end the command.
	endedErr := deadline.Err()
	killErr := signalGroup(result.PID, syscall.SIGKILL)
	cutErr := pipes.cut()
	<-outputClosed
	input.Wait()
	waitErr := cmd.Wait()

	result.Stdout, result.Stderr = stdout.data.Bytes(), stderr.data.Bytes()
	var lingerErr, outputErr error
	if outcome.lingering {
		lingerErr = exec.ErrWaitDelay
	}
	if stdout.exceeded || stderr.exceeded {
		outputErr = ErrOutputLimit
	}
	cleanupErr := errors.Join(outcome.err, killErr, cutErr, childCloseErr, stdout.err, stderr.err, inputErr)
	err = errors.Join(waitErr, endedErr, lingerErr, outputErr, cleanupErr)
	if err != nil {
		err = fmt.Errorf("execute %s: %w", command.Name, err)
		return result, err
	}
	return result, nil
}

type supervision struct {
	// lingering reports that the leader exited but the group still held its
	// output when the grace period ended.
	lingering bool
	err       error
}

// supervise returns once the leader has exited, leaving it unreaped. After
// the leader exits by itself, the rest of the group has the grace period to
// close its output. When work ends first, the group gets SIGTERM, then
// SIGKILL once the grace period passes.
func (s *Supervisor) supervise(work context.Context, leader *os.Process, exited <-chan error, outputClosed <-chan struct{}) supervision {
	var outcome supervision
	select {
	case exitErr := <-exited:
		if exitErr != nil {
			// Whether the leader exited is unknown, and cmd.Wait would block on it.
			killErr := killLeader(leader)
			outcome.err = errors.Join(exitErr, killErr)
			return outcome
		}
		grace := time.NewTimer(s.grace)
		defer grace.Stop()
		select {
		case <-outputClosed:
		case <-work.Done():
		case <-grace.C:
			outcome.lingering = true
		}
		return outcome
	case <-work.Done():
	}

	termErr := signalGroup(leader.Pid, syscall.SIGTERM)
	grace := time.NewTimer(s.grace)
	defer grace.Stop()
	select {
	case exitErr := <-exited:
		outcome.err = errors.Join(termErr, exitErr)
	case <-grace.C:
		killErr := killLeader(leader)
		exitErr := <-exited
		outcome.err = errors.Join(termErr, killErr, exitErr)
		return outcome
	}
	select {
	case <-outputClosed:
	case <-grace.C:
		outcome.lingering = true
	}
	return outcome
}

// killLeader kills the group and the leader itself, which may have left it.
func killLeader(leader *os.Process) error {
	groupErr := signalGroup(leader.Pid, syscall.SIGKILL)
	leaderErr := leader.Kill()
	if errors.Is(leaderErr, os.ErrProcessDone) {
		leaderErr = nil
	}
	err := errors.Join(groupErr, leaderErr)
	return err
}

// signalGroup signals the process group pid leads. The caller must not have
// reaped the leader.
func signalGroup(pid int, signal syscall.Signal) error {
	err := syscall.Kill(-pid, signal)
	if groupGone(err) {
		return nil
	}
	if err != nil {
		err = fmt.Errorf("signal process group %d: %w", pid, err)
		return err
	}
	return nil
}

// pipes holds both ends of the command's stdin, stdout and stderr. The child
// ends are closed once the command starts. The goroutines that feed and
// collect the streams close the parent ends when done, and cut closes any
// still open.
type pipes struct {
	stdin, stdout, stderr                *os.File
	childStdin, childStdout, childStderr *os.File
}

func openPipes() (*pipes, error) {
	childStdin, stdin, err := os.Pipe()
	if err != nil {
		err = fmt.Errorf("open stdin pipe: %w", err)
		return nil, err
	}
	stdout, childStdout, err := os.Pipe()
	if err != nil {
		closeErr := closeAll(childStdin, stdin)
		err = errors.Join(fmt.Errorf("open stdout pipe: %w", err), closeErr)
		return nil, err
	}
	stderr, childStderr, err := os.Pipe()
	if err != nil {
		closeErr := closeAll(childStdin, stdin, stdout, childStdout)
		err = errors.Join(fmt.Errorf("open stderr pipe: %w", err), closeErr)
		return nil, err
	}
	opened := &pipes{
		stdin: stdin, stdout: stdout, stderr: stderr,
		childStdin: childStdin, childStdout: childStdout, childStderr: childStderr,
	}
	return opened, nil
}

func (p *pipes) closeChildEnds() error {
	err := closeAll(p.childStdin, p.childStdout, p.childStderr)
	return err
}

func (p *pipes) closeParentEnds() error {
	err := closeAll(p.stdin, p.stdout, p.stderr)
	return err
}

// cut closes the parent ends, so a feed or collect blocked on a pipe that a
// process outside the group holds open returns, as exec.Cmd does once
// WaitDelay passes.
func (p *pipes) cut() error {
	var errs []error
	for _, file := range []*os.File{p.stdin, p.stdout, p.stderr} {
		err := file.Close()
		// The goroutine using it may have closed it already.
		if errors.Is(err, os.ErrClosed) {
			continue
		}
		errs = append(errs, err)
	}
	err := errors.Join(errs...)
	return err
}

func closeAll(files ...*os.File) error {
	var errs []error
	for _, file := range files {
		errs = append(errs, file.Close())
	}
	err := errors.Join(errs...)
	return err
}

// feed writes input to the command's stdin, then closes it so the command
// reads end of file.
func feed(stdin *os.File, input []byte) error {
	_, writeErr := stdin.Write(input)
	closeErr := stdin.Close()
	// A command may exit or close stdin without reading it all, as exec.Cmd
	// also tolerates, and Run cuts the write off once the command is done.
	if errors.Is(writeErr, syscall.EPIPE) || errors.Is(writeErr, os.ErrClosed) {
		writeErr = nil
	}
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	err := errors.Join(writeErr, closeErr)
	return err
}

// capture holds one stream's output up to max bytes. On overflow it keeps
// the first max bytes and calls stop.
type capture struct {
	stop     func()
	data     bytes.Buffer
	max      int
	exceeded bool
	err      error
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
	written, err := c.data.Write(value)
	return written, err
}

// collect copies stream into the capture until end of file, an overflow or
// Run cutting it off, then closes stream; closing it on overflow sends the
// writer SIGPIPE or EPIPE.
func (c *capture) collect(stream *os.File) {
	_, copyErr := io.Copy(c, stream)
	closeErr := stream.Close()
	if errors.Is(copyErr, ErrOutputLimit) || errors.Is(copyErr, os.ErrClosed) {
		copyErr = nil
	}
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	c.err = errors.Join(copyErr, closeErr)
}

var _ io.Writer = (*capture)(nil)
