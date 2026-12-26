# github.com/ashtonian/pkg/onepassword

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/onepassword.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/onepassword)

`onepassword` reads 1Password vaults through the `op` CLI, read-only and within
time and size bounds. It is for Go programs and tools that need vault metadata,
items or single secrets without shelling out to `op` themselves.

- **List** a vault's item metadata, complete or not at all.
- **Get** selected items in batches, checked against the metadata you listed.
- **Read** one `op://` secret reference, byte for byte.
- **Bounded:** every call has a deadline and byte limits, and fails closed.
- **Quiet:** errors never carry `op`'s diagnostics, which can contain secrets.

Requires Go 1.27 or later, and Linux or macOS for native use. The module is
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

`NewRunner` returns a process supervisor sized from the same `Policy` the
client enforces. The runner's own deadline and capture limit bound every call,
so a supervisor from `process.New` with its defaults (30 s, 1 MiB per stream)
would cut `List` short of the 3 m unlock allowance and refuse metadata larger
than 1 MiB.

```go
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
```

`op` must be installed and signed in. `WithExecutable`, `WithAccount` and
`WithEnvironment` choose which `op`, which account and the environment it runs
with.

### List, Get and Read

`List` returns a vault's item metadata. `Get` fetches the items you select, in
batches of `BatchSize`, and fails unless every item comes back with the ID,
title, vault and version you listed. `Read` resolves one secret reference.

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
  `Field.Value`. Field values and `Read`'s bytes are secrets; never log them.
- `MaxNativeBytes` bounds the total of one `Get` call's responses, not each
  batch. At the defaults, selecting all 10,000 items allowed leaves about
  1.6 KiB per item; raise the bound or split a large selection.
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
`context.Canceled` reports the caller's cancellation. Malformed, duplicate,
incomplete or changed observations fail with their own message.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/onepassword): every exported identifier, with examples.
- [process](../process/README.md): run commands with deadlines and output caps.
- [1Password CLI item reference](https://www.1password.dev/cli/reference/management-commands/item): `op item` commands.
- [Secret references](https://developer.1password.com/docs/cli/secret-references/): `op://` references.

## Configuration

| Option or policy field | Type | Default | Description |
|---|---|---|---|
| `WithRunner` | `Runner` | required | Runs each `op` command; `New` refuses a client without one |
| `WithExecutable` | string | `op` | The `op` executable; empty is invalid |
| `WithAccount` | string | empty | `op --account` value; empty keeps `op`'s own account choice |
| `WithEnvironment` | `[]string` | nil | The child's whole environment, copied; nil inherits, an empty slice passes none |
| `WithPolicy` | `Policy` | `DefaultPolicy()` | Replaces all the bounds below |
| `Policy.ListTimeout` | `time.Duration` | `3m` | One `List` call, including the unlock wait |
| `Policy.ItemTimeout` | `time.Duration` | `30s` | Each `Get` batch and each `Read` |
| `Policy.MaxItems` | int | `10000` | Items `List` accepts and `Get` selects; at most 100000 |
| `Policy.MaxFields` | int | `1000` | Each item's fields, files and sections, each array on its own; at most 10000 |
| `Policy.BatchSize` | int | `32` | Item IDs per `Get` batch; at most 128 |
| `Policy.MaxNativeBytes` | int | `16777216` | Each stream `op` writes, `Get`'s batch input, a `Read` reference, and the total of one `Get` call's responses; at most 67108864 |

The runner must allow at least the policy: a deadline of at least the longer
of `ListTimeout` and `ItemTimeout`, and a per-stream cap of at least
`MaxNativeBytes`. Otherwise its own values win. `NewRunner` sizes it so.

`Policy` carries `config`, `default`, `validate` and `desc` tags, so
[pkg/config](../config/README.md) and Kong can load it as a section with the
same defaults and limits.

Input rules:

| Value | Accepted |
|---|---|
| Vault and account names | Not blank, at most 1024 bytes, no control characters |
| Item and vault IDs | 1 to 1024 characters from `A-Z a-z 0-9 - _` |
| Item titles | Any non-empty title `op` reports |
| References | `op://` and more, at most `MaxNativeBytes`, no control characters |

## Runner contract

Any `Runner` can stand in for the process supervisor, such as a test fixture.
It must:

- return soon after its context is done, with an error matching the
  context's error;
- stop and reap every process the command started before it returns;
- cap each captured stream at no less than `MaxNativeBytes`, and report an
  overflow with an error matching `process.ErrOutputLimit`;
- return an error, never output, for a command that failed. The failure is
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
- **`process.ErrOutputLimit`:** the vault or item is larger than
  `MaxNativeBytes`; raise it, or split the selection.
- **`context.DeadlineExceeded`:** `op` waited for an unlock longer than
  `ListTimeout` or `ItemTimeout`, or the vault is slow to list; raise the
  bound.
- **A changed or incomplete batch:** an item changed between `List` and
  `Get`. List again and review the change; never use a partial result.

## Security

- No value, value hash, raw `op` output or stderr is logged or persisted, and
  errors withhold `op`'s diagnostics, which can contain credentials.
- Metadata and references can reveal private names; choose where you report
  them.
- Authentication environment values stay in process memory; `op` owns its
  sign-in and cache.
- Use a trusted `op` executable and runner. `List` then `Get` is a pair of
  observations, not an atomic snapshot or a fence against other writers.

## Dependencies

- [`github.com/ashtonian/pkg/process`](../process/README.md) at runtime, and
  the Go standard library.
- For native use, an installed and signed-in 1Password CLI with `item list`,
  `item get -` and `read --no-newline`.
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
| `runner.go` | `NewRunner`, the process supervisor sized from a `Policy` |
| `policy.go` | `Policy`, its config tags, defaults and validation |
| `example_test.go` | The examples on pkg.go.dev and in this README |
| `client_test.go`, `client_integration_test.go` | Protocol, bounds and failure tests; integration through the real supervisor and an `op` shim |

## License

[MIT](LICENSE).
