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
- **Directory handles:** the `...At` functions work through an `os.Root`, so
  renaming or replacing the directory's path cannot redirect them.
- **Lock file:** one holder at a time across processes on a host.
- **Content digest:** a SHA-256 of a JSON document that ignores key order and
  whitespace.

Requires Go 1.27 or later, on Linux or macOS, the platforms its writes and
lock are tested on. On Windows, which syncs only a directory opened for
writing, every write and `SyncRoot` return an error matching
`errors.ErrUnsupported` before they create anything; outside Linux and macOS,
so do `LockFile` and `LockFileWait`. Reads, digests and validation make no platform-specific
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
    "path/filepath"

    "github.com/ashtonian/pkg/state"
)

func main() {
    directory, err := os.MkdirTemp("", "state-example-")
    if err != nil { panic(err) }
    defer os.RemoveAll(directory)
    file := filepath.Join(directory, "receipt.json")
    ctx := context.Background()
    err = state.CreateJSON(ctx, file, 1024, map[string]string{"phase": "prepared"})
    if err != nil { panic(err) }
    var receipt map[string]string
    err = state.ReadJSONStrict(ctx, file, 1024, &receipt)
    if err != nil { panic(err) }
    fmt.Println(receipt["phase"])
}
```

```text
prepared
```

## Usage

### Choose a function

Every operation takes a path, or an `os.Root` and a leaf name, and a byte bound,
`maxBytes`:

| Operation | By path | In an `os.Root` |
|---|---|---|
| Read bytes | `ReadFile` | `ReadFileAt` |
| Read JSON | `ReadJSON` | `ReadJSONAt` |
| Read JSON, refusing unknown fields and trailing data | `ReadJSONStrict` | `ReadJSONStrictAt` |
| Replace with JSON | `WriteJSON` | `WriteJSONAt` |
| Replace with bytes | `WriteBytes` | `WriteBytesAt` |
| Create once from JSON | `CreateJSON` | `CreateJSONAt` |
| Create once from bytes | `CreateBytes` | `CreateBytesAt` |

By path, a read follows symlinks, and a write creates missing parent directories
with mode 0700 and replaces a symlink at the path instead of writing through it.
In a root, a read refuses a symlink.

### Write through a directory handle

Open the directory once as an `os.Root` and pass leaf names. A write replaces
the document atomically; a strict read refuses unknown fields and symlinks.

```go
ctx := context.Background()
err = state.WriteJSONAt(ctx, root, "receipt.json", 1<<20, receipt{Phase: "prepared"})
if err != nil {
	panic(err)
}
err = state.WriteJSONAt(ctx, root, "receipt.json", 1<<20, receipt{Phase: "applied"})
if err != nil {
	panic(err)
}
var got receipt
err = state.ReadJSONStrictAt(ctx, root, "receipt.json", 1<<20, &got)
if err != nil {
	panic(err)
}
```

Open nested directories with `root.OpenRoot`.

### Create once

`Create...` publishes the document only if no entry has its name, symlinks
included, so exactly one of several racing processes succeeds:

```go
for _, phase := range []string{"first", "second"} {
	err = state.CreateJSONAt(ctx, root, "run.json", 1<<20, receipt{Phase: phase})
	switch {
	case errors.Is(err, fs.ErrExist):
		fmt.Println(phase, "found an existing run")
	case err != nil:
		panic(err)
	default:
		fmt.Println(phase, "created the run")
	}
}
```

### Hold a lock

`LockFile` takes a non-blocking exclusive lock on a file under the root.
Another holder makes it fail with `ErrLocked`:

```go
ctx := context.Background()
lock, err := state.LockFile(ctx, root, "controller.lock")
if err != nil {
	panic(err)
}
defer func() { _ = lock.Close() }()

