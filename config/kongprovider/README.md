# kongprovider

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/config/kongprovider.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/config/kongprovider) · [Changelog](CHANGELOG.md)

Wires a [Kong](https://github.com/alecthomas/kong) CLI to [`config`](../README.md), so one config struct is the schema for files, the environment, secrets and flags. Embed the struct in the command that uses it and Kong makes a flag of every field. `Load` loads the config while Kong parses, before Kong validates, so the command, a `Run` method's parameter and every `Validate` method Kong calls see the loaded config, never Kong's defaults alone.

- **Flags from the schema.** Each flag's help is its field's `desc`, key, environment variables and effective default; the `validate` rules run on the loaded config.
- **Typed flags on top.** Only the flags a user typed are forwarded, in any spelling Kong accepts, so a flag left out never masks a file or a variable.
- **Reloading.** `LoadReloader` builds a `reload.Reloader[T]` from the same sources and binds it for `Run`.
- **Commands with their own config.** `Commands` wires a binary whose commands each declare a config, prefixes and instances, and keeps each command's unknown-variable report to what no command reads.
- **A settings reference.** `UsageFlags` adds each key's flag to `inspect.PrintUsage`, and `CommandConfigs` lists every command's settings.

Precedence, lowest to highest: `default` tags, a `Defaulter`'s `SetDefaults`, `config.WithDefaults`, base providers, files, the environment, override providers, then the typed flags ([sources and precedence](../docs/sources.md)). It is a module of its own, so `config` does not depend on Kong.

Requires Go 1.27+.

```bash
go get github.com/ashtonian/pkg/config/kongprovider
```

## Quick start

```go
package main

import (
	"context"
	"fmt"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"
)

// AppConfig is the schema: Kong makes --port and --log-level of it.
type AppConfig struct {
	Port     int    `config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
	LogLevel string `config:"log_level" default:"info" validate:"oneof=debug info warn error" desc:"Log level"`
}

type CLI struct {
	Config    string `type:"path" default:"config.yaml" help:"Config file."`
	AppConfig `embed:""`
}

func main() {
	var cli CLI
	files := func(*kong.Context) ([]config.Option, error) {
		files := []config.Option{config.WithFile(cli.Config)}
		return files, nil
	}
	kong.Parse(&cli, kongprovider.Load(context.Background(), &cli.AppConfig, []string{"APP"}, files))
	fmt.Printf("port %d, log level %s\n", cli.Port, cli.LogLevel)
}
```

```txt
$ cat config.yaml
log_level: warn

$ app
port 8080, log level warn

$ APP_PORT=9000 app --log-level debug
port 9000, log level debug

$ app --port 0
app: error: config validation: port(min=1)
```

The file sets `log_level`, `APP_PORT` overrides the default, and the typed `--log-level` overrides both; `--port 0` fails the struct's own rule before the program runs. The program is [`examples/minimal`](examples/minimal/main.go). A CLI with no commands holds the config at its root; one with commands puts it in the command that uses it, as below.

## Complete programs

Each program has a page beside its code: the program, what it prints and the
rules it shows.

| Program | Shows |
|---|---|
| [A complete CLI](examples/cli/README.md) | Flags, a config file, the environment and help from one config struct |
| [Reloading](examples/reload/README.md) | `LoadReloader`: a reloader built from the same sources and bound for `Run` |
| [Commands with their own config](examples/commands/README.md) | `Commands`: a config, prefixes and instances per command |

## Wiring by hand

`HelpFromConfig` and `WithOverridesFromStruct` are the two halves of `Load`, for a program that loads the config itself after Parse. This is `ExampleWithOverridesFromStruct`, with the `CLI` and `AppConfig` of [`example_test.go`](example_test.go), its arguments and environment fixed so the tests check its output; a program parses `os.Args[1:]`, leaves out `WithEnviron` to read its own environment, and adds `config.WithFile(cli.Config)`:

```go
var cli CLI
parser, err := kong.New(&cli, kongprovider.HelpFromConfig(&cli.AppConfig, "APP"))
if err != nil {
	fmt.Println(err)
	return
}
kctx, err := parser.Parse([]string{"--no-metrics"})
if err != nil {
	fmt.Println(err)
	return
}

