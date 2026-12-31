# github.com/ashtonian/pkg/state

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/state.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/state) · [Changelog](CHANGELOG.md)

`state` keeps small local state files safe to read and write from cooperating
processes. It is for tools and controllers that record receipts, progress or
settings on disk and must not leave a torn file, read an unbounded one, or let
two runs both think they went first.

- **Atomic, private writes:** a mode-0600 temporary file, synced, then renamed
  into place and the directory synced.
- **Create once:** creation refuses an existing entry, and says so with
  `fs.ErrExist`.
- **Bounded:** every read and write has a byte limit, and a read refuses FIFOs
  and devices without blocking.
- **One directory:** a `Dir` works through an `os.Root`, so renaming or
  replacing the directory's path cannot redirect it.
- **Honest failures:** an error says whether the document is in place all the
  same, and `Sweep` removes what a killed write left.
- **Lock file:** one holder at a time across processes on a host.
- **Content digest:** a SHA-256 of a JSON document that ignores key order and
  whitespace.

Requires Go 1.27 or later, on Linux or macOS, the platforms its writes and
lock are tested on. On Windows, which syncs only a directory opened for
writing, every write and `Dir.Sync` return an error matching
`errors.ErrUnsupported` before they create anything; outside Linux and macOS,
so do `Dir.Lock` and `Dir.LockWait`. Reads, digests and validation make no platform-specific
call. The module is pre-1.0: a minor version may change its API.

## Install

```bash
go get github.com/ashtonian/pkg/state
```

## Quick start

```go
package main

import (
    "context"
    "fmt"
    "os"

    "github.com/ashtonian/pkg/state"
)

func main() {
    directory, err := os.MkdirTemp("", "state-example-")
    if err != nil { panic(err) }
    defer os.RemoveAll(directory)
    dir, err := state.OpenDir(directory)
    if err != nil { panic(err) }
    defer dir.Close()
    ctx := context.Background()

    err = dir.CreateJSON(ctx, "receipt.json", map[string]string{"phase": "prepared"})
    if err != nil { panic(err) }
    var receipt map[string]string
    err = dir.ReadJSONStrict(ctx, "receipt.json", &receipt)
    if err != nil { panic(err) }
    fmt.Println(receipt["phase"])
}
```

```text
prepared
```

## Usage

### Open a directory

`OpenDir` opens a directory by path, creating it and its missing parents with
mode 0700. `NewDir` takes an `os.Root` you already have, which stays yours to
close; use it to read a directory without creating a missing one, for a nested
directory from `root.OpenRoot`, and to give files in one directory different
bounds.

| Operation | Method |
|---|---|
| Read bytes | `ReadBytes` |
| Read JSON | `ReadJSON` |
| Read JSON, refusing unknown fields and trailing data | `ReadJSONStrict` |
| Replace with JSON, or bytes | `WriteJSON`, `WriteBytes` |
| Create once from JSON, or bytes | `CreateJSON`, `CreateBytes` |
| Lock a file, or wait for the lock | `Lock`, `LockWait` |
| Remove what killed writes left | `Sweep` |
| Sync the directory | `Sync` |

Each takes a leaf name. None follows a symlink: a read refuses one, and a write
replaces it instead of writing through it. To read a file through symlinks, as a
secret another program manages often is, use the function `ReadFile`, which
takes a path and a bound.

### Replace and read

A write replaces the document atomically; a strict read refuses unknown fields.

```go
ctx := context.Background()
err = dir.WriteJSON(ctx, "receipt.json", receipt{Phase: "prepared"})
if err != nil {
	panic(err)
}
err = dir.WriteJSON(ctx, "receipt.json", receipt{Phase: "applied"})
if err != nil {
	panic(err)
}
var got receipt
err = dir.ReadJSONStrict(ctx, "receipt.json", &got)
if err != nil {
	panic(err)
}
```

### Create once

`CreateJSON` and `CreateBytes` publish the document only if no entry has its
name, symlinks included, so exactly one of several racing processes succeeds:

```go
for _, phase := range []string{"first", "second"} {
	err = dir.CreateJSON(ctx, "run.json", receipt{Phase: phase})
	switch {
	case errors.Is(err, fs.ErrExist):
		fmt.Println(phase, "found an existing run")
	case errors.Is(err, state.ErrPublished):
		fmt.Println(phase, "created the run:", err)
	case err != nil:
		panic(err)
	default:
		fmt.Println(phase, "created the run")
	}
}
```

### Sweep at start

A process killed while it writes leaves its temporary file. Remove them when the
program starts, with an age longer than any write takes:

```go
removed, err := dir.Sweep(context.Background(), time.Hour)
if err != nil {
	panic(err)
}
```

A write still running when its file is swept fails, with nothing published.

### Hold a lock

`Lock` takes a non-blocking exclusive lock on a file in the directory.
Another holder makes it fail with `ErrLocked`:

```go
ctx := context.Background()
lock, err := dir.Lock(ctx, "controller.lock")
if err != nil {
	panic(err)
}
defer func() { _ = lock.Close() }()

_, err = dir.Lock(ctx, "controller.lock")
fmt.Println(errors.Is(err, state.ErrLocked))
```

The lock lasts until the returned `Lock` is closed or the process exits. A `Lock`
dropped without `Close` stays held, and commands the process starts do not
inherit it. The lock file is created with mode 0600 and left in place, and a
symlink in its place is refused.

`LockWait` waits while another holder has the lock, until its context ends:

```go
ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
defer cancel()
_, err = dir.LockWait(ctx, "controller.lock")
fmt.Println(errors.Is(err, context.DeadlineExceeded))
```

It tries at once, then after 10 ms, doubling up to 250 ms, with each wait drawn
at random from the upper half of its step. A released lock goes to whoever tries
first: waiters have no order. For another schedule, loop over `Lock`.

