# github.com/ashtonian/pkg/onepassword

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/onepassword.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/onepassword) · [Changelog](CHANGELOG.md)

`onepassword` reads 1Password vaults through the `op` CLI, read-only and within
time and size bounds. It is for Go programs and tools that need vault metadata,
items or single secrets without shelling out to `op` themselves.

- **List** a vault's item metadata, complete or not at all.
- **Get** selected items in batches, checked against the metadata you listed.
- **Read** one `op://` secret reference, byte for byte.
- **Bounded:** every call has a deadline and byte limits, and fails closed.
- **Quiet:** errors never carry `op`'s diagnostics, which can contain secrets,
  and a printed or logged item shows `[REDACTED]` in place of its values.

Requires Go 1.27 or later. Reading a real vault also needs Linux or macOS, and
the 1Password CLI, `op`, 2.30.0 or later, installed and signed in. The module is
pre-1.0: a minor version may change its API.

## Install

```bash
go get github.com/ashtonian/pkg/onepassword
```

## Quick start

This program uses a fixture runner in place of `op`, so it runs anywhere
without an account:

```go
package main

import (
    "context"
    "fmt"

    "github.com/ashtonian/pkg/onepassword"
    "github.com/ashtonian/pkg/process"
)

type fixtureRunner struct{}

func (fixtureRunner) Run(context.Context, process.Command) (process.Result, error) {
    return process.Result{Stdout: []byte(`[{"id":"item","title":"example","vault":{"id":"vault"}}]`)}, nil
}

func main() {
    client, err := onepassword.New(onepassword.WithRunner(fixtureRunner{}))
    if err != nil { panic(err) }
    items, err := client.List(context.Background(), "example-vault")
    if err != nil { panic(err) }
    fmt.Println(items[0].Title)
}
```

```text
example
```

## Usage

### Run the real op CLI

Without a runner, `New` runs the `op` in `PATH` through a process supervisor
sized from its policy:

```go
ctx := context.Background()
client, err := onepassword.New()
if err != nil {
	panic(err)
}
```

`WithPolicy` changes the bounds, and `WithExecutable`, `WithAccount` and
`WithEnvironment` choose which `op`, which account and the environment it runs
with. `New` checks these options and runs nothing: a missing or signed-out `op`
shows on the first call.

### List, Get and Read

`List` returns a vault's item metadata. `Get` fetches the items you select, in
batches of `BatchSize`, and fails unless every item comes back with the ID,
title and vault you listed. A listed version must also match. If the listing
omits it, `Get` cannot check version equality. `Read` resolves one secret reference.

```go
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
```

- `Get` passes `--reveal`: concealed fields come back in plaintext in
  `Field.Value`. Printing, logging or JSON-encoding a `Field`, or an `Item` that
  holds it, shows `[REDACTED]` there; `Value` itself and `Read`'s bytes are the
  secret, so never log them.
- `MaxGetBytes` bounds the total of one `Get` call's responses, over all its
  batches, and so the memory the call takes. At the defaults, selecting all
  10,000 items allowed leaves about 1.6 KiB per item; raise the bound or split a
  large selection.
- `Get` with an empty selection returns an empty map without running `op`.
- `Read` uses `op read --no-newline` and returns the exact bytes, binary
  included. Prefer `Get` for whole items.

### Handle failures

A failed call returns no partial result, and no error carries `op`'s
diagnostics. Branch on these classes:

```go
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
```