cfg, err := config.Load[AppConfig](context.Background(),
	config.WithEnvPrefix("APP"),
	config.WithEnviron(func() []string {
		environ := []string{"APP_PORT=9000"}
		return environ
	}),
	kongprovider.WithOverridesFromStruct(kctx, &cli.AppConfig),
)
```

The struct inside the CLI is then Kong's view only — tag defaults and typed flags — and only `cfg` holds the environment, files and secrets. Two consequences follow, and they are why `Load` exists:

- **Kong validates its own view.** During Parse, before the load, Kong calls the `Validate` method of the config and of every exported embedded section on that view. A rule that refuses the defaults fails an invocation configured entirely by the environment as a usage error (exit 80) before the config loads, and a rule the loaded config breaks can pass Kong's check. Keep cross-field rules off the shared struct with this wiring, or use `Load`.
- **The struct is stale.** A `Run` method that reads its receiver sees the defaults for every field the environment or a file sets. Pass `cfg` instead.

Pass the same prefixes to `HelpFromConfig` and `config.WithEnvPrefixes`, or the help names variables the load never reads. Without `HelpFromConfig`, Kong reads the fields' `env` tags itself (see [rules for the config struct](#rules-for-the-config-struct)). `WithOverridesFromStruct` copies the typed values when it is called, so a reloader built from it keeps the command line it started with.

When the CLI exposes only a few settings under names of its own, keep the structs apart and pass `WithOverrides` the flag name → key mapping, as `ExampleWithOverrides` does; the load fails when a mapping names a flag the CLI does not have.

## Documenting the settings

`inspect.PrintUsage` lists every setting with its variables, type and default, and in Markdown its bounds; `UsageFlags` adds the flag that sets each one, from the parser Kong built, so a README table or a `usage` command shows every way to set a key. With the `AppConfig` and `ServeCmd` of `example_test.go`:

```go
var cli struct {
	Serve ServeCmd `cmd:""`
}
parser, err := kong.New(&cli)
if err != nil {
	fmt.Println(err)
	return
}
flags, err := kongprovider.UsageFlags(parser, &cli.Serve.AppConfig)
if err != nil {
	fmt.Println(err)
	return
}
err = inspect.PrintUsage[AppConfig]("APP", inspect.WithFormat(inspect.FormatMarkdown), flags)
if err != nil {
	fmt.Println(err)
}
```

```txt
| Key | Environment | Flag | Type | Default | Bounds | Description |
| --- | --- | --- | --- | --- | --- | --- |
| port | APP_PORT | -p, --port | int | 8080 | value &gt;= 1, value &lt;= 65535 | HTTP listen port |
| metrics | APP_METRICS | --[no-]metrics | bool | true |  | Serve /metrics |
```

That is `ExampleUsageFlags`, whose output the tests check. Flags are matched to keys by the field each writes, as `WithOverridesFromStruct` matches them, and named as Kong's help names them: the short name, the long one, and a negatable boolean's negation (`--[no-]metrics`, or `--verbose/quiet` for `negatable:"quiet"`). A field tagged `kong:"-"`, one whose flag is hidden, and the rows of map entries and list elements have an empty cell. A key several flags set, as when two commands hold one config, lists each of them, separated by a comma and a space (`--mode, --other-mode`): a command's own flags, then those of its subcommands, each in the order the CLI struct declares them. Flags that read the same, such as the `--name` of two commands, are listed once. `cfg` must point into the struct passed to `kong.New`, and `T` is the config `PrintUsage` describes.

## Rules for the config struct

- **Put the config in the command that uses it.** `Load` runs for a command whose path holds one of the config's flags. A config embedded in the CLI root is on every path, so every command — `template` and `usage` included — would load and validate it.
- **Flag names come from Go field names.** Kong names a flag after its field in kebab case, under the `prefix` of each embedding field and as a `name` tag says; the `config` key plays no part. A field `Addr` tagged `config:"listen_addr"` is `--addr`, and `DB DBConfig \`embed:"" prefix:"db-"\`` makes `--db-host` of `DB.Host`. The help names the key each flag sets.
- **Kong reads some of its tags.** `default` gives Kong the value it shows, and `sep` splits a list flag; `short`, `negatable`, `name`, `aliases`, `placeholder`, `embed` and `prefix` shape the flag, and an `enum` is checked by Kong against the loaded value. `config`, `desc`, `validate`, `sensitive` and `secret` are this package's and the config package's.
- **`desc` is shown as written.** Help built from a `desc` or a default shows them literally, `$` included, as `inspect.PrintUsage` does. A `help` tag of your own is Kong's text, and Kong interpolates its `${…}` variables.
- **Separators differ.** Kong uses one rune and recognizes backslash-escaped separators; config splits literally on the whole separator string. Use one rune (or `none`) and no escaped separators when sharing textual defaults or environment values. Typed flags are already decoded by Kong and are forwarded as lists, their string elements kept as config keeps those of a list split from a string (`config.ListElements`): trimmed, the empty ones dropped, so `--hosts "a, b,"` sets the list `APP_HOSTS="a, b,"` does. A flag with `sep:"none"` is forwarded as Kong parsed it.
- **No Kong `required`.** Kong checks it against the command line alone, so a Kong `required` could not be satisfied by a file, the environment or a secret; use `validate:"required"`, which runs after every source.
- **`env` belongs to the config package.** It reads a field's `env` variables in its environment layer, below the prefixed variable, and reports a value that does not decode without quoting it. `Load`, `LoadReloader`, `HelpFromConfig`, `Commands` and `DescribeFlags` clear the tag from Kong's view of each config flag and name the variables in the help instead, so Kong does not parse them as flag defaults — where a variable meant for something else, such as a Kubernetes service link (`REDIS_PORT=tcp://…`), would fail the command line before the config loads, quoting its value. Wired any other way, Kong reads them.
- **Fields with no flag.** Tag maps, slices of structs, interfaces and secrets `kong:"-"`: maps use Kong's separate `mapsep` syntax, and other composite values may need custom mappers. A secret on the command line ends up in shell history and the process list. Nested structs become flag groups with `embed:"" prefix:"<section>-"`.
- **Exported types.** Kong walks exported embedded fields for `Validate` methods; a section of an unexported type embedded under its type name is skipped.

