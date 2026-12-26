# github.com/ashtonian/pkg/state

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/state.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/state)

`state` keeps small local state files safe to read and write from cooperating
processes. It is for tools and controllers that record receipts, progress or
settings on disk and must not leave a torn file, read an unbounded one, or let
two runs both think they went first.

- **Atomic, private writes:** a mode-0600 temporary file, synced, then renamed
  into place and the directory synced.
- **Create once:** creation refuses an existing entry, and says so with
  `fs.ErrExist`.
- **Bounded reads:** every read has a byte limit and refuses FIFOs and devices
  without blocking.
- **Directory handles:** the `...At` functions work through an `os.Root`, so
  renaming or replacing the directory's path cannot redirect them.
- **Lock file:** one holder at a time across processes on a host.
- **Content digest:** a SHA-256 of a JSON document that ignores key order and
  whitespace.

Requires Go 1.27 or later, on Linux or macOS, the platforms its writes and
lock are tested on. On Windows, which syncs only a directory opened for
writing, every write and `SyncRoot` return an error matching
`errors.ErrUnsupported` before they create anything; outside Linux and macOS,
so does `LockFile`. Reads, digests and validation make no platform-specific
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
    err = state.CreateJSONBounded(ctx, file, 1024, map[string]string{"phase": "prepared"})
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

The path-based functions (`ReadJSON`, `WriteJSON`, `CreateJSONBounded`)
do the same from a path, follow symlinks when reading, and create missing
parent directories with mode 0700 when writing. A write replaces a symlink at
the path with the document; it does not write through it. Open nested
directories with `root.OpenRoot`.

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

The lock lasts until the returned file is closed or the process exits. Keep
the file referenced for as long as you need the lock: if it becomes
unreachable, the garbage collector closes it and releases the lock. The lock
file is created with mode 0600, and a symlink in its place is refused.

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
| `fs.ErrExist` | `CreateJSONBounded`, `CreateJSONAt` or `CreateBytesAt` found an entry with the name |
| `os.ErrNotExist` | A read found no file |
| `ErrLocked` | `LockFile` found the lock held |
| `errors.ErrUnsupported` | A write or `SyncRoot` on Windows, or `LockFile` outside Linux and macOS; nothing was created |
| `context.Canceled`, `context.DeadlineExceeded` | The context ended first: a write published nothing, and a read returned nothing |

Size, name and format failures have their own messages. A read that fails
returns nothing to use: discard `target`.

## Documentation

- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/state): every exported identifier, with examples.

## Configuration

The module has no configuration, environment variables or global state. Each
call takes its own bounds:

| Parameter | Accepted |
|---|---|
| `maxBytes` | 1 byte to 128 MiB, the most a read accepts or a bounded write produces |
| `name` (`...At` functions) | One leaf name: no separator, `.` or `..` |
| `file` (path functions) | A path ending in a file name |

`WriteJSON` alone has no bound; use `WriteJSONBounded` for values sized from
outside input.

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
- **Leftover `.ops-state-*` files:** a process killed mid-write leaves its
  mode-0600 temporary file. Remove them once no process is writing to the
  directory.
- **`ErrLocked`:** another process holds the lock; find it with
  `lsof <dir>/<name>`.

The filesystem must support rename, hard links and directory sync in one
directory.

## Security

- Use private, trusted directories: the package is not a sandbox against a
  user who can rewrite them.
- The `...At` functions refuse symlinked leaves and cannot be redirected by a
  swapped directory path; the path functions follow symlinks when reading.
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
| `lock.go` | `LockFile` and `ErrLocked` |
| `platform_unix.go`, `platform_other.go` | What Linux and macOS give the package and other platforms do not: `flock(2)` and the non-blocking open flag |
| `digest.go` | `JSONDigest` and `ValidSHA256` |
| `example_test.go`, `example_unix_test.go` | The examples on pkg.go.dev and in this README |
| `*_integration_test.go`, `digest_test.go`, `platform_windows_test.go` | Real files, modes, races, cancellation, locks and digests; on Windows, the refusals |

## License

[MIT](LICENSE).
