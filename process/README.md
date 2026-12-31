# github.com/ashtonian/pkg/process

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/process.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/process) · [Changelog](CHANGELOG.md)

`process` runs a command with a deadline, a size cap on each output stream,
and process group cleanup. It is for Go programs that call CLIs such as
`op`, `git` or `kubectl` and need bounded execution and capture.

- **Deadline:** SIGTERM to the whole process group, then SIGKILL after a
  grace period.
- **Bounded output:** stdout and stderr captured separately, each cut at a
  cap that stops the command, or passed to a writer as the command runs.
- **Cleanup.** `Run` signals the process group before reaping the direct
  child. A descendant that detaches or cannot be signaled can survive.
- **No shell:** the executable and arguments run as given.

Requires Go 1.27 or later, on Linux or macOS; elsewhere `Run` fails with
`ErrUnsupportedPlatform`. The module is pre-1.0: a minor version may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/process
```

## Quick start

```go
package main

import (
    "context"
    "fmt"

    "github.com/ashtonian/pkg/process"
)

func main() {
    supervisor, err := process.New()
    if err != nil { panic(err) }
    result, err := supervisor.Run(context.Background(), process.Command{
        Name: "printf", Args: []string{"ready"},
    })
    if err != nil { panic(err) }
    fmt.Println(string(result.Stdout))
}
```

```text
ready
```

## Usage

### Bound a command

Options set the deadline, the cleanup grace period and the cap on each
stream. `Command` carries the executable, arguments, stdin, working directory,
environment and inherited files.

```go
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
```

When the deadline passes or the caller's context is done, `Run` sends SIGTERM
to the process group, waits up to the grace period, then kills it: `Run` can
return as late as the timeout plus the grace period. A context that is done
before `Run` is called starts nothing: `Run` returns its error and an empty
`Result`. A `Supervisor` is safe for concurrent use.

### Cap the output

A stream that exceeds the cap stops the command. The error matches
`ErrOutputLimit`, and the result keeps each stream up to the cap:

```go
supervisor, err := process.New(process.WithMaxOutputBytes(4))
if err != nil {
	panic(err)
}
result, err := supervisor.Run(context.Background(), process.Command{Name: "printf", Args: []string{"123456789"}})
fmt.Println(errors.Is(err, process.ErrOutputLimit), string(result.Stdout))
```

### Follow a long command

Set `Output` when someone watches the command, or when it prints more than is
worth keeping. It takes stdout and stderr as they are written; the result holds
neither, and the cap does not apply:

```go
supervisor, err := process.New(process.WithTimeout(10 * time.Minute))
if err != nil {
	panic(err)
}
_, err = supervisor.Run(context.Background(), process.Command{
	Name:   "sh",
	Args:   []string{"-c", "echo copying; echo done"},
	Output: os.Stdout,
})
```

- **An `*os.File`** goes to the command itself, so with `os.Stdout` it sees
  your terminal and keeps its colours. It can't prompt there: it runs in a
  process group of its own, which is not the terminal's foreground one.
- **Any other writer** gets both streams from one goroutine, in the order they
  were written. If a write fails, `Run` stops the command and returns the
  writer's error. A write that blocks holds `Run` up past its deadline.

To keep the output as well, pass an `io.MultiWriter` with a buffer of your own.

### Read failures

A run that fails returns a `*process.Error`, whose `Reason` says why. `Run` fills
the result on failure too, so its exit code and stderr explain a nonzero exit:

```go
result, err := supervisor.Run(context.Background(), process.Command{Name: "sh", Args: []string{"-c", "echo denied >&2; exit 3"}})
failure, failed := errors.AsType[*process.Error](err)
if failed {
	fmt.Printf("%s %d: %s", failure.Reason, result.ExitCode, result.Stderr)
}
```

`ExitCode` is -1 when the command did not start or a signal ended it, and
`Duration` counts from its start until `Run` had cleaned up after it. An error
matches every cause, and `Reason` is the one that came first: a command the
timeout stopped matches `*exec.ExitError` too, and its reason is
`ReasonTimeout`.

| `Reason` | The error matches | When |
|---|---|---|
| `ReasonExit` | `*exec.ExitError` | The command exited nonzero or by a signal |
| `ReasonCanceled` | `context.Canceled` | The caller's context was cancelled before the command had exited and its output closed |
| `ReasonTimeout` | `context.DeadlineExceeded` | The caller's deadline or the supervisor's timeout passed before the command had exited and its output closed |
| `ReasonOutputLimit` | `ErrOutputLimit` | A stream exceeded the cap |
| `ReasonOutput` | The writer's own error | A write to `Output` failed |
| `ReasonLingering` | `exec.ErrWaitDelay` | The command exited, but a process it started still held its output after the grace period; never when `Output` is an `*os.File` |
| `ReasonStart` | `exec.ErrNotFound`, or the system's error | The command did not start; `ErrNotFound` when `Name` was not in `PATH` |
| `ReasonSupervision` | The system's error | Watching the command or cleaning up after it failed, and nothing above did |

`New` returns `ErrUnsupportedPlatform` outside Linux and macOS, so a program
learns it before its first command.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/process): every exported identifier, with examples.
- [onepassword](../onepassword/README.md): read 1Password through `op` with this supervisor.

## Configuration

| Option | Type | Default | Description |
|---|---|---|---|
| `WithTimeout` | `time.Duration` | `30s` | Deadline for each `Run`; positive |
| `WithGrace` | `time.Duration` | `2s` | Wait after SIGTERM before SIGKILL, and for the pipes to close after exit; positive |
| `WithMaxOutputBytes` | int | `1048576` | Cap on captured stdout and on stderr, each on its own; 1 byte to 64 MiB |

`New` refuses a value outside those ranges, and its error names the first one.

| `Command` field | Type | Default | Description |
|---|---|---|---|
| `Name` | string | required | The executable, looked up in `PATH` when it has no separator |
| `Args` | `[]string` | nil | Arguments after `Name` |
| `Input` | `[]byte` | nil | The whole standard input |
| `Dir` | string | inherited | Working directory |
| `Env` | `[]string` | inherited when nil | The whole environment; an empty slice passes none |
| `ExtraFiles` | `[]*os.File` | nil | Inherited as descriptors 3 and up; the caller closes them |
| `Output` | `io.Writer` | captured when nil | Takes stdout and stderr while the command runs; the caller closes it |

## Operations

The package starts no goroutine that outlives `Run`, and has no logs, metrics
or retries. Pass the caller's context to each `Run`.

- **A timeout, an overflow or a failed `Output` can come after the command
  acted.** Check what it did before running it again; never retry a side
  effect blindly.
- **`exec.ErrWaitDelay`:** the command started a background process that kept
  its stdout or stderr open. Make the command wait for its children or
  close their output. With an `*os.File` as `Output`, `Run` signals the group
  on command exit without waiting for output pipes to close.
- **A process outlives `Run`:** it left the process group, as a daemon does
  with `setsid`, or `Run` may not signal it, as with a setuid program.
  Cleanup covers only the group. Linux reports a kill the group refused with
  `EPERM`; macOS gives the same error for a group with no live process left,
  so there `Run` reports neither.

## Security

- Arguments, input and output can hold credentials. The package never logs
  them; sanitise errors and output before you publish them.
- Pass untrusted values as arguments, never through `sh -c`.
- Killing a process group is local cleanup, not authorization or a fence
  across hosts.

## Dependencies

The Go standard library at runtime, and the executable you run. Tests use
Testify and standard Linux and macOS tools (`sh`, `printf`, `sleep`, `ps`).

## Build and test

```bash
make test-native-unit test-native-integration
```

[CONTRIBUTING.md](../CONTRIBUTING.md) covers the release check and the rest
of the development loop.

## Code map

| File | Responsibility |
|---|---|
| `run.go` | `Supervisor`, `Command`, `Result`, options and `Run` |
| `error.go` | `Error`, `Reason`, and which cause of several is the reason |
| `supervise_unix.go` | Linux and macOS: the process group, pipes, bounded capture or the `Output` writer, SIGTERM then SIGKILL, and reaping last |
| `group_linux.go`, `group_darwin.go` | Waiting for the command to exit without reaping it (`waitid` with `WNOWAIT`, kqueue `NOTE_EXIT`), and what a group kill's error means |
| `supervise_other.go` | `ErrUnsupportedPlatform` elsewhere |
| `example_test.go` | The examples on pkg.go.dev and in this README |
| `run_test.go` | The options `New` refuses, and an error's text and reason |
| `run_integration_test.go` | Real processes: cancellation, descendants, overflow, followed output, exit codes, durations, reasons and error identities |

## License

[MIT](LICENSE).
