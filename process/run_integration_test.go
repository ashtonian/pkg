//go:build integration && (linux || darwin)

package process

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCancellationStopsOwnedDescendants(t *testing.T) {
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()); require.NoError(t, writer.Close()) })
	require.NoError(t, reader.SetReadDeadline(time.Now().Add(10*time.Second)))
	supervisor, err := New(WithTimeout(20*time.Second), WithGrace(50*time.Millisecond))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, runErr := supervisor.Run(ctx, Command{Name: "/bin/sh", Args: []string{"-c", `trap '' TERM; sleep 300 & child=$!; printf '%s %s\n' "$$" "$child" >&3; wait`}, ExtraFiles: []*os.File{writer}})
		done <- runErr
	}()
	line, err := bufio.NewReader(reader).ReadString('\n')
	require.NoError(t, err)
	fields := strings.Fields(line)
	require.Len(t, fields, 2)
	parent, err := strconv.Atoi(fields[0])
	require.NoError(t, err)
	child, err := strconv.Atoi(fields[1])
	require.NoError(t, err)
	t.Cleanup(func() {
		killErr := syscall.Kill(-parent, syscall.SIGKILL)
		if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			t.Error(killErr)
		}
	})
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-t.Context().Done():
		t.Fatal("subprocess supervision did not return")
	}
	childState := processState(t, strconv.Itoa(child))
	require.True(t, childState == "" || strings.HasPrefix(childState, "Z"), "child remains active: %s", childState)
}

func TestAnEndedContextStartsNothing(t *testing.T) {
	supervisor, err := New()
	require.NoError(t, err)
	marker := filepath.Join(t.TempDir(), "started")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancelExpired := context.WithTimeout(t.Context(), 0)
	defer cancelExpired()
	tests := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"cancelled", cancelled, context.Canceled},
		{"expired", expired, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, runErr := supervisor.Run(tt.ctx, Command{Name: "touch", Args: []string{marker}})
			require.ErrorIs(t, runErr, tt.want)
			require.EqualError(t, runErr, "execute touch: "+tt.want.Error())
			require.Equal(t, Result{ExitCode: -1}, result)
			require.NoFileExists(t, marker)
		})
	}
}

func TestOutputLimitAndFailure(t *testing.T) {
	supervisor, err := New(WithTimeout(time.Second), WithGrace(50*time.Millisecond), WithMaxOutputBytes(4))
	require.NoError(t, err)
	result, err := supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "printf 123456789"}})
	require.ErrorIs(t, err, ErrOutputLimit)
	require.NotErrorIs(t, err, context.Canceled, "the supervisor's own stop is not the caller's cancellation")
	require.Equal(t, "1234", string(result.Stdout))
	_, err = supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "exit 7"}})
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 7, exit.ExitCode())
}

func TestOutputLimitStopsACommandWaitingForDescendants(t *testing.T) {
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()); require.NoError(t, writer.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.NoError(t, reader.SetReadDeadline(time.Now().Add(5*time.Second)))
	supervisor, err := New(WithTimeout(20*time.Second), WithGrace(20*time.Millisecond), WithMaxOutputBytes(4))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, runErr := supervisor.Run(ctx, Command{Name: "/bin/sh", Args: []string{"-c", `trap '' TERM PIPE; sleep 300 & child=$!; printf '%s\n' "$$" >&3; printf 123456789; wait`}, ExtraFiles: []*os.File{writer}})
		done <- runErr
	}()
	line, err := bufio.NewReader(reader).ReadString('\n')
	require.NoError(t, err)
	parent, err := strconv.Atoi(strings.TrimSpace(line))
	require.NoError(t, err)
	finished := false
	t.Cleanup(func() {
		if finished {
			return
		}
		killErr := syscall.Kill(-parent, syscall.SIGKILL)
		if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
			t.Error(killErr)
		}
	})
	err = <-done
	finished = true
	require.ErrorIs(t, err, ErrOutputLimit)
	require.NotErrorIs(t, err, context.Canceled, "the supervisor's own stop is not the caller's cancellation")
	require.NotErrorIs(t, err, context.DeadlineExceeded, "capture failure must stop owned work before the outer execution deadline")
}

