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
	"slices"
	"sync"
	"syscall"
	"time"
)

// run starts command as the leader of a new process group and supervises it.
// Only the final cmd.Wait reaps the leader, after the last signal to the
// group: until then the leader, running or a zombie, holds its PID and so the
// group ID, and a signal cannot reach a group that reused the ID.
func (s *Supervisor) run(ctx context.Context, command Command) (Result, error) {
	result := Result{ExitCode: -1}
	err := ctx.Err()
	if err != nil {
		err = failure(command.Name, ended(err))
		return result, err
	}
	deadline, cancelDeadline := context.WithTimeout(ctx, s.timeout)
	defer cancelDeadline()
	// work also ends when a stream overflows or the Output writer fails, with
	// errOutputStopped as its cause; only deadline's error is the caller's
	// cancellation or the timeout.
	work, endWork := context.WithCancelCause(deadline)
	stop := func() { endWork(errOutputStopped) }
	defer stop()

	pipes, err := openPipes(command.Output)
	if err != nil {
		err = failure(command.Name, cause{ReasonStart, err})
		return result, err
	}
	cmd := exec.Command(command.Name, command.Args...) //nolint:noctx // run signals the group itself; exec's context kill could race the reap
	cmd.Dir, cmd.Env, cmd.ExtraFiles = command.Dir, command.Env, command.ExtraFiles
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pipes.childStdin, pipes.childStdout, pipes.childStderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	started := time.Now()
	startErr := cmd.Start()
	childCloseErr := pipes.closeChildEnds()
	if startErr != nil {
		parentCloseErr := pipes.closeParentEnds()
		closeErr := errors.Join(childCloseErr, parentCloseErr)
		err = failure(command.Name, cause{ReasonStart, startErr}, cause{ReasonSupervision, closeErr})
		return result, err
	}
	result.PID = cmd.Process.Pid

	exited := make(chan error, 1)
	go func() { exited <- awaitExit(result.PID) }()
	stdout := &capture{max: s.maxBytes, stop: stop}
	stderr := &capture{max: s.maxBytes, stop: stop}
	followed := &relay{writer: command.Output, stop: stop}
	var output sync.WaitGroup
	if command.Output == nil {
		output.Go(func() { stdout.collect(pipes.stdout) })
		output.Go(func() { stderr.collect(pipes.stderr) })
	}
	if pipes.combined != nil {
		output.Go(func() { followed.collect(pipes.combined) })
	}
	outputClosed := make(chan struct{})
	go func() {
		output.Wait()
		close(outputClosed)
	}()
	var input sync.WaitGroup
	var inputErr error
	input.Go(func() { inputErr = feed(pipes.stdin, command.Input) })

	outcome := s.supervise(work, cmd.Process, exited, outputClosed)
	// A deadline that passes once the command has finished, or while the group
	// is stopped for its output, did not end the command.
	var endedErr error
	workEnded := context.Cause(work)
	if outcome.interrupted && !errors.Is(workEnded, errOutputStopped) {
		endedErr = deadline.Err()
	}
	killErr := signalGroup(result.PID, syscall.SIGKILL)
	cutErr := pipes.cut()
	<-outputClosed
	input.Wait()
	waitErr := cmd.Wait()
	result.Duration = time.Since(started)
	result.ExitCode = cmd.ProcessState.ExitCode()

	result.Stdout, result.Stderr = stdout.data.Bytes(), stderr.data.Bytes()
	var lingerErr, outputErr error
	if outcome.lingering {
		lingerErr = exec.ErrWaitDelay
	}
	if stdout.exceeded || stderr.exceeded {
		outputErr = ErrOutputLimit
	}
	cleanupErr := errors.Join(outcome.err, killErr, cutErr, childCloseErr, stdout.err, stderr.err, inputErr)
	exit := cause{ReasonSupervision, waitErr}
	_, isExit := errors.AsType[*exec.ExitError](waitErr)
	if isExit {
		exit.reason = ReasonExit
	}
	err = failure(command.Name,
		ended(endedErr),
		cause{ReasonOutputLimit, outputErr},
		cause{ReasonOutput, followed.err},
		exit,
		cause{ReasonLingering, lingerErr},
		cause{ReasonSupervision, cleanupErr},
	)
	return result, err
}

func platform() error { return nil }

// ended is a context's error as a cause.
func ended(ctxErr error) cause {
	reason := ReasonCanceled
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		reason = ReasonTimeout
	}
	c := cause{reason, ctxErr}
	return c
}

// errOutputStopped is why work ends when a stream overflows or the Output
// writer fails.
var errOutputStopped = errors.New("process: output stopped the command")

type supervision struct {
	// interrupted reports that work ended before the command finished: before
	// its leader exited, or before its output closed.
	interrupted bool
	// lingering reports that the leader exited but the group still held its
	// output when the grace period ended.
	lingering bool
	err       error
}

