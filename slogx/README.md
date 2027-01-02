# github.com/ashtonian/pkg/slogx

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/slogx.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/slogx) · [Changelog](CHANGELOG.md)

`slogx` builds a service's JSON logger on `log/slog`.

- **A level you can change at runtime.** The logger reads its level from a
  `slog.LevelVar` you hold.
- **Trace, below Debug.** `LevelTrace` prints as `TRACE`, and `Level` reads the
  name from a flag, a variable or a config file. `log/slog` refuses the name
  and prints the level as `DEBUG-8`.
- **Ids from the context.** `WithAttrs` puts a request id or a job id into a
  context once, and every entry logged with that context has it.
- **A startup entry no level drops.** `Starting` writes what started, at which
  version, level and settings.

It gives you a plain `*slog.Logger`, so the packages you pass it to import
`log/slog` and nothing from here. There is no package-level logger, and
`slogx` never calls `slog.SetDefault`. To log the requests an HTTP client
makes, see [`httpx/logging`](../httpx/docs/observability.md).

Requires Go 1.26 or later. The module is pre-1.0: a minor version may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/slogx
```

## Quick start

```go
level := new(slog.LevelVar)
level.Set(slog.LevelWarn)
logger := slogx.New(os.Stdout, level)

err := slogx.Starting(ctx, logger, level, "orders", slogx.BuildVersion(),
	slog.String("addr", ":8080"),
	slog.Bool("db_password_set", true),
)
if err != nil {
	return err
}

// Where a request arrives, and wherever a stage learns another id.
ctx = slogx.WithAttrs(ctx, slog.String("request_id", "7f3a"))

logger.InfoContext(ctx, "dropped at warn")
logger.WarnContext(ctx, "payment provider slow", slog.Int("attempt", 2))
level.Set(slogx.LevelTrace)
logger.Log(ctx, slogx.LevelTrace, "response body", slog.Int("bytes", 512))
```

```text
{"time":"…","level":"INFO","msg":"starting","service":"orders","version":"v1.4.0","log_level":"WARN","addr":":8080","db_password_set":true}
{"time":"…","level":"WARN","msg":"payment provider slow","attempt":2,"request_id":"7f3a"}
{"time":"…","level":"TRACE","msg":"response body","bytes":512,"request_id":"7f3a"}
```

## Usage

### Read the level from a flag or a config

`Level` is a text value, so the `flag` package, `encoding/json` and a config
loader read it:

```go
var flagLevel slogx.Level
flags := flag.NewFlagSet("orders", flag.ContinueOnError)
flags.TextVar(&flagLevel, "log-level", slogx.Level(slog.LevelWarn), "trace, debug, info, warn or error")
err := flags.Parse([]string{"-log-level=trace"})
if err != nil {
	fmt.Println(err)
	return
}
level.Set(flagLevel.Level())
```

With [`config`](../config/README.md), use it as the type of a field:
``LogLevel slogx.Level `config:"log_level" default:"warn"` ``. The
[settings store recipe](../config/examples/cookbook/settingsstore/README.md)
does, and writes its redacted config in the startup entry. The
[service recipe](../config/examples/cookbook/service/README.md) changes the
level on a reload.

### Add ids to your own handler

`New` writes JSON. For another format, give your handler the ids with
`NewContextHandler`:

```go
text := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: dropTime})
logger := slog.New(slogx.NewContextHandler(text))

ctx := slogx.WithAttrs(context.Background(), slog.String("job_id", "42"))
logger.WithGroup("copy").InfoContext(ctx, "file copied", slog.Int("bytes", 512))
```

```text
level=INFO msg="file copied" copy.bytes=512 job_id=42
```

The id is outside the group: an id has the same place in every entry, whatever
groups the logger has open.

## Configuration

The module has no settings. The level of a zero `slog.LevelVar` is `INFO`. A
service that should be quiet while healthy sets `slog.LevelWarn` before it
logs, as above.

| Name | slog level | Use |
|---|---|---|
| `error` | 8 | A failure that needs someone's attention |
| `warn` | 4 | Degraded but handled |
| `info` | 0 | What the service does, operation by operation |
| `debug` | -4 | The decisions inside one unit of work |
| `trace` | -12 | Payloads, loops, health checks |

Names are read in any case. An offset such as `info+2` works for the four
standard names, as in `log/slog`.

## Operations

The module starts no goroutines and has no metrics. Each entry is one write to
the writer you pass.

- **An entry has no id.** It was logged without the context, with `Info` in
  place of `InfoContext`, or with a context from before `WithAttrs`.
- **An id appears twice.** It is in the context and was also given to the
  logger or the call. `WithAttrs` replaces only what another `WithAttrs` put
  there.
- **`version` is `(devel)`.** The program ran with `go run`, or was built
  without its `.git` directory, as in many container builds. Copy `.git` into
  the build, or pass your own version to `Starting` in place of
  `BuildVersion()`.
- **Trace prints as `DEBUG-8`.** The handler is one of your own. Only `New`
  writes the name.

## Security

`slogx` writes what it is given and redacts nothing. Give `Starting` settings
whose secrets are already removed, for example as `set` or `unset`, and keep
tokens and personal data out of `WithAttrs`: they would be in every entry.

## Dependencies

The Go standard library. The tests use nothing else.

## Build and test

```bash
make test-slogx slogx-release-check
```

[CONTRIBUTING.md](../CONTRIBUTING.md) covers the rest of the development loop.

## Code map

| File | Responsibility |
|---|---|
| `slogx.go` | `New`, `Starting` and `BuildVersion` |
| `level.go` | `LevelTrace`, `Level` and how the level is printed |
| `context.go` | `WithAttrs` and the handler that adds the attributes |
| `example_test.go` | The examples the README quotes |

## License

[MIT](LICENSE).