## Limitations

- **A typed flag pins its key for the life of a reloading process.** Reloads keep the startup command line; set a key meant to change live in a file or provider.
- **Kong's `required` cannot be met by a file or the environment.** Use `validate:"required"`.
- **Composite fields have no flag of their own.** Maps, slices of structs, interfaces and secrets are `kong:"-"` and come from files, the environment or a secret store.
- **`Commands` claims siblings' variables, not their file keys.** Give each command its own file, or claim the keys with `config.WithKeysOf` (see [Commands with their own config](examples/commands/README.md)).
- **Kong's parsed-value layout.** Replacing parsed values relies on how the Kong version in `go.mod` stores them; a Kong release that stores them differently is not supported until this module supports it.
- **One flag name, one key under `WithOverrides`.** `WithOverrides` and `New` map flags to keys by name, so a flag name that means different keys in two commands (`serve --port`, `admin --port`) needs the mapping built for the selected command, as `ExampleWithOverrides_perCommand` builds it below. `Load`, `Commands` and `WithOverridesFromStruct` match flags by the field each writes, so two commands' flags of one name never collide there.

```go
mapping := map[string]string{"port": "server.port"}
command := kctx.Command()
if command == "admin" {
	mapping = map[string]string{"port": "admin.port"}
}
cfg, err := config.Load[ListenConfig](context.Background(), kongprovider.WithOverrides(kctx, mapping))
```

## How it works

