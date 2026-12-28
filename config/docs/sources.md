# Sources and precedence

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

A load merges its sources in this order, and for each key the highest one that sets it wins:

| | Option | Use |
|---|---|---|
| 1 | `WithOverrideProvider(p, parser)` | Operator overrides, such as CLI flags through [kongprovider](../kongprovider). |
| 2 | `WithEnvPrefix(prefix)`, `WithEnvPrefixes(prefixes...)` | `PREFIX_*` environment variables, under one prefix or several. |
| 3 | `WithFile`, `WithRequiredFile` | Config files, merged in order, each parsed by its name's suffix: YAML or JSON built in, any koanf parser through `WithFileParser`. |
| 4 | `WithBaseProvider(p, parser)` | A shared or remote base the files refine. |
| 5 | `WithDefaults(map)` | Programmatic defaults keyed by dotted path. |
| 6 | `SetDefaults()` ([`Defaulter`](schema.md#defaults-in-code)) | Defaults set in code where a tag cannot say them: per program, per path. |
| 7 | `default` tags | Always. |

Each layer merges key by key over the ones beneath it:

```go
cfg, err := config.Load[AppConfig](context.Background(),
	config.WithDefaults(map[string]any{"log_level": "warn"}),
	config.WithFile(file),
	config.WithEnvPrefix("APP"),
	config.WithEnviron(func() []string {
		environ := []string{"APP_REPLICAS=5", "APP_TAGS=web,api,grpc"}
		return environ
	}),
	config.WithOverrideProvider(overrides{"debug": true}, nil),
)
```

```txt
region=us-east-1 log_level=warn replicas=5 tags=[web api grpc] debug=true
```

Each file takes the parser registered for the longest suffix of its name, ignoring case: `.yaml` and `.yml` are YAML, `.json` is JSON, and any other file is YAML. `WithFileParser(".toml", toml.Parser())` adds a format, so `config.yaml`, `overrides.json` and `local.toml` load together; `WithFileParser("", p)` changes the parser for every file no other suffix matches. JSON is strict: one object per file, integers within int64/uint64 kept exact (larger integer literals fail), a key set twice in one object an error.

A YAML config file is one document. A leading `---`, a trailing `...` and comments around them are part of it; anything after a second `---`, or after `...`, fails the load with `ErrFileParse` at its line, even an empty document, rather than being dropped. To layer settings, give each document its own file and list them in `WithFiles`. An empty file, or one of comments alone, sets nothing, and neither does [a key with nothing after it](#empty-yaml-values). A top-level key that begins with `x-` can hold an anchor other keys refer to ([top-level `x-` keys](schema.md#top-level-x--keys)). A koanf parser registered for `.yaml` decides this for itself.

A file with no parser for its suffix loads when it is YAML. When it does not parse, the error says why YAML was tried: `c.toml does not parse at line 1 (…); it was read as YAML: no parser is registered for .toml (see WithFileParser)`. Once a parser is registered for `""`, the error leaves that out.

To parse every file with one parser, register it for `""` and remove the built-in suffix registrations with `WithFileParser(".yaml", nil)`, `WithFileParser(".yml", nil)` and `WithFileParser(".json", nil)`. Setting only `""` leaves those registrations in force.

An optional file may be absent, but one that exists and cannot be read or parsed fails the load. Under a reloader, a file that loaded once stays required, so deleting it fails the reload rather than silently reverting its keys.

Keys match fields in any letter case, as decoding does, and each source's keys are respelled as the fields are before the merge — so precedence holds whatever case a source used. A source that spells one field two ways (`port` and `Port`) fails the load.

## File size and pipes

A load reads at most 16 MiB of one config file (`DefaultMaxFileBytes`). A file that holds more fails with `ErrFileRead` before any of it is parsed: `config file read: app.yaml holds more than 16777216 bytes, the most a load reads of one config file (see WithMaxFileBytes)`. `WithMaxFileBytes(n)` raises the bound; it cannot be removed, and an `n` below one fails the load with `ErrOption`.

A config path need not be a regular file: `--config <(decrypt app.yaml.enc)` hands the program a pipe. A path that is not a regular file is read as its writer delivers it, and a load waits for a writer that has not started:

- **The load's context bounds the wait.** A load whose context ends first fails as any load stopped by its context does, with `loading config abandoned: …` and not `ErrFileRead`. Give a load from a pipe a deadline.
- **The next load takes the read over.** A load that stops waiting does not end its read. The next load through the same option, as a `Loader`'s and a reloader's loads are, waits for that read or takes what it has already returned, so a retry loads the whole file whenever the writer delivers it.
- **One read is out at a time.** It is a goroutine, with an OS thread while it waits for the pipe to open and a descriptor once it has, and holds what it read, within the size bound, until a load takes it. It ends when a writer has opened the pipe and closed it, and can outlive the load and a reloader's `Stop`. Removing a pipe no writer has opened leaves its read waiting for good.
- **Loads through separate options compete.** Two `Load` calls that each build their own `WithFile` read the pipe separately. When they overlap, each can get part of the file, which can load as if it were whole, or none, which fails. Load a pipe through one `Loader`, and when a reloader follows that load, [start it from the load](reloading.md#starting-from-a-load-already-made) with `reload.NewFrom`: `reload.New` loads again.
- **A pipe is read once for each load and never watched.** Its bytes are gone once read, so a load keeps no digest of it (`Loaded.FileDigest` reports none) and a reloader's file watch does not open it or report it changed.
- **A pipe that yields nothing fails the load.** It is not an empty file: the command that writes it failed, or an earlier load read it. The error is `ErrFileRead`, for `WithFile` and `WithRequiredFile` alike: `config file read: /dev/fd/63 is a pipe that yielded nothing: its writer failed, or an earlier load read it`. A pipe that delivers only blank lines or comments sets nothing, as such a file does, and so does `/dev/null`.
- **A reload keeps what a spent pipe held.** The shell runs the command of `--config <(cmd)` once, so the file it wrote stays as it was at startup, as the process environment does, while the other sources reload. To change it, restart the program, or give it a file or a named pipe: a named pipe's next file is loaded by the next reload. The first reload that keeps the file logs `config file pipe yielded nothing; keeping what it held` through `WithLogger`, once for each file a pipe delivers. For this a `Loaded` keeps the bytes it read from a pipe, within the size bound; the config it holds is otherwise all it keeps of a file.

## Empty YAML values

In a YAML file, a key with nothing after it sets nothing, at any depth, so commenting out the last line of a section leaves the section's defaults in force:

```yaml
port:          # not set: the default, or a lower source's value, stays
db:            # not set: every key beneath it is commented out
  # host: db.example.com
cache: null    # set: the zero value, with nothing beneath it
```

- **Empty is not written.** `port:`, and an alias of an anchor with nothing after it, are in no provenance, shadowed-input or unknown-key report. A key the file sets twice is still an error when one of the two is empty.
- **A written null clears.** `null`, `~` and `!!null` set the zero value and drop what the lower sources set beneath the key. `""` is empty text and `{}` an empty section, which keeps its defaults.
- **In a map**, an entry with nothing after its key does not exist. `{}` makes one that takes its [element's defaults](schema.md).
- **In a list**, `-` with nothing after it is a null element, since dropping it would renumber the ones after it.

The same holds for a provider's YAML read with `YAMLParser()`. JSON has no empty value. A koanf parser returns its own map, and a null in it clears.

## Shadowed inputs

A key that two sources set takes the higher one's value, so the lower one's input is *shadowed*: it cannot take effect while the higher source sets the key. Maps merge key by key, so `APP_DB_HOST` shadows a file's `db.host` and leaves the rest of its `db` in force; any other value — a scalar, a list, a written `null` — replaces everything the lower source set beneath its key.

| Where | What it lists |
|---|---|
| `Snapshot.Shadowed`, from `LoadSnapshot` and every `reload.New` load | Every shadowed input of the load: the key, the `Source` that set it and the source kept instead (`By`). |
| `reload.Result.Shadowed`, and one warning in the log per entry | The inputs that changed since the previous generation — set, edited or removed — while a higher source holds their key: edits a reload read and could not apply. |
| `WithShadowedInputs(fn)` | Called with every shadowed input at each load and reload that has any; a nil return accepts them, an error fails the load with `ErrValidation`. Return the `*ShadowedInputsError` it gets to require one source per key. |

```txt
log_level (file /etc/app/config.yaml, kept by environment APP_LOG_LEVEL)
```

Overriding a file from the environment or a flag is a legitimate pattern, so shadowed inputs never fail a load without a handler; a load that looks for them logs them at debug level. Two layerings are designed overrides and are never listed: defaults (`default` tags, `SetDefaults`, `WithDefaults`) beneath any source, and the precedence inside the environment layer — a narrower `WithEnvPrefixes` prefix over a broader one, a prefixed name over an `env` tag's — which is one source. Entries name keys and sources, never values; inside a sensitive map, list or interface the key stops at the container and an environment variable is named by its prefix alone. Input no field reads is reported by [`WithUnknownKeys`](schema.md) instead.

A reload reads every source again, but the process environment, typed CLI flags and a file given as [`--config <(cmd)`](#file-size-and-pipes) stay what they were at startup, so an edit beneath one is read and has no effect: [a key meant to change live](reloading.md#file-watching-and-kubernetes) covers finding and removing what pins it. A plain `Load` looks for shadowed inputs only for a `WithShadowedInputs` handler; `reload.NewFunc` has no view of its loader's sources and reports none.

## Any koanf provider

A provider loads at either provider layer: pass a nil parser when it returns keys and a parser when it returns a document: `YAMLParser()` for YAML, which reads it as a `.yaml` file is read, or any koanf parser. Every reload reads it again through the same pipeline. A provider that implements `ContextProvider` is read with the load's context, so a slow remote read stops when the load is cancelled. A provider's own `Read` takes no context: a load whose context ends stops waiting for it and leaves it running, and until it returns a load through the same option fails at once, with an error matching `context.DeadlineExceeded`, and does not call the provider again. A load whose context has ended starts no further stage — no provider, environment read, decode, report callback, secret populator, post-load hook or validation — and returns an error wrapping `ctx.Err()` and its `context.Cause`; a stage already running observes the context itself.

A read that panics fails the load as one that returns an error does, and a reloader keeps the config it has: a provider, an entries function, `WithEnviron`'s and `reload.NewFunc`'s function fail it with `ErrSource`, the secret populator with `ErrSecretProvider`, and a parser with its source's error and a `*ParseError`. The error says `panicked` and not what the code panicked with, which can quote a credential; `config source panicked` logs the stack, which locates it. A panic in your code that reads no source — a decode hook, a `SetDefaults`, a post-load hook, a `Validate` method, a report handler — passes through a first load and is [recovered by a reload](reloading.md#panics).

| Source | Module | Reload on |
|---|---|---|
| Kubernetes ConfigMap / Secret volume, a key per file | `github.com/knadh/koanf/providers/k8smount` | the file watch, with the mount path in `reload.WithWatchedFiles` |
| AWS S3 object | `github.com/knadh/koanf/providers/s3` | a poll |
| AWS AppConfig | `github.com/knadh/koanf/providers/appconfig/v2` | its `Watch`, or a poll |
| AWS SSM Parameter Store | `github.com/knadh/koanf/providers/parameterstore/v2` | a poll |
| HashiCorp Vault KV v2 | `config.NewMapProvider` over `github.com/hashicorp/vault/api`, as in the [cookbook](../examples/cookbook/vault/README.md) | a poll |
| Azure Key Vault | `github.com/knadh/koanf/providers/azkeyvault` | a poll |
| Google Cloud Secret Manager | `github.com/knadh/koanf/providers/gcpsecretmanager` | a poll |
| Consul KV, etcd, NATS KV | `…/providers/consul/v2`, `…/etcd/v2`, `…/nats` | its `Watch` |
| A database, an API, any function | `config.NewMapProvider` | a poll, or `SourceChanged` |
| Stored entries keyed as `CanonicalKey` spells them | `config.WithBaseEntries`, `config.WithOverrideEntries` | a poll, or `SourceChanged` |

Bridging a provider's watch to a reloader is one call — `p.Watch(func(_ any, err error) { if err == nil { reloader.SourceChanged() } })` — and bursts coalesce into one reload.

`NewMapProvider(read, ".")` turns a function into a provider read on every load; with `"."` its keys are dotted paths, with `""` the map is already nested. What `read` returns is copied. `WithBaseEntries(read)` and `WithOverrideEntries(read)` read entries keyed in this package's own key grammar instead — see [stored entries](stored-settings.md#stored-entries).

A provider that returns keys, `WithDefaults` and `SetDefaults` may hold typed Go values as well as the text a file or variable sets. A typed `netip.Addr`, `time.Time`, `*url.URL` or `*time.Location` loads whole, alone or in a section, list, array or map, and a field of interface type receives the value itself. The load copies what it merges, so a provider may return the same map on every read. The copy shares what a value keeps behind unexported fields, as a `*big.Int` keeps its digits: replace such a value in a loaded config instead of changing it in place, which would change later loads too. A section that has keys merges by them: its exported fields load, and unexported state beside them does not. A struct set for a field of a different struct type that reads text, such as a `netip.Prefix` for a type embedding one, gets there through its `MarshalText`; an error from that fails the load with `ErrValidation`, naming the key. From a provider or `WithDefaults`, a typed map or section still replaces what the layers beneath it set, and a nil list stays nil. A higher source that sets keys beneath it then sets one key of it as it sets one key of a nested map: a file's `addresses: {first: {port: 9}}` over a default `map[string]Server` changes that one port, and every other entry and field keeps its value. So does an environment variable naming a key beneath it (`APP_ADDRESSES_FIRST_PORT`), an override provider's `map[string]any`, a stored entry, a flag that sets one field of a section, and a key edit. A typed value replaces it whole instead, as it replaces any layer beneath it — a higher provider's typed map or section, a flag that sets a whole map ([kongprovider](../kongprovider) hands on Kong's typed map) — and so does a variable that sets the whole map (`APP_LABELS=team=core`). A `json.Number`, which a JSON decoder with `UseNumber` returns so large integers keep every digit, decodes as the number it holds wherever a number or a bool belongs, so it loads or is refused [as a file's number is](schema.md#decoding-and-unknown-keys), and as its text into anything else.

A higher source can add entries to such a map and change them, but not remove one: an entry it sets to `null` keeps its key, holding the element's zero value, and one it leaves empty changes nothing. To let a higher source narrow a default, such as an allow-list `map[string]bool{"*": true}`, give the default as a list, which a higher source replaces whole; have the program treat an entry's zero value (`"*": false`) as absent; or set the map to `null` in one source and to the narrowed map in a source above it. Only a map keyed by `string` or by a predeclared integer type merges this way. A map keyed by a named type — `slog.Level`, `time.Duration`, or a string or integer type of your own — is the exception: a decode hook of yours can read such a key its own way, which no text written for it would survive, so it keeps its own keys, and a higher source replaces it whole. Its entries are named, and keys beneath them reached, by their keys' text all the same (see [map entries](schema.md#map-entries)). A map `SetDefaults` sets follows the [code defaults](schema.md#defaults-in-code) rules instead: one keyed by a named string type that only adds to its tag's entries merges entry by entry.

A provider whose `Read` returns a copy made with koanf's `maps.Copy` has lost a value such as a `netip.Addr` before the load reads it: that copy keeps a struct only by its exported fields, unless it knows the type, as it knows `time.Time`. `confmap.Provider` makes it when it is built. Return the map as built, or use `NewMapProvider`, which copies without the loss.

## Environment variables

With `WithEnvPrefix("APP")`, a key's variable is the prefix as written, `_`, then the key's path upper-cased with `.` becoming `_`. Names are matched exactly, case included, against the key tree rather than split, so underscores inside keys survive:

| Variable | Key |
|---|---|
| `APP_DB_MAX_CONNS` | `db.max_conns` |
| `APP_LABELS_TEAM_NAME` (`map[string]string`) | `labels["team_name"]` |
| `APP_FEATURES_AUDIT_LOGS_MAX_PAGE_SIZE` (`map[string]Limits`) | `features["audit_logs"].max_page_size` |
| `APP_TAGS=web,api` (`[]string`) | `tags` = `[web api]` |
| `APP_LABELS=team=core,tier=1` (`map[string]string`) | `labels`, the whole map |

A map key read from a variable's name is lower-cased, since the name is upper-case: set a key with capitals in it from a file or a provider.

An empty variable is not set, whatever the type of the field it names. `APP_PORT=`, which is also what `APP_PORT: ${PORT}` in a compose file gives when `PORT` is unset, leaves `port` at its default or a file's value. The variable is absent from everything else too: provenance, shadowed inputs, ambiguity checks and unknown-variable reports. A load names the ones it skipped at debug level (`environment variables are empty and set nothing`). To make a string or a list with a default empty, set it in a file (`name: ""`, `tags: []`).

A value is text, read by its field's type: `APP_PORT=0080` is 80, and `APP_MODE=644` is mode `0644` for an `fs.FileMode`. See [numbers as text](schema.md#numbers-as-text).

An `env` tag adds variables a key reads as written, without the prefix, for names a platform or another tool sets: `Port int config:"port" env:"PORT"` reads `APP_PORT`, then `PORT`. Every prefixed variable wins, then the first set in the tag's list. Tagged variables are read only when `WithEnvPrefix` turns the environment on; a tag on a section, on a field of a list element or map entry, or naming a variable another field names fails with `ErrSchema`.

Setting a whole map and an entry beneath it in the same environment layer fails with `ErrValidation`, naming both variables; choose one form.

A field tagged `format:"json"` takes its whole value from one variable, as JSON — a list of structs, a map of structs, a section:

```go
type Route struct {
	Path    string        `config:"path"`
	Timeout time.Duration `config:"timeout" default:"30s"`
}

type AppConfig struct {
	Routes []Route `config:"routes" format:"json"`
}
```

```bash
APP_ROUTES='[{"path":"/api","timeout":"10s"},{"path":"/health"}]'
```

The JSON is parsed before decoding, so each element's keys are checked as strict keys, take aliases, and get the element struct's defaults; `Diff` and provenance see every element. Text that is not JSON fails with `ErrValidation`, naming the key and line but not the text. A section's variable and one for a key inside it cannot both be set. The same tag lets a file give the value as a JSON string, and a `default` hold it as JSON.

Without the tag, a string set for a list of structs, a map of structs or a struct fails with `ErrValidation`, and the error names the tag: `routes: a list of structs takes one JSON value from a field tagged format:"json"`.

A variable that two keys could read — `db.port` and `db_port`, a field and a map entry, or a tagged name that is another key's own variable — fails the load naming every reading, instead of guessing. `WithEnviron(fn)` replaces `os.Environ`, which keeps tests independent of the machine. `inspect.PrintUsage` lists every variable a config reads.

### Unknown variables

A variable under the prefix that names no key fails the load with `ErrValidation`, as an [unknown key](schema.md#unknown-keys) in a file does, naming the variable it most likely misspells:

```txt
config validation: environment variables no field of main.AppConfig reads: APP_SERVER_PROT (did you mean APP_SERVER_PORT?)
```

- **Outside the prefix** nothing is looked at: `APPLE` is not under `APP`. An empty variable is not set, so it is never unknown.
- **A shared prefix.** Claim the variables other programs read under it: another config type's with [`WithVariablesOf`](#layered-prefixes), names of your own with [`envref`, `WithKnownVariables` or `WithVariableFilter`](#variables-read-by-the-application). A `WithUnknownKeys` handler can accept what is left, and a load whose handler does logs the names at debug level.
- **Kubernetes service links.** For a Service named like the prefix, Kubernetes sets `APP_SERVICE_HOST`, `APP_PORT_80_TCP` and more in the pods of its namespace, and `APP_PORT` itself to `tcp://…`. Set `enableServiceLinks: false` on the pod, or choose a prefix no Service is named after.
- **Base images** can set a variable under a short prefix too: .NET's runtime images set `APP_UID`. Claim it with `WithKnownVariables("APP_UID")`, or choose a longer prefix.
- **A list of structs** has no variable for an element. `APP_ITEMS_0_PORT` is reported with what sets the list instead: `a list of structs takes one JSON value from a field tagged format:"json"; set APP_ITEMS`.

### Layered prefixes

A binary that runs several services as subcommands reads one shared namespace and, above it, each service's own. `WithEnvPrefixes` takes the prefixes most specific first; for every key, the first prefix whose variable is set wins, then the names its `env` tag lists. An empty variable is not set, so `APP_WORKER_DB_HOST=` leaves `db.host` to `APP_DB_HOST`:

```go
environ := []string{
	"APP_DB_HOST=db.internal", // every service
	"APP_DB_MAX_CONNS=20",
	"APP_WORKER_DB_MAX_CONNS=50", // the worker only
	"APP_WORKER_CONCURRENCY=16",
}

cfg, err := config.Load[WorkerConfig](context.Background(),
	config.WithEnvPrefixes("APP_WORKER", "APP"),
	config.WithEnviron(func() []string { return environ }),
)
```

| Set | `db.host` | `db.max_conns` |
|---|---|---|
| `APP_DB_HOST=db.internal`, `APP_DB_MAX_CONNS=20` | `db.internal` | `20` |
| … and `APP_WORKER_DB_MAX_CONNS=50` | `db.internal` | `50` |

The prefixes are one layer, between the files and the override providers, with every rule above. A trailing `_` is optional; empty and repeated prefixes are left out, so `WithEnvPrefixes(servicePrefix, "APP")` with an empty `servicePrefix` reads `APP` alone. `WithEnvPrefix(p)` is `WithEnvPrefixes(p)`.

- **Ambiguity spans prefixes.** A name that reads one key under one prefix and another key under a second fails the load naming both: with a `worker` section in the struct, `APP_WORKER_DB_HOST` is `db.host` under `APP_WORKER` and `worker.db.host` under `APP`. Rename the field or choose another prefix.
- **A value and keys beneath it.** Map entries and section keys merge across prefixes key by key, the narrower prefix winning on a shared key, and a whole map or `format:"json"` section under the narrower prefix replaces the one under the broader. Setting a whole map or section under one prefix and a key beneath it under another fails with `ErrValidation` naming both variables, as it does under one prefix: no merge of the two is the one an operator obviously meant.
- **Unknown variables.** A variable under a broad prefix that a narrower prefix's key reads (`APP_WORKER_DB_HOST`, seen from `APP`) is not unknown. One under the shared prefix that only another service reads is, and fails the load: claim those with `WithVariablesOf`, naming that service's config type and prefixes, so a misspelling still fails, with the variable it most likely meant. It claims exactly what a load of that type reads, `APP_API_PORT` and `APP_PORT` alike, and not `APP_API_PROT`:

```go
cfg, err := config.Load[WorkerConfig](ctx,
	config.WithEnvPrefixes("APP_WORKER", "APP"),
	config.WithEnviron(environ),
	config.WithVariablesOf[APIConfig]("APP_API", "APP"), // the api service's
)
```

- **Shared files.** The same services sharing a file claim each other's keys with `WithKeysOf[APIConfig]()` ([a file shared with another program](schema.md#a-file-shared-with-another-program)).

- **Provenance** names the variable and, in `Source.Prefix`, the prefix it was read under; an `env` tag's name has none.
- **Diagnostics.** `Field.EnvVars`, `inspect.Usage` and `inspect.JSONSchema` take the prefix list; `inspect.PrintUsage`, `inspect.PrintTemplate` and `inspect.PrintEnv` take its first prefix and `inspect.WithFallbackEnvPrefixes` the rest. Each names every variable in precedence order; `inspect.PrintEnv` and the `inspect.FormatEnv` template write the first prefix's.
- **Reloading** reads every prefix again on each reload.

### Variables read by the application

Mark a field that names other variables with `envref:"true"`:

```go
type DBConfig struct {
	PasswordEnv string   `config:"password_env" envref:"true"`
	FallbackEnv []string `config:"fallback_env" envref:"true"`
}
```

After merging and decoding, the effective names are excluded from unknown
variable diagnostics. A higher-precedence reference replaces its default;
reference fields inside nested structs, maps and lists work the same way.
This runs before secret resolution and post-load hooks. It does not read the
referenced values or assign them to another field: the application does that.
The `env` tag retains its separate meaning of alternate input variable names.

`WithKnownVariables("APP_RUNTIME_MODE")` claims exact, case-sensitive names
read elsewhere; repeated calls accumulate. `WithVariableFilter(fn)` claims
names for which `fn(name)` returns true; the predicate receives no values,
the last option wins, and nil clears it. `WithVariablesOf[T](prefixes...)`
claims every name a load of `T` under those prefixes reads: each key's
variable under each prefix, the names its `env` tags list and its map
entries' variables; repeated calls accumulate, and a `T` a load would refuse
fails the load with `ErrSchema`. Claims affect otherwise unmatched
variables only. Ordinary field decoding, ambiguity detection and unknown
config-key checks remain in force. An unclaimed name reaches the
`WithUnknownKeys` handler, or fails the load when no handler is installed.