// The identities Run's godoc lists for a command that cannot start and for
// one that exits while a process it started holds its output.
// writerFunc is a writer in one function.
type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(data []byte) (int, error) {
	n, err := w(data)
	return n, err
}

func TestARunSaysWhyItFailedAndHowItEnded(t *testing.T) {
	supervisor, err := New(WithTimeout(500*time.Millisecond), WithGrace(100*time.Millisecond), WithMaxOutputBytes(4))
	require.NoError(t, err)
	broken := errors.New("broken writer")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name     string
		ctx      context.Context
		command  Command
		reason   Reason
		matches  error
		exitCode int
		text     string
	}{
		{name: "success", command: Command{Name: "true"}},
		{name: "exit", command: Command{Name: "sh", Args: []string{"-c", "exit 7"}}, reason: ReasonExit, exitCode: 7, text: "execute sh: exit status 7"},
		{name: "signal", command: Command{Name: "sh", Args: []string{"-c", "kill -KILL $$"}}, reason: ReasonExit, exitCode: -1, text: "execute sh: signal: killed"},
		{name: "timeout", command: Command{Name: "sleep", Args: []string{"60"}}, reason: ReasonTimeout, matches: context.DeadlineExceeded, exitCode: -1, text: "execute sleep: context deadline exceeded; signal: terminated"},
		{name: "cancelled before the start", ctx: cancelled, command: Command{Name: "true"}, reason: ReasonCanceled, matches: context.Canceled, exitCode: -1, text: "execute true: context canceled"},
		{name: "output limit", command: Command{Name: "sh", Args: []string{"-c", "printf 123456789; sleep 60"}}, reason: ReasonOutputLimit, matches: ErrOutputLimit, exitCode: -1},
		{name: "output writer", command: Command{Name: "sh", Args: []string{"-c", "echo a; sleep 60"}, Output: writerFunc(func([]byte) (int, error) { return 0, broken })}, reason: ReasonOutput, matches: broken, exitCode: -1},
		{name: "lingering", command: Command{Name: "sh", Args: []string{"-c", "sleep 60 &"}}, reason: ReasonLingering, matches: exec.ErrWaitDelay},
		{name: "not found", command: Command{Name: "process-test-no-such-command"}, reason: ReasonStart, matches: exec.ErrNotFound, exitCode: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			result, runErr := supervisor.Run(ctx, tt.command)
			require.Equal(t, tt.exitCode, result.ExitCode)
			require.Equal(t, result.PID != 0, result.Duration > 0, "only a command that started has a duration")
			if tt.reason == "" {
				require.NoError(t, runErr)
				return
			}
			failed, ok := errors.AsType[*Error](runErr)
			require.True(t, ok, "%T", runErr)
			require.Equal(t, tt.reason, failed.Reason)
			require.Equal(t, tt.command.Name, failed.Name)
			require.NotContains(t, runErr.Error(), "\n")
			if tt.matches != nil {
				require.ErrorIs(t, runErr, tt.matches)
			}
			if tt.text != "" {
				require.EqualError(t, runErr, tt.text)
			}
		})
	}
}

func TestDurationCountsFromTheStart(t *testing.T) {
	supervisor, err := New()
	require.NoError(t, err)
	before := time.Now()
	result, err := supervisor.Run(t.Context(), Command{Name: "sleep", Args: []string{"0.2"}})
	took := time.Since(before)
	require.NoError(t, err)
	require.GreaterOrEqual(t, result.Duration, 200*time.Millisecond)
	require.LessOrEqual(t, result.Duration, took)
}

// The group ignores SIGTERM, so stopping it for its output takes the whole
// grace period, and the deadline passes meanwhile.
func TestADeadlineThatPassesDuringCleanupIsNotTheCause(t *testing.T) {
	supervisor, err := New(WithTimeout(300*time.Millisecond), WithGrace(time.Second), WithMaxOutputBytes(4))
	require.NoError(t, err)
	_, err = supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", `trap '' TERM PIPE; printf 123456789; sleep 300`}})
	require.ErrorIs(t, err, ErrOutputLimit)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
}