Kong parses in this order: `BeforeReset` hooks, `Reset` (defaults), `BeforeResolve`, `Resolve` (Kong's resolvers), `BeforeApply`, `Apply` (parsed values into the struct), `Validate` (the `Validate() error` method of every command on the path, and of every exported embedded field of each, recursively, and the validators of the flags and positional values on the path), then `AfterApply`. Kong has no hook between `Apply` and `Validate`, so `Load` loads in a `BeforeApply` hook, after the `BeforeApply` methods of the commands and arguments on the path. When the hook runs:

1. It checks that a node on the parsed path — the application, a command, an argument — holds a flag that writes into the config. If none does, it does nothing: a sibling command's config is neither loaded nor validated. `--help` and `--version` exit in `BeforeReset`, before any load.
2. It applies what Kong parsed, as Kong's `Apply` will again, so the options function reads the CLI's own flags and arguments (`cli.Config`) and the typed flags are where `WithOverridesFromStruct` reads them.
3. It calls the options function (with `Commands`, its own and then the binding's), adds `config.WithEnvPrefixes` with the prefixes (an instance's first) and `WithOverridesFromStruct`, and runs `config.Load` (or `reload.New`). Under `Commands` it also adds a `config.WithVariablesOf` claim for every other declared config and for the binding's other declared instances. A failure fails Parse with that error.
4. It writes the loaded config into the struct, keeping the sections Kong allocated for embedded pointers (`DB *DBConfig \`embed:""\``) so the flags still write into it; a section the load left nil is set nil.
5. It replaces the parsed values of the config's flags on the path — typed and resolved — with the loaded values, so Kong's `Apply` writes the loaded config and its validators see it. A `WithPostLoad` hook that normalizes a typed value is therefore what Kong validates too.
6. It binds the config (`Load`) or the reloader (`LoadReloader`) for `Run`.

`Commands` runs the same steps for every config the CLI declares, from one hook. Its walk of Kong's model after build finds each type that holds a `Bound` or implements `Configured`, describes its flags and checks that some flag writes into its config; a method that binds a field of a value receiver, and so of a copy, fails there.

The flags that write into a config are found once, when Kong builds the parser. Every flag of the CLI is indexed by the address it writes (`config.IndexTargets`), each config is matched against that index (`config.MatchTargets`), and a parse reads the result. A start therefore costs time and memory in proportion to the CLI's flags, and a parse runs the steps above only for the configs a node on its path writes into. `Commands` and `CommandConfigs` build one index for every config of the CLI; `Load`, `LoadReloader`, `HelpFromConfig`, `DescribeFlags`, `UsageFlags` and `WithOverridesFromStruct` build one for the config they take, so a CLI with many configs wires them with `Commands`.

`config.Load` already runs the config's tag rules and [the `Validate` methods](../docs/schema.md#validation) of the config and its sections, and a rule they refuse fails Parse as a load error. Kong then runs those methods of the config and its embedded sections again, on the same value.

Kong records every flag it parses from argv as an element of `kong.Context.Path`, under the flag's canonical name whatever spelling was typed — long, short, alias, `--flag=value`, or negated `--no-flag` — with the value already applied. Values supplied by Kong resolvers are marked `Resolved`, defaults never appear, and tokens after `--` are positional. Only the unresolved elements are forwarded. `Flag.Set` is not used: Kong sets it for applied defaults too. Flags map to keys by the field each flag writes, matched by address in one traversal with `config.MatchFields`, so a flag's name, prefix or alias does not need to match a key, a sibling command's flag with the same name cannot set the key, and the CLI's own flags such as `--config` are not forwarded. Mapped values unflatten into the key tree, so a flag for `db.host` overrides that nested key. The provider is a `config.OriginProvider`: in a snapshot with provenance (`config.LoadSnapshot`, a reloader `WithProvenance`), each value it set is attributed to its flag by canonical name — `flag --db-host`, however it was typed — rather than to "override provider 0", and a shadowed input it keeps (`Snapshot.Shadowed`, `reload.Result.Shadowed`) is kept `by` that flag.

The help comes from the config struct. Every flag that sets a key takes the field's `desc` when it has no help of its own, and its help gains the key and the environment variables that set the same value, in the order the load reads them: with `envPrefixes` `["APP_WORKER", "APP"]`, `--db-host` reads `(config: db.host; env: APP_WORKER_DB_HOST, APP_DB_HOST)`. A flag's default is the key's effective one, as `inspect.Usage` shows it: its `default` tag, or what a `config.Defaulter`'s `SetDefaults` sets at that path. Kong prints a tag's default itself; the help adds the default for a flag Kong shows none for, and replaces Kong's placeholder where `SetDefaults` sets another default than the tag. A sensitive default, or one that could hold a sensitive value, is kept out of the help and Kong's placeholder, which shows `VALUE` instead.

Every operation validates the complete config field catalog, including fields with no matching CLI flag. Conflicting keys, such as `config:"port"` and `config:"PORT"` on different fields, return an error matching `config.ErrSchema`. `Load`, `LoadReloader` and `HelpFromConfig` report it when Kong builds the parser; `WithOverridesFromStruct` retains it in the returned option and reports it during config loading. Ambiguous field addresses are reported with `config.ErrKey` rather than choosing a key.

## Configuration

The module reads no environment variables or files of its own; the config package's options decide every source. The options take:

| Parameter | Type | Default | Description |
|---|---|---|---|
| `ctx` | `context.Context` | required | Bounds the load during Parse (the initial load, for `LoadReloader`). Reloads use the context given to `Run` or `Reload`. |
| `cfg` | `*T` | required | The config struct inside the parsed CLI struct: embedded, named, or the CLI struct itself. `nil`, or a struct no flag writes into, fails `kong.New`. |
| `envPrefixes` | `[]string` | none: the environment is not read | The prefixes `config.WithEnvPrefixes` takes, most specific first. They are the load's whole environment layer — a `config.WithEnvPrefix(es)` among `opts` is overridden — and the variables the help names. |
| `opts` | `func(*kong.Context) ([]config.Option, error)` | `nil`: no further options | Called once per Parse that loads, after the command line is applied: files, providers, secrets, validators, hooks, logger. Its error fails Parse. Do not include `WithOverridesFromStruct` or a second environment option. |
| `reloadOpts` | `...reload.Option` | none | `LoadReloader` and `BindReloader`: the file watch, poll interval, signals, appliers and callbacks. |
| `opts` of `Commands` | `func(*kong.Context) ([]config.Option, error)` | `nil`: no further options | As `Load`'s, for every command `Commands` loads, before the command's own. |
| `WithConfigOptions(opts)` | `BindOption` | none | One command's own options, after those of `Commands`. An environment option among them is overridden by the binding's prefixes. The last one given to a binding wins. |
| `WithInstance(name, instances)` | `BindOption` | none: no instance | `name` returns the parse's instance, `""` for none; `instances` the declared names, each letters, digits, `-` and `_`. Needs a prefix; the instance's is the first prefix and its name upper-cased, `-` as `_`. |

## API

Loading during Parse:

- `Load(ctx, cfg *T, envPrefixes, opts) kong.Option` — help for `cfg`'s flags; when the selected command path holds one, loads `T` during Parse, before Kong validates, writes it into `*cfg` and binds `cfg` for `Run`.
- `LoadReloader(ctx, cfg *T, envPrefixes, opts, reloadOpts...) kong.Option` — the same with a `reload.Reloader[T]`: `*cfg` gets a copy of its first snapshot, and the reloader is bound for `Run`. `opts` must include `config.WithLogger`. It never arms, runs or stops the reloader.

Commands:

- `Commands(ctx, opts) kong.Option` — wires the config of every type of the CLI that declares one, by a `Bound` or by implementing `Configured`, loads the selected command's as `Load` or `LoadReloader` would, and claims every other declared config's variables in its load (see [Commands with their own config](examples/commands/README.md)).
- `Bound[T]` — embedded in a command, branching argument or CLI struct, declares its config, `Config`, read under the prefixes of its `envprefixes` tag.
- `Configured` — `ConfigBinding() Binding`, the method a type declares its config with instead when it reloads or takes options, on a pointer receiver.
- `Binding` — a command's declared config, made by `Bind` or `BindReloader`.
- `Bind(cfg *T, envPrefixes, opts...) Binding`, `BindReloader(cfg *T, envPrefixes, reloadOpts, opts...) Binding` — a command's config, loaded as by `Load` or `LoadReloader`.
- `BindOption` — `WithConfigOptions` and `WithInstance`, the options of `Bind` and `BindReloader`.
- `CommandConfigs(k *kong.Kong) ([]CommandConfig, error)` — the declared configs in help order.
- `CommandConfig` — one declared config: `Command`, its command's path (`""` for the application), `EnvPrefixes`, and `PrintUsage(opts...)`, which renders it as `inspect.PrintUsage` does with its Flag column.

Wiring by hand and documentation:

- `HelpFromConfig(cfg *T, envPrefixes...) kong.Option` — help for every flag that writes a field of `cfg`: its `desc`, key, environment variables in precedence order and printable default.
- `DescribeFlags(k *kong.Kong, cfg *T, envPrefixes...) error` — `HelpFromConfig`'s work on a built parser, for a `kong.PostBuild` walk of Kong's model.
- `WithOverridesFromStruct(kctx, cfg *T) config.Option` — every typed flag that writes a field of `cfg`, a config struct inside the parsed CLI struct, as an override at that field's key.
- `WithOverrides(kctx, mapping) config.Option` — the same with an explicit flag name → key mapping; the load fails when a mapping names a flag the CLI does not have.
- `New(kctx, mapping) config.OriginProvider` — the provider itself, for `config.WithOverrideProvider(p, nil)`; its origins name each value's flag.
- `UsageFlags(k *kong.Kong, cfg *T) (inspect.PrintOption, error)` — a Flag column for `inspect.PrintUsage`'s table and Markdown: each key's flags as Kong's help names them, empty for a key no visible flag sets (see [Documenting the settings](#documenting-the-settings)).

A `Run` method or `kctx.Call` function takes the bound value as a parameter: `Run(cfg *AppConfig) error` after `Load`, `Run(r *reload.Reloader[AppConfig]) error` after `LoadReloader`. Each command's config is bound only when that command loads it, so commands that embed the same config type each receive their own.

## Operations

| Symptom | Check | Then |
|---|---|---|
| `app: error: <config error>`, exit 1 | The config package's message: it names the key and the rule (`db.password(required)`), the file and line, or the source. | Fix the source it names. The load's categories survive Kong's wrapping: `errors.Is(err, config.ErrValidation)` holds on `parser.Parse`'s error. |
| `app: error: <command>: <message>`, exit 80 | A `Validate` method only Kong calls — the command's own — or a Kong rule (`enum`, `xor`, missing argument) refused the command line. | Kong prints usage with it under `kong.UsageOnError()`. Move a rule about the config to the config struct to report it as a load error. |
| `keys no field of main.<Config> decodes: …` under `Commands` | Is the key another command's, in a file every command loads? | Give each command its own file with `WithConfigOptions`, or claim the siblings' keys with `config.WithKeysOf`. |
| A flag has no effect | `app <command> --help` lists it under that command? Is the field `kong:"-"`? | Flags belong to the command that embeds the config. |
| A file edit does not take effect after a reload | The reload's warning `config input changed beneath a higher-precedence source; the change does not take effect`, or `reload.Result.Shadowed`: `by` names the flag or variable that kept the key. | Both outrank the file; a typed flag pins the key for the life of the process. Remove it from the command line or the environment. |
| `kongprovider: Kong's parsed value of --x cannot be replaced` | The Kong version in the build. | This module is tested with the Kong version its `go.mod` requires; a Kong release that stores parsed values differently is not supported until this module supports it. |
| `no flag of the CLI … writes a field of the supplied config` | `cfg` points into the struct passed to `kong.New`, not a copy. | Pass `&cli.Serve.AppConfig`, the address inside the parsed CLI. |
| `no flag of command … writes a field of the config it declares` | The command's `ConfigBinding` receiver, and what it binds. | Declare it on a pointer receiver and bind a field of that receiver: `Bind(&c.Config, …)`. |
| `no type of the CLI … declares a config` | `Commands` was passed, but no command embeds a `Bound` or has a `ConfigBinding` method. | Add one to each command that loads a config, or drop `Commands`. |
| `command … embeds the field … with no envprefixes tag` | The tag on the command's `Bound`. | List the prefixes, `envprefixes:"APP_WORKER,APP"`, or give it an empty tag to read no variable. |
| `command … declares its config twice`, `declares two configs` | The command's `Bound` fields and `ConfigBinding` method, those of the structs it embeds included. | Keep one: a command binds one config. |
| `instance "…" is not declared; the instances are …` | The instance the command line names, and the list `WithInstance`'s `instances` returns. | Correct the name, or add the instance to the declared list. |
| Building this module fails with `undefined: config.ReloadOption` or another `config` name, or with `not enough arguments in call to reload.New` or another mismatch there | The versions of `config` and `config/kongprovider` in your `go.mod`. | `config` v0.18.0 takes `config/kongprovider` v0.9.0 or v0.10.0, and `config` v0.19.0 or later takes v0.10.0 or later. Upgrade both together. |
| A sibling's variable is reported as unknown | Is the sibling wired by `Commands`, and do its prefixes match what the deployment sets? | A config wired by `Load` instead is not claimed; move it to `Commands`, or claim it with `config.WithVariablesOf` in the options. |

The module logs nothing and exports no metrics. Pass the program's own logger as `config.WithLogger` among `opts`: loads log to it, and a reloading command's reload events do too. `Load` works without one; `LoadReloader` and `BindReloader` require it, and Parse fails with `config.ErrOption` when it is missing, since a reload that fails in the background has nowhere else to say so. For silence, pass `slog.New(slog.DiscardHandler)`.

## Security

Typed values never appear in errors from this package, and sensitive defaults stay out of the help and Kong's placeholders. Secrets belong in files, the environment or a secret store (`secret` tags), never on the command line, where they reach shell history and the process list: mark them `kong:"-"`. After Parse, `*cfg` holds resolved secrets like any loaded config; print it with `inspect.PrintRedacted`.

## Build and test

From the repository root:

- `make test-config` runs this module's race tests with the config module's.
- `make lint` runs gofmt, `go fix -diff`, vet, staticcheck, golangci-lint and actionlint.
- `make kongprovider-release-check` builds and tests this module outside the workspace at the versions its `go.mod` requires; `make release-check` does so for every module.

In this directory, `go test -race ./...` runs the tests. The README's four programs are compiled as [`examples/minimal`](examples/minimal/main.go), [`examples/cli`](examples/cli/main.go), [`examples/reload`](examples/reload/main.go) and [`examples/commands`](examples/commands/main.go), and a test fails when any block drifts from its file. The examples on [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/config/kongprovider#pkg-examples) run as tests with their output checked.

## Dependencies

[Kong](https://github.com/alecthomas/kong) and the [config](../README.md) module; versions are in [go.mod](go.mod). No external service is required.

## Code map

| File | Responsibility |
|---|---|
| `load.go` | `Load`, `LoadReloader` and the binding both they and `Commands` wire: the Parse hook, command selection, the load's options, the write into the CLI's struct |
| `bound.go` | `Bound`, and which config a command declares: the walk of what Kong embeds in it |
| `commands.go` | `Commands`, `Configured`, `Bind`, `BindReloader` and their options: the walk of Kong's model, the configs a parse selects, instances, the claims on other configs' variables, `CommandConfigs` |
| `kongprovider.go` | The typed-flag provider (`New`, `WithOverrides`, `WithOverridesFromStruct`), `HelpFromConfig`, flag → field matching and list-flag elements. Flag values and the startup config are copied with the config module's own deep copy, so both modules follow one copy contract |
| `usage.go` | `UsageFlags`: the Flag column of `inspect.PrintUsage` |
| `examples/minimal`, `examples/cli`, `examples/reload`, `examples/commands` | The README's four programs |

## License

[MIT](LICENSE)
