# config

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/config.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/config) · [Changelog](CHANGELOG.md)

Typed configuration for Go services, taking any [koanf](https://github.com/knadh/koanf) provider or parser.
Declare one tagged struct, then load defaults, files, environment variables
and providers through one validated pipeline.

- **One schema.** Struct tags define keys, defaults, validation, environment
  names, help text and redaction; a `Defaulter`'s `SetDefaults` sets, in typed code, the defaults a tag cannot say: per program, per path.
- **Layered sources.** Combine files, environment variables, CLI flags and
  any koanf provider, with explicit precedence.
- **Validated reloads.** Watch files, poll or use signals; a failed reload
  leaves the previous config live.
- **Live changes.** Appliers update running subsystems and report changes
  that still require a restart.
- **Safe inspection.** Print redacted values, diffs, provenance, starter
  files and JSON Schema from the same struct.

Requires **Go 1.27 or later**. The module is pre-1.0; minor releases may
change its API.

## Install

```bash
go get github.com/ashtonian/pkg/config
```

## Quick start

```go
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

type DBConfig struct {
	Host     string `config:"host" default:"localhost" desc:"Database host"`
	MaxConns int    `config:"max_conns" default:"25" validate:"min=1" desc:"Connection pool size"`
	Password string `config:"password" validate:"required" desc:"Database password"`
}

type AppConfig struct {
	Port     int           `config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
	Timeout  time.Duration `config:"timeout" default:"30s" desc:"Request timeout"`
	LogLevel slog.Level    `config:"log_level" default:"info" desc:"Lowest level logged"`
	DB       DBConfig      `config:"db"`
}

func main() {
	logLevel := new(slog.LevelVar) // info until the config sets it
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))
	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithFile("config.yaml"), // optional: skipped when absent
		config.WithEnvPrefix("APP"),    // APP_PORT, APP_DB_MAX_CONNS, APP_DB_PASSWORD, ...
		config.WithLogger(logger),      // a load given no logger logs nothing
	)
	if err != nil {
		logger.Error("loading config", slog.Any("error", err)) // names the failing key, never a secret's value
		os.Exit(1)
	}
	logLevel.Set(cfg.LogLevel)
	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stderr))
	if err != nil {
		logger.Error("printing config", slog.Any("error", err))
		os.Exit(1)
	}
}
```

```txt
$ go run .
{"time":"2026-10-13T09:00:00Z","level":"ERROR","msg":"loading config","error":"config validation: db.password(required)"}