`ErrNotRunnable` names the executable and also matches the reason:
`exec.ErrNotFound`, `fs.ErrNotExist` or `fs.ErrPermission`. `ErrExit` is an
`*ExitError`, whose `ExitCode` is `op`'s, or -1 when a signal ended it.
`context.Canceled` reports the caller's cancellation. Any other message says what
was wrong with the arguments or with `op`'s response, by position and count,
never by title or value.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/onepassword): every exported identifier, with examples.
- [process](../process/README.md): run commands with deadlines and output caps.
- [1Password CLI item reference](https://www.1password.dev/cli/reference/management-commands/item): `op item` commands.
- [Secret references](https://developer.1password.com/docs/cli/secret-references/): `op://` references.

## Configuration

| Option or policy field | Type | Default | Description |
|---|---|---|---|
| `WithRunner` | `Runner` | `NewRunner(policy)` | Runs each `op` command; nil keeps the default |
| `WithExecutable` | string | `op` | A name looked up in `PATH`, or a path; empty is invalid |
| `WithAccount` | string | empty | `op --account` value; empty keeps `op`'s own account choice |
| `WithEnvironment` | `[]string` | nil | The child's whole environment, copied; nil inherits, an empty slice passes none |
| `WithPolicy` | `Policy` | `DefaultPolicy()` | Replaces all the bounds below |
| `Policy.ListTimeout` | `time.Duration` | `3m` | One `List` call, including the unlock wait |
| `Policy.ItemTimeout` | `time.Duration` | `30s` | Each `Get` batch and each `Read` |
| `Policy.MaxItems` | int | `10000` | Items `List` accepts and `Get` selects; at most 100000 |
| `Policy.MaxFields` | int | `1000` | Each item's fields, files and sections, each array on its own; at most 10000 |
| `Policy.BatchSize` | int | `32` | Item IDs per `Get` batch; at most 128 |
| `Policy.MaxNativeBytes` | int | `16777216` | Each stream of each `op` process: a `List`, a `Read` or one `Get` batch; at most 67108864 |
| `Policy.MaxGetBytes` | int | `16777216` | What the batches of one `Get` return in total; at most 1073741824 |

A runner you pass must allow at least the policy: a deadline of at least the
longer of `ListTimeout` and `ItemTimeout`, and a per-stream cap of at least
`MaxNativeBytes`. Otherwise its own values win, and `New` cannot tell. A
supervisor from `process.New` keeps defaults of its own (30 s, 1 MiB per stream);
`NewRunner(policy, options...)` returns one sized from the policy, with options
such as `process.WithGrace` applied.

`Policy` carries `config`, `default`, `validate` and `desc` tags, so
[pkg/config](../config/README.md) and Kong can load it as a section with the
same defaults and limits.

Input rules:

| Value | Accepted |
|---|---|
| Vault and account names | Not blank, at most 1024 bytes, no control characters |
| Item and vault IDs | 1 to 1024 characters from `A-Z a-z 0-9 - _` |
| Item titles | Any non-empty title `op` reports |
| References | `op://` and more, at most 8192 bytes, no control characters |

## Runner contract

Any `Runner` can stand in for the process supervisor, such as a test fixture.
It must:

- return soon after its context is done, with an error matching the
  context's error;
- signal the command's process group and reap the direct child before returning. A detached descendant can survive. See [process cleanup](../process/README.md#operations).
- cap each captured stream at no less than `MaxNativeBytes`, and report an
  overflow with an error matching `process.ErrOutputLimit`;
- return an error for a failed command. The runner can return captured
  streams with that error. The client discards them. The failure is
  classed only when that error matches `*exec.ExitError` for a command that ran,
  or `exec.ErrNotFound`, `fs.ErrNotExist` or `fs.ErrPermission`, with a zero
  `Result.PID`, for one that could not be started.

## Operations

The package is a synchronous library: no server, goroutine, scheduler or
metrics. `Client` is immutable after `New` and safe for concurrent use.
Callers own whole-workflow deadlines and metrics; the policy bounds single
calls.

When a call fails:

- **`ErrNotRunnable`:** `op` is not installed, not in this process's `PATH`, or
  not executable by its user. Run the executable the error names with `--version`,
  as the same user and environment.
- **`ErrExit`:** `op` ran and refused. Run `op whoami` and `op vault list` as the
  same user and environment. The library never signs in, retries or reads an
  access failure as an empty vault.
- **`process.ErrOutputLimit`.** Check the runner's stdout and stderr caps,
  then the policy's input and aggregate response bounds. Select fewer
  items if the total is too large. Never log captured streams.
- **`context.DeadlineExceeded`:** `op` waited for an unlock longer than
  `ListTimeout` or `ItemTimeout`, or the vault is slow to list; raise the
  bound.
- **A changed or incomplete batch:** an item changed between `List` and
  `Get`. List again and review the change; never use a partial result.

## Security

- No value, value hash, raw `op` output or stderr is logged or persisted, and
  errors withhold `op`'s diagnostics, which can contain credentials.
- `Field` redacts its value for `fmt`, `log/slog` and `encoding/json`. It cannot
  for a `Field` held by value in an unexported struct field or printed with `%p`,
  where `fmt` calls no method, nor for an encoder that reads the struct itself, as
  YAML packages do.
- Metadata and references can reveal private names; choose where you report
  them.
- Authentication environment values stay in process memory; `op` owns its
  sign-in and cache.
- Use a trusted `op` executable and runner. `List` then `Get` is a pair of
  observations, not an atomic snapshot or a fence against other writers.

## Dependencies

- [`github.com/ashtonian/pkg/process`](../process/README.md) at runtime, and
  the Go standard library.
- To read a real vault, an installed and signed-in 1Password CLI, 2.30.0 or
  later. In that release `item get --reveal` came to cover every sensitive field,
  where before it covered SSH private keys; the other arguments passed
  (`item list`, `item get -`, `read --no-newline` and `--account`) are in it too.
  The version is not checked at run time.
- Tests use Testify and never reach a real vault.

## Build and test

```bash
make test-native-unit test-native-integration
```

[CONTRIBUTING.md](../CONTRIBUTING.md) covers the release check and the rest
of the development loop.

## Code map

| File | Responsibility |
|---|---|
| `client.go` | `Client`, options, `Runner`, the `op` protocols for `List`, `Get` and `Read`, and sanitised failures |
| `errors.go` | `ErrNotRunnable`, `ErrExit` and `ExitError` |
| `field.go` | `Field`, and the methods that withhold its value when it is printed, logged or encoded |
| `runner.go` | `NewRunner`, the process supervisor sized from a `Policy` |
| `policy.go` | `Policy`, its config tags, defaults and validation |
| `example_test.go` | The examples on pkg.go.dev and in this README |
| `client_test.go`, `field_test.go`, `client_integration_test.go` | Protocol, bounds, failure and redaction tests; integration through the real supervisor and an `op` shim |

## License

[MIT](LICENSE).