// Run's select may see work end before it sees the exit that came first. Every
// round has both ready, so 200 rounds take each order.
func TestWorkEndingAfterTheCommandFinishedDidNotInterruptIt(t *testing.T) {
	supervisor, err := New()
	require.NoError(t, err)
	// t.Context() ends before the cleanup below runs, and Wait could report that.
	uncanceled := context.WithoutCancel(t.Context())
	command := exec.CommandContext(uncanceled, "true")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, command.Start())
	t.Cleanup(func() { require.NoError(t, command.Wait()) })
	require.NoError(t, awaitExit(command.Process.Pid))
	work, end := context.WithCancel(t.Context())
	end()
	outputClosed, outputOpen := make(chan struct{}), make(chan struct{})
	close(outputClosed)
	supervise := func(output <-chan struct{}) supervision {
		exited := make(chan error, 1)
		exited <- nil
		outcome := supervisor.supervise(work, command.Process, exited, output)
		return outcome
	}
	for range 200 {
		require.Equal(t, supervision{}, supervise(outputClosed))
	}
	require.Equal(t, supervision{interrupted: true}, supervise(outputOpen), "a descendant still held the output")
}

func TestStartAndLingeringOutputIdentities(t *testing.T) {
	supervisor, err := New(WithTimeout(10*time.Second), WithGrace(50*time.Millisecond))
	require.NoError(t, err)
	_, err = supervisor.Run(t.Context(), Command{Name: "process-test-no-such-command"})
	require.ErrorIs(t, err, exec.ErrNotFound)
	result, err := supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "sleep 30 & printf started"}})
	require.ErrorIs(t, err, exec.ErrWaitDelay)
	require.NotErrorIs(t, err, context.Canceled)
	require.Equal(t, "started", string(result.Stdout))
}

// follower is an Output writer that runs seen once it has been sent want.
type follower struct {
	bytes.Buffer
	want string
	seen func()
}

func (f *follower) Write(value []byte) (int, error) {
	written, err := f.Buffer.Write(value)
	arrived := strings.Contains(f.String(), f.want)
	if arrived && f.seen != nil {
		f.seen()
		f.seen = nil
	}
	return written, err
}

// The command ends only once its first lines have reached the writer.
func TestOutputArrivesWhileTheCommandRuns(t *testing.T) {
	supervisor, err := New(WithTimeout(20*time.Second), WithMaxOutputBytes(4))
	require.NoError(t, err)
	seen := filepath.Join(t.TempDir(), "seen")
	output := &follower{want: "out\nerr\n", seen: func() {
		writeErr := os.WriteFile(seen, nil, 0o600)
		require.NoError(t, writeErr)
	}}
	result, err := supervisor.Run(t.Context(), Command{
		Name:   "/bin/sh",
		Args:   []string{"-c", `echo out; echo err >&2; until [ -e "$1" ]; do sleep 0.01; done; echo more than the cap`, "sh", seen},
		Output: output,
	})
	require.NoError(t, err)
	require.Equal(t, "out\nerr\nmore than the cap\n", output.String())
	require.Positive(t, result.PID)
	require.Empty(t, result.Stdout)
	require.Empty(t, result.Stderr)
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestAFailingOutputWriterStopsTheCommand(t *testing.T) {
	supervisor, err := New(WithTimeout(20*time.Second), WithGrace(50*time.Millisecond))
	require.NoError(t, err)
	full := errors.New("the disk is full")
	_, err = supervisor.Run(t.Context(), Command{
		Name: "/bin/sh", Args: []string{"-c", "trap '' PIPE; echo started; sleep 300"},
		Output: failingWriter{err: full},
	})
	require.ErrorIs(t, err, full)
	require.NotErrorIs(t, err, context.DeadlineExceeded, "the command ran on until its deadline")
	require.NotErrorIs(t, err, context.Canceled, "the supervisor's own stop is not the caller's cancellation")
}

// The command writes to the file itself, as it must to see a terminal.
func TestAnOutputFileGoesToTheCommand(t *testing.T) {
	supervisor, err := New(WithTimeout(10*time.Second), WithGrace(50*time.Millisecond))
	require.NoError(t, err)
	output, err := os.Create(filepath.Join(t.TempDir(), "output"))
	require.NoError(t, err)
	_, err = supervisor.Run(t.Context(), Command{
		Name: "/bin/sh", Args: []string{"-c", "for stream in 1 2; do [ ! -p /dev/fd/$stream ] || echo pipe; done; echo out; echo err >&2"},
		Output: output,
	})
	require.NoError(t, err)
	require.NoError(t, output.Close(), "Run closed the caller's file")
	written, err := os.ReadFile(output.Name())
	require.NoError(t, err)
	require.Equal(t, "out\nerr\n", string(written))
}

func TestOutputKeepsRunsErrors(t *testing.T) {
	supervisor, err := New(WithTimeout(time.Second), WithGrace(50*time.Millisecond))
	require.NoError(t, err)
	var output bytes.Buffer
	_, err = supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "echo failing; exit 7"}, Output: &output})
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 7, exit.ExitCode())
	_, err = supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "echo waiting; sleep 300"}, Output: &output})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", "sleep 30 & echo leaving"}, Output: &output})
	require.ErrorIs(t, err, exec.ErrWaitDelay)
	require.Equal(t, "failing\nwaiting\nleaving\n", output.String())
}