_, err = state.LockFile(ctx, root, "controller.lock")
fmt.Println(errors.Is(err, state.ErrLocked))
```

The lock lasts until the returned `Lock` is closed or the process exits. A `Lock`
dropped without `Close` stays held, and commands the process starts do not
inherit it. The lock file is created with mode 0600 and left in place, and a
symlink in its place is refused.

`LockFileWait` waits while another holder has the lock, until its context ends:

```go
ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
defer cancel()
_, err = state.LockFileWait(ctx, root, "controller.lock")
fmt.Println(errors.Is(err, context.DeadlineExceeded))
```

It tries at once, then after 10 ms, doubling up to 250 ms, with each wait drawn
at random from the upper half of its step. A released lock goes to whoever tries
first: waiters have no order. For another schedule, loop over `LockFile`.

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
| `fs.ErrExist` | A `Create...` function found an entry with the name |
| `os.ErrNotExist` | A read found no file |
| `ErrTooLarge` | A read found a file over `maxBytes`, or a write's document is over it; the write created nothing |
| `ErrNotRegular` | A read or a lock found a directory, FIFO, device or socket, or a symlink where it follows none |
| `ErrLocked` | `LockFile` found the lock held |
| `errors.ErrUnsupported` | A write or `SyncRoot` on Windows, or `LockFile` or `LockFileWait` outside Linux and macOS; nothing was created |
| `context.Canceled`, `context.DeadlineExceeded` | The context ended first: a write published nothing, a read returned nothing, and `LockFileWait` holds no lock |

A size, file type or decode error names the file as you gave it. A name or a
bound that is not accepted has its own message. A read that fails returns nothing
to use: discard `target`.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/state): every exported identifier, with examples.

## Configuration

The module has no configuration, environment variables or global state. Each
call takes its own bounds:

| Parameter | Accepted |
|---|---|
| `maxBytes` | 1 byte to 128 MiB, the most a read accepts or a write produces |
| `name` (`...At` functions) | One leaf name: no separator, `.` or `..` |
| `file` (path functions) | A path ending in a file name |

## Operations

The package has no goroutines, logs or metrics. Each call checks its context
between steps, until a write has published its document or a read has the
whole file; a JSON read checks once more before it decodes. A context that ends
after that does not fail the call.

- **An error after publication:** syncing the directory, or removing the
  temporary file after an exclusive link, can fail after the document is in
  place. Read the document before deciding what to do; a retried `Create...`
  fails with `fs.ErrExist`. Never repeat an external side effect only because
  its receipt write failed.
- **Leftover `.state-*` files:** a process killed mid-write leaves its
  mode-0600 temporary file, which v0.3.0 and earlier named `.ops-state-*`.
  Remove both once no process is writing to the directory.
- **`ErrLocked`:** another process holds the lock; find it with
  `lsof <dir>/<name>`.

The filesystem must support rename, hard links and directory sync in one
directory.

## Security

- Use private, trusted directories: the package is not a sandbox against a
  user who can rewrite them.
- Rooted operations stay in the opened directory even if its path changes.
  For a symlink named `link.json` pointing at `claim.json`, `ReadJSONStrictAt`
  refuses the link, `CreateJSONAt` returns an error matching `os.ErrExist` and
  `WriteJSONAt` replaces the link with a regular file. The target stays
  unchanged. Path-based reads follow symlinks.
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
| `files.go` | JSON and byte reads and writes, exclusive creation, atomic publication |
| `input.go` | Bounded regular-file reads |
| `sync.go` | `SyncRoot`, directory durability, and the platform writes refuse |
| `lock.go` | `LockFile`, `LockFileWait`, `Lock` and `ErrLocked` |
| `errors.go` | `ErrTooLarge`, `ErrNotRegular`, and the checks on bounds and leaf names |
| `platform_unix.go`, `platform_other.go` | What Linux and macOS give the package and other platforms do not: `flock(2)` and the non-blocking open flag |
| `digest.go` | `JSONDigest` and `ValidSHA256` |
| `example_test.go`, `example_unix_test.go` | The examples on pkg.go.dev and in this README |
| `*_integration_test.go`, `digest_test.go`, `platform_windows_test.go` | Real files, modes, races, cancellation, locks and digests; on Windows, the refusals |

## License

[MIT](LICENSE).