$ APP_DB_PASSWORD=s3cret APP_DB_MAX_CONNS=50 go run .
FIELD         VALUE       TYPE
------------------------------------------
port          8080        int
timeout       30s         time.Duration
log_level     INFO        slog.Level
db.host       localhost   string
db.max_conns  50          int
db.password   [REDACTED]  string
```

The logger exists before the load, and its `slog.LevelVar` takes the level the config sets. A load given no logger logs nothing; a reloader requires one.

The program is [`examples/quickstart`](examples/quickstart/main.go). Every Go block in the guides is cut from an example that runs as a test, with its output checked, and appears on [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/config#pkg-examples).

## Guides

| Task | Guide |
|---|---|
| Define fields, defaults, validation and key migrations | [Schema and validation](docs/schema.md) |
| Combine files, variables and remote providers | [Sources and precedence](docs/sources.md) |
| Resolve credentials from a secret store | [Secrets](docs/secrets.md) |
| Watch config and apply changes to a running service | [Hot reload](docs/reloading.md) |
| Print, explain, diff or generate configuration | [Inspection and output](docs/inspection.md) |
| Check settings an API or a database writes, and load them as a source | [Stored settings](docs/stored-settings.md) |
| Add CLI flags or keep an existing koanf loader | [Integrations](docs/integrations.md), [Kong provider](kongprovider/README.md) |
| Find errors, log events, metrics, types and every option | [Reference and operations](docs/reference.md) |
| Run a complete service or provider recipe | [Cookbook](examples/cookbook/README.md) |

The [Go API reference](https://pkg.go.dev/github.com/ashtonian/pkg/config) has
the runnable examples the guides quote.

## API

| Job | Entry points |
|---|---|
| Load | `Load`, `LoadSnapshot` (with provenance), `Decode` (a map in hand), `NewLoader` (the same options again, compared with the load before) |
| Reload and apply | `reload.New`, `reload.NewFrom`, `reload.NewFunc`, `reload.Applier`; a `reload.Reloader`'s `Config`, `Snapshot`, `Reload`, `Arm`, `Run`, `SourceChanged`, `Stop` |
| Print and generate | `inspect.PrintRedacted`, `inspect.PrintUsage`, `inspect.PrintEnv`, `inspect.PrintTemplate`, `inspect.PrintExplain`, `inspect.JSONSchema`, `Diff`, `RedactText` |
| Keys and stored settings | `CheckKey`, `DecodeKey`, `DecodeEdits`, `CanonicalKey`, `ParseKey`, `KeyOf`, `NewMapProvider` |
| Describe fields | `FieldsChecked`, `FieldFor`, `MatchFields`, `MatchTargets`, `inspect.Usage`, `inspect.Tree`, `inspect.TreeFunc`, `inspect.RedactedMapChecked` |
| Errors | One category sentinel per error (`ErrValidation`, `ErrSource`, …); `Diagnose` turns an error into a `Problem` for a status endpoint |

[`config/inspect`](inspect/doc.go) is the package that prints and documents a config; it reads one and never loads it.

[`config/reload`](reload/doc.go) is the package that keeps a config live; it runs a `Loader`, and `config` does not import it.

Interfaces a config type or provider implements — `Validatable`, `Defaulter`, `ForeignTagDeclarer`, `ContextProvider`, `OriginProvider` — and the values a caller reads back are in [types you will read](docs/reference.md#types-you-will-read).

## Configuration

| Concern | Options and tags | Guide |
|---|---|---|
| Keys, defaults, rules, help, secrecy | Tags: `config`, `default`, `validate`, `desc`, `example`, `secret`, `sensitive`, `env`, `alias`, `sep`, `format`, `reload`, `envref` | [Schema](docs/schema.md) |
| Files | `WithFile`, `WithFiles`, `WithRequiredFile`, `WithFileParser` (YAML and JSON built in), `YAMLParser`, `WithMaxFileBytes` | [Sources](docs/sources.md) |
| Environment | `WithEnvPrefix`, `WithEnvPrefixes`, `WithEnviron`; claim names read elsewhere with `WithVariablesOf`, `WithKnownVariables`, `WithVariableFilter` | [Environment variables](docs/sources.md#environment-variables) |
| Other sources | `WithDefaults`, `WithBaseProvider`, `WithOverrideProvider`, `WithBaseEntries`, `WithOverrideEntries`; per source `WithInvalidEntries`, `WithUnknownEntries` | [Any koanf provider](docs/sources.md#any-koanf-provider), [Stored settings](docs/stored-settings.md) |
| Unknown keys | Strict by default; `WithUnknownKeys`, `WithAllowUnknownKeys`; claim a sibling's keys in a shared file with `WithKeysOf` | [Unknown keys](docs/schema.md#decoding-and-unknown-keys) |
| Secrets and hooks | `WithSecretPopulator`, `SecretsFrom`, `WithPostLoad`, `WithDecodeHook` | [Secrets](docs/secrets.md), [Post-load hooks](docs/schema.md#post-load-hooks), [Decoding](docs/schema.md#decoding-and-unknown-keys) |
| Validation | `validate` tags and `Validate()`; `WithValidator`, `WithSkipValidation` | [Validation](docs/schema.md#validation) |
| Reload triggers | `reload.WithFileWatch` (500ms debounce at 0), `reload.WithWatchedFiles`, `reload.WithPollInterval`, `reload.WithSignal` | [Hot reload](docs/reloading.md) |
| Reload deadline and retry | `reload.WithReloadTimeout` (30s), `reload.WithRetry` (1s doubling to 1m) | [Timeouts and retries](docs/reloading.md#timeouts-and-retries) |
| Applying changes | `reload.WithApplier`, `reload.WithTags`, `reload.WithTagChecks`, `reload.WithOnSuccess`, `reload.WithOnError` | [Hot reload](docs/reloading.md), [Applying changes](docs/reloading.md#applying-changes), [Declared reload classes](docs/reloading.md#declared-reload-classes) |
| Logging | `WithLogger` (a load logs nothing without it); the logger `reload.New`, `reload.NewFrom` and `reload.NewFunc` require | [Observability](docs/reference.md#observability) |

Every option with its default is in the [options reference](docs/reference.md#options). A load, every generator and checked redaction refuse a tag key that misspells one of config's (`defualt`, `envRef`); a type lists another library's keys with a `ForeignTagKeys` method.

## Build and test

From the repository root, `make test` runs module race tests and `make lint`
runs vet and staticcheck. `make release-check` verifies standalone module
builds; `make ci` also checks the examples and cookbook. The quick start runs
with `cd config/examples/quickstart && APP_DB_PASSWORD=test go run .`.
See the [contributor workflow](../CONTRIBUTING.md).

## Operations

The [observability reference](docs/reference.md#observability) lists every log
event with what to do about it, and a Prometheus example. Alert on
`config reload failed` and a rising failure count, and on the file-watch
errors, which mean a file change may not reload. Failed loads keep the previous
snapshot; failed appliers leave the desired config published and report what
still needs applying. `Snapshot.UnknownKeys` records only the input accepted
by that published generation, and `Snapshot.Shadowed` every input a
higher-precedence source outranks; a reload that reads an edit such a source
keeps from taking effect lists it in `reload.Result.Shadowed` and logs a
warning (see [shadowed inputs](docs/sources.md#shadowed-inputs)). Use
`Stop(ctx)` with a shutdown deadline.

Reflection metadata is computed once per Go type and kept for the life of the
process, never with a configuration value in it; see
[reflection metadata](docs/reference.md#reflection-metadata).

## Security

Diagnostic printers, diffs and usage metadata withhold sensitive values.
A field whose Go name, key, `alias` or `env` variable has a credential word
among its words (`APIKey`, `db_password`; not `Keyspace`), and a map key that
has one, redact text-capable values; numeric counters,
booleans and durations keep ordinary diagnostics. Explicit `sensitive:"true"` and
`secret` tags remain authoritative. `RedactText` also removes recognizable
credential shapes from text and bytes while retaining non-secret context. `inspect.Tree` and `inspect.TreeFunc` expose raw values
for export and caller-defined policies; choose the redacted functions for
logs. Errors returned by application providers and hooks pass through, so
those components own their error-message redaction.

## Dependencies

The module uses gowalker for field discovery, go-playground/validator for
validation, fsnotify for file watching, and `go.yaml.in/yaml/v3` for YAML files
and output. koanf's providers and parsers
satisfy `Provider` and `Parser`, and the module requires none of koanf: the
[cookbook](examples/cookbook/README.md#build-and-test), a module of its own,
tests that they do. Versions are in [go.mod](go.mod). No external service is
required; remote providers and secret stores are application-supplied. The
module has no application or metrics-library dependency.

## Code map

The packages under `internal/` and the files of the root form layers. A row uses what it and the rows above it hold.

| File | Responsibility |
|---|---|
| `internal/deepcopy` | The deep copy behind `Clone`, which config takes of defaults, provider data and stage snapshots; released kongprovider versions before `config.Clone` import it |
| `internal/cfgerr` | The errors more than one package answers for: the sentinels, each declared again where it is documented, an ended context's, and a panicking source's |
| `internal/keypath` | The key grammar: parsed, spelled and compared |
| `internal/jsontext` | The JSON reader: integers kept as integers, a key set twice refused |
| `internal/credname` | The words that make a field name, a map key or a URL's query parameter a credential's |
| `internal/redact` | What `RedactText` scrubs, and the placeholders a withheld value prints as |
| `internal/clock`, `internal/filewatch` | The clock a reloader's debounce, recheck and poll timers run on, with a fake for tests in `clocktest`; the file watch, and the digest that says whether a path changed |
| `internal/schema` | What a config type says: its keys, their fields, reload classes, variable names and sensitivity; each map key type's text; how `internal/decode` is to read its structs; a value read along the type; why a key is not one of the type's |
| `internal/decode` | A source's values set into Go ones, by a plan built once per type: every conversion, the number or bool a field cannot hold refused, each failure and each key no field reads placed by its path |
| `internal/input` | A source's tree: rewritten to the schema's keys, merged by the rule every source follows (a map merges by key, typed or not; a list edit sets elements), and decoded, each failure placed at a key; the `config:"-"` fields of typed sections carried beside the merge |
| `internal/diff` | Two values compared key by key, each difference described with sensitive values withheld, and the key of the field a pointer addresses |
| `internal/defaults` | What a type declares as defaults: its tags, its `Defaulter`s, and those of its maps' and lists' elements |
| `internal/validate` | The walk that runs a config's own `Validate` methods, and the default validator: the rules read once per type, its failures placed at keys, and its cycle check: whether a type can hold a cycle on go-playground's paths, and for one that can, the value walked along those paths, a cycle refused with `ErrValidation` before the validator would walk it forever |
| `config.go`, `pipeline.go`, `options.go`, `loader.go`, `stages.go` | The `Load` pipeline, stage by stage, and its options, and the `Loader` that runs it again and compares; every source read and prepared as a layer, then the layers merged in rank order; the stage a load is in, for a reload that recovers a panic there |
| `fileread.go`, `fileread_darwin.go`, `fileread_other.go` | A config file read within its size bound, on a goroutine when the path is not a regular file; how a named pipe is read to its end on macOS |
| `provider.go`, `yaml.go`, `entries.go` | The `Provider`, `Parser` and `ContextProvider` interfaces, `NewMapProvider`'s dotted or nested maps and `YAMLParser`; `WithBaseEntries`/`WithOverrideEntries` entries in the key grammar, and `WithInvalidEntries`, which has a source's entries judged against the final configuration |
| `judge.go` | The judging itself: which entries of the `WithInvalidEntries` sources merge, each set of them judged over the final merge of every layer, and why each other entry is withheld |
| `unknown.go` | What claims input no field decodes: `WithUnknownEntries` for the unknown keys one source set, `WithKeysOf` for another type's keys, with top-level `x-` keys, and `WithKnownVariables`, `WithVariableFilter` and `WithVariablesOf` for environment variables |
| `key.go`, `check_key.go`, `edits.go` | `Key`, `ParseKey` and `FormerKey`; key checks (`CheckKey`, `DecodeKey`, `CanonicalKey`, `DecodeEdits`) and key edits: canonical keys, a batch resolved, rewritten and checked against itself, then set as a source |
| `decode_hook.go` | `WithDecodeHook`'s functions as `internal/decode` calls them, and several as one |
| `errors.go` | Error categories, `Validatable`, `DecodeError`, `UnknownKeysError`, the one place a `*KeyError` is made, its reasons worded as diagnostics may show keys, and `Diagnose` and its kinds |
| `field.go` | `Field` and the functions that return it, the reload classes, `FieldName`, `DefaultsFromTags`, `ListElements`, `ForeignTagDeclarer` and `Defaulter`, over `internal/schema` and `internal/defaults` |
| `clone.go` | `Clone`, over `internal/deepcopy` |
| `diff.go` | `Diff`, `RestartChanges`, `KeyOf`, `KeyOfValue`, `MatchFields`, `IndexTargets`, `MatchTargets` and the types they return, over `internal/diff` |
| `provenance.go`, `shadow.go` | Value origins; shadowed inputs: what a higher-precedence source outranks, and which edits a reload could not apply |
| `secrets.go` | `SecretsFrom`, secret tags and their population, and `RedactText` |
| `inspect/` | Everything that prints or documents a config: values as trees and tables with secrets redacted (`print.go`, `render.go`), as environment variables (`envout.go`) and with where each came from (`explain.go`); a type's usage (`usage.go`, `constraints.go`, `read_defaults.go`), starter files (`template.go`) and JSON Schema (`jsonschema.go`) |
| `reload/` | The reloader: publication, triggers and policy (`reloader.go`, `options.go`, `tags.go`), what each applier has applied (`applier.go`), and what a reload reports (`snapshot.go`, `errors.go`) |
| `internal/configtest` | Fixtures the packages' tests share |
| `examples/quickstart/main.go` | The program the [quick start](#quick-start) is cut from |

## License

[MIT](LICENSE).