### Digest a document

`JSONDigest` hashes a JSON document's content: key order and whitespace do not
change it, and a document with a duplicate member name has none.

```go
compact, err := state.JSONDigest([]byte(`{"phase":"applied","size":9007199254740993}`))
if err != nil {
	panic(err)
}
indented, err := state.JSONDigest([]byte("{\n  \"size\": 9007199254740993,\n  \"phase\": \"applied\"\n}\n"))
if err != nil {
	panic(err)
}
fmt.Println(compact == indented, state.ValidSHA256(compact))
_, err = state.JSONDigest([]byte(`{"phase":"applied","phase":"prepared"}`))
fmt.Println(err != nil)
```

The digest is the lowercase hex SHA-256 of a normal form: members sorted by
name, no insignificant whitespace, strings re-escaped as `encoding/json`
writes them (`"\u00e9"` and `"é"` are one string; `<`, `>` and `&` are
escaped), and numbers kept exactly as written, so `1` and `1.0` differ and
integers beyond float64 precision stay distinct. The document must be I-JSON
(RFC 7493): duplicate names, invalid UTF-8 and unpaired surrogate escapes are
refused. It is not an RFC 8785 canonical form, so another implementation's
digest of the same document can differ. `ValidSHA256` checks a digest's
format.

### Errors

| The error matches | When |
|---|---|
| `ErrPublished` | A write failed after its document was in place: the directory could not be synced, or the temporary file could not be removed. An error without it published nothing |
| `fs.ErrExist` | `CreateJSON` or `CreateBytes` found an entry with the name |
| `os.ErrNotExist` | A read found no file |
| `ErrTooLarge` | A read found a file over the bound, or a write's document is over it; the write created nothing |
| `ErrNotRegular` | A read or a lock found a directory, FIFO, device or socket, or a symlink where it follows none |
| `ErrLocked` | `Lock` found the lock held |
| `errors.ErrUnsupported` | A write or `Sync` on Windows, or `Lock` or `LockWait` outside Linux and macOS; nothing was created |
| `context.Canceled`, `context.DeadlineExceeded` | The context ended first: a write published nothing, a read returned nothing, and `LockWait` holds no lock |

A size, file type or decode error names the file as you gave it. A name or a
bound that is not accepted has its own message. A read that fails returns nothing
to use: discard `target`.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/state): every exported identifier, with examples.

## Configuration

The module has no environment variables or global state.

| Setting | Default | Accepted |
|---|---|---|
| `WithMaxBytes` | `DefaultMaxBytes`, 1 MiB | 1 byte to 128 MiB, the most a `Dir`'s read accepts or its write produces |
| `maxBytes` (`ReadFile`) | none | 1 byte to 128 MiB |
| `name` (every method) | none | One leaf name: no separator, `.` or `..` |
| `age` (`Sweep`) | none | Positive, and longer than any write takes |

## Operations

The package has no goroutines, logs or metrics. Each call checks its context
between steps, until a write has published its document or a read has the
whole file; a JSON read checks once more before it decodes. A context that ends
after that does not fail the call.

- **`ErrPublished`:** the document is in place and readers see it. Until the
  directory is synced, a power loss can still undo the write: call `Sync`, or
  write the document again. A repeated create fails with `fs.ErrExist`. Never
  repeat an external side effect because its receipt's write matched this error.
- **Leftover `.state-*` files:** a process killed mid-write leaves its
  mode-0600 temporary file. `Sweep` removes those older than the age you give
  it. It leaves the `.ops-state-*` files of v0.3.0 and earlier, which are safe
  to remove by hand.
- **`ErrLocked`:** another process holds the lock; find it with
  `lsof <dir>/<name>`.

The filesystem must support rename, hard links and directory sync in one
directory.

## Security

- Use private, trusted directories: the package is not a sandbox against a
  user who can rewrite them.
- A `Dir` stays in the opened directory even if its path changes.
  For a symlink named `link.json` pointing at `claim.json`, `ReadJSONStrict`
  refuses the link, `CreateJSON` returns an error matching `os.ErrExist` and
  `WriteJSON` replaces the link with a regular file. The target stays
  unchanged. `ReadFile` follows symlinks.
- A lock coordinates processes on one host's filesystem, not across hosts.
- Contents are never logged.

## Dependencies

The Go standard library only. Tests use Testify.

## Build and test

```bash
make test-native-unit test-native-integration
```

[CONTRIBUTING.md](../CONTRIBUTING.md) covers the release check and the rest
of the development loop.

## Code map

| File | Responsibility |
|---|---|
| `dir.go` | `Dir`, its constructors and options, and the check on names |
| `files.go` | `Dir`'s JSON and byte reads and writes, exclusive creation, atomic publication |
| `sweep.go` | `Dir.Sweep` and the names of temporary files |
| `input.go` | `ReadFile`, and what every bounded read checks |
| `sync.go` | `Dir.Sync`, directory durability, and the platform writes refuse |
| `lock.go` | `Dir.Lock`, `Dir.LockWait`, `Lock` and `ErrLocked` |
| `errors.go` | `ErrPublished`, `ErrTooLarge`, `ErrNotRegular`, and the check on bounds |
| `platform_unix.go`, `platform_other.go` | What Linux and macOS give the package and other platforms do not: `flock(2)` and the non-blocking open flag |
| `digest.go` | `JSONDigest` and `ValidSHA256` |
| `example_test.go`, `example_unix_test.go` | The examples on pkg.go.dev and in this README |
| `*_integration_test.go`, `digest_test.go`, `platform_windows_test.go` | Real files, modes, races, cancellation, sweeps, locks and digests; on Windows, the refusals |

## License

[MIT](LICENSE).