// Run reaps the leader only after its last signal to the group: until then
// the leader's zombie holds its PID, and so the group ID, so the signal
// cannot reach an unrelated group that reused the ID.
func TestLeaderStaysUnreapedUntilGroupCleanup(t *testing.T) {
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()); require.NoError(t, writer.Close()) })
	require.NoError(t, reader.SetReadDeadline(time.Now().Add(10*time.Second)))
	supervisor, err := New(WithTimeout(20*time.Second), WithGrace(3*time.Second))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, runErr := supervisor.Run(t.Context(), Command{Name: "/bin/sh", Args: []string{"-c", `sleep 30 & child=$!; printf '%s %s\n' "$$" "$child" >&3`}, ExtraFiles: []*os.File{writer}})
		done <- runErr
	}()
	line, err := bufio.NewReader(reader).ReadString('\n')
	require.NoError(t, err)
	fields := strings.Fields(line)
	require.Len(t, fields, 2)
	leader, child := fields[0], fields[1]

	// The background sleep holds the output open, so Run waits out the grace
	// period after the leader exits; the leader must stay a zombie meanwhile.
	require.Eventually(t, func() bool {
		state := processState(t, leader)
		exited := state == "" || strings.HasPrefix(state, "Z")
		return exited
	}, 2*time.Second, 10*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	require.True(t, strings.HasPrefix(processState(t, leader), "Z"), "the leader was reaped before the group cleanup")
	require.NotEmpty(t, processState(t, child), "the group was killed before the grace period ended")

	select {
	case err := <-done:
		require.ErrorIs(t, err, exec.ErrWaitDelay)
	case <-t.Context().Done():
		t.Fatal("subprocess supervision did not return")
	}
	require.Empty(t, processState(t, leader), "Run returned without reaping the leader")
	childState := processState(t, child)
	require.True(t, childState == "" || strings.HasPrefix(childState, "Z"), "the leader's child survived: %s", childState)
}

// processState returns ps's state for pid, or "" when no such process exists.
func processState(t *testing.T, pid string) string {
	t.Helper()
	inspect, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(inspect, "ps", "-p", pid, "-o", "stat=").Output()
	// ps exits 1 when no process has the PID.
	exit, isExit := errors.AsType[*exec.ExitError](err)
	if isExit {
		require.Equal(t, 1, exit.ExitCode(), "ps -p %s: %s", pid, exit.Stderr)
		return ""
	}
	require.NoError(t, err)
	state := strings.TrimSpace(string(output))
	return state
}