// supervise returns once the leader has exited, leaving it unreaped. After
// the leader exits by itself, the rest of the group has the grace period to
// close its output. When work ends first, the group gets SIGTERM, then
// SIGKILL once the grace period passes.
//
// A select picks at random among the channels that are ready, so each one here
// that another event wins checks again whether the command had finished.
func (s *Supervisor) supervise(work context.Context, leader *os.Process, exited <-chan error, outputClosed <-chan struct{}) supervision {
	select {
	case exitErr := <-exited:
		outcome := s.awaitOutput(work, leader, exitErr, outputClosed)
		return outcome
	case <-work.Done():
	}
	select {
	case exitErr := <-exited:
		outcome := s.awaitOutput(work, leader, exitErr, outputClosed)
		return outcome
	default:
	}

	outcome := supervision{interrupted: true}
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
		outcome.lingering = !closed(outputClosed)
	}
	return outcome
}

// awaitOutput is supervise once the leader has exited by itself, or exitErr
// says that waiting for it failed: the rest of the group has the grace period
// to close its output, unless work ends first.
func (s *Supervisor) awaitOutput(work context.Context, leader *os.Process, exitErr error, outputClosed <-chan struct{}) supervision {
	var outcome supervision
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
		outcome.interrupted = !closed(outputClosed)
	case <-grace.C:
		outcome.lingering = !closed(outputClosed)
	}
	return outcome
}

// closed reports whether done is closed.
func closed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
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

// pipes holds the command's streams and this process's ends of them. The
// child ends are closed once the command starts. The goroutines that feed and
// read the streams close the parent ends when done, and cut closes any still
// open.
type pipes struct {
	childStdin, childStdout, childStderr *os.File
	stdin                                *os.File
	// stdout and stderr carry captured output. combined carries both to an
	// Output writer. All three are nil when Output is a file of the caller's,
	// which the command writes to itself.
	stdout, stderr, combined *os.File
	childEnds, parentEnds    []*os.File
}

func openPipes(output io.Writer) (*pipes, error) {
	childStdin, stdin, err := os.Pipe()
	if err != nil {
		err = fmt.Errorf("open stdin pipe: %w", err)
		return nil, err
	}
	opened := &pipes{
		childStdin: childStdin, stdin: stdin,
		childEnds: []*os.File{childStdin}, parentEnds: []*os.File{stdin},
	}
	err = opened.openOutput(output)
	if err != nil {
		ends := slices.Concat(opened.childEnds, opened.parentEnds)
		closeErr := closeAll(ends...)
		err = errors.Join(err, closeErr)
		return nil, err
	}
	return opened, nil
}

func (p *pipes) openOutput(output io.Writer) error {
	file, isFile := output.(*os.File)
	if isFile {
		p.childStdout, p.childStderr = file, file
		return nil
	}
	var err error
	if output != nil {
		p.combined, p.childStdout, err = p.openStream("output")
		p.childStderr = p.childStdout
		return err
	}
	p.stdout, p.childStdout, err = p.openStream("stdout")
	if err != nil {
		return err
	}
	p.stderr, p.childStderr, err = p.openStream("stderr")
	return err
}

// openStream opens a pipe the command writes to and this process reads.
func (p *pipes) openStream(name string) (parentEnd, childEnd *os.File, err error) {
	parentEnd, childEnd, err = os.Pipe()
	if err != nil {
		err = fmt.Errorf("open %s pipe: %w", name, err)
		return nil, nil, err
	}
	p.parentEnds = append(p.parentEnds, parentEnd)
	p.childEnds = append(p.childEnds, childEnd)
	return parentEnd, childEnd, nil
}

func (p *pipes) closeChildEnds() error {
	err := closeAll(p.childEnds...)
	return err
}

func (p *pipes) closeParentEnds() error {
	err := closeAll(p.parentEnds...)
	return err
}

// cut closes the parent ends, so a feed, collect or relay blocked on a pipe
// that a process outside the group holds open returns, as exec.Cmd does once
// WaitDelay passes.
func (p *pipes) cut() error {
	var errs []error
	for _, file := range p.parentEnds {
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

// relay passes the command's output on to the caller's writer. When a write
// fails it calls stop.
type relay struct {
	writer   io.Writer
	stop     func()
	writeErr error
	err      error
}

func (r *relay) Write(value []byte) (int, error) {
	written, err := r.writer.Write(value)
	if err == nil && written < len(value) {
		err = io.ErrShortWrite
	}
	if err != nil {
		r.writeErr = fmt.Errorf("write output: %w", err)
		r.stop()
	}
	return written, r.writeErr
}

// collect passes stream on until end of file, a failed write or Run cutting it
// off, then closes it; closing it after a failed write sends the command
// SIGPIPE or EPIPE.
func (r *relay) collect(stream *os.File) {
	_, readErr := io.Copy(r, stream)
	closeErr := stream.Close()
	if r.writeErr != nil || errors.Is(readErr, os.ErrClosed) {
		readErr = nil
	}
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	r.err = errors.Join(r.writeErr, readErr, closeErr)
}

var (
	_ io.Writer = (*capture)(nil)
	_ io.Writer = (*relay)(nil)
)
