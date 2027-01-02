# Reference and operations

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

## Errors

Every error `Load` returns wraps one category sentinel together with its cause, so `errors.Is` and `errors.As` reach both. Its text names each layer once, the category before its cause and a reload's category first: `config reload: loading override provider 0: config source: secret store: 503`. Match the sentinel, not the text. The rest of the package follows these rules:

- **A reload's error** wraps `reload.ErrFailed` and, beneath it, the category of what failed. `Diagnose` reports the category beneath.
- **A `reload.NewFunc` loader's own error** reaches you as the loader returned it, beneath `reload.ErrFailed` on a reload. A loader that returns a nil config without an error is `ErrSource`.
- **Construction misuse** of a reloader is `ErrOption`, before any source is read, as is a load option that cannot be honoured.
- **`reload.ErrInProgress`, `reload.ErrStopped` and `reload.ErrRunning`** stand alone, and an ended context is reported as the context's own error.

| Sentinel | Meaning |
|---|---|
| `ErrValidation` | Validation failed, a value has the wrong type (`routes: a list of structs takes one JSON value from a field tagged format:"json"`, or `a map of structs`, `a struct`: one string was set for it, so tag the field, or set it from a file or provider as a list or map; each such value is a `*DecodeError`, with its key, its field's type and the cause), an unknown key or an [unknown variable](sources.md#unknown-variables) (an `*UnknownKeysError` lists them), an ambiguous environment variable, a field or map entry spelled two ways, or a value holding a cycle the default validator would walk forever (`<key> holds a cycle back to <key>`: check the code that set the second field — a post-load hook, `SetDefaults` or a typed default — and break the cycle or keep it out of the validator's walk with `validate:"-"`; see [validation](schema.md#validation)). |
| `ErrFileRead` | A required (or previously loaded) file is missing or unreadable, or a file holds more than `WithMaxFileBytes` allows. `/dev/fd/63 is a pipe that yielded nothing: its writer failed, or an earlier load read it`: check the command that writes the pipe, and load the pipe once, through one `Loader` ([file size and pipes](sources.md#file-size-and-pipes)); a program that loads and then builds a reloader gives that load to `reload.NewFrom`. |
| `ErrFileParse` | The parser rejected a file; a `*ParseError` names the file and line. `it holds more than one YAML document, and a config file is one`: split the file and list each with `WithFiles`, or remove the second `---`. `it was read as YAML: no parser is registered for .toml (see WithFileParser)`, or `its name has no suffix`: the file is not YAML, so register a parser for its suffix, or for `""` ([sources](sources.md)). |
| `ErrSource` | Defaults or a provider failed to load. |
| `ErrSecretProvider` | The secret populator failed, or a `secret` tag that isn't `,optional` [has none](secrets.md#without-a-populator). |
| `ErrPostLoad` | A post-load hook failed. |
| `reload.ErrFailed` | A reload failed; the previous config is still live. Wraps one of the above. |
| `reload.ErrTimeout` | An automatic reload ran past its [deadline](reloading.md#timeouts-and-retries) before it published a config, or a load found a provider still in the read an earlier load stopped waiting for. The previous config is still live. It matches `context.DeadlineExceeded` too. |
| `reload.ErrApply` | An applier did not apply a config; a `*reload.ApplyError` names which in `Failures`, and the appliers that did in `Applied`. After a reload the config was published, and the failed appliers are called again on the next one. On a reloader's first load (`Initial`) nothing was published and the reloader was not built: roll back the appliers in `Applied`. |
| `reload.ErrInProgress` | A manual reload found another running. Not a failure. |
| `reload.ErrStopped` | A reload was requested after `Stop`. |
| `reload.ErrRunning` | `Run` was called while another `Run` of the same reloader runs. |
| `ErrOption` | A reloader option cannot be honoured: an applier with no `Name`, `Apply` or `Prefixes`, registered twice, listing a prefix twice or as specific as another applier's; an applier or success callback for another config type; a nil `reload.WithOnSuccess` or `reload.WithOnError` callback; `reload.WithFileWatch` with no file to watch; a negative `reload.WithReloadTimeout` or `reload.WithPollInterval`; `reload.WithRetry` with a wait below zero, one wait of zero, or a longest below the first; `reload.New` without a `Loader`; `reload.NewFrom` without a `Loaded`, or with one no `Loader` returned; `reload.New`, `reload.NewFrom` or `reload.NewFunc` with a nil logger. Construction fails before the first load; fix the options. Also `Reload` of a `Loaded` that no `Loader` returned, and a load given `WithMaxFileBytes` below one, or a nil provider, entries function, decode hook or post-load hook. |
| `ErrSchema`, `ErrKey` | Invalid schema/default declarations, or a malformed/unknown key. `*main.AppConfig is a pointer; use the struct type main.AppConfig`: pass the struct as the type parameter. `field Port of main.AppConfig is tagged koanf:"port", which config does not read; rename the tag to config:"port"`: a struct may carry both tags. `field port of main.AppConfig is tagged config, but decoding cannot set an unexported field; export it or drop the tag`: a tag there would be ignored ([struct tags](schema.md)). A `validate` tag the default validator cannot parse, or whose `dive` its field's type cannot take, is a schema error naming the field: on a field the validator reads on every validation it is refused before any source is read, even while the field is empty or nil; elsewhere, and for a rule that parses but cannot apply to its field's type, when validation reaches it, at the field's key (`at items[0].list`). Fix the tag ([validation](schema.md#validation)). `KeyError` distinguishes unknown keys from invalid values in `CheckKey`, `DecodeKey` and `CanonicalKey`; `EditsError` is a batch `DecodeEdits` refuses: it wraps each refused `*KeyError`, which keeps its own category (an unknown key `ErrKey`, any other refusal `ErrValidation`, as `DecodeKey` gives it), and `Err`, the cause of a candidate that does not decode or validate (`ErrValidation`). |

`Diagnose(err)` turns an error into a `Problem{Kind, Message}`, a bounded category for a metric label or a status endpoint. `Kind` is one of these:

| Kind | Sentinel |
|---|---|
| `apply` | `reload.ErrApply`, whatever its causes wrap |
| `timeout` | `reload.ErrTimeout`, whichever source it names |
| `validation` | `ErrValidation` |
| `file_read` | `ErrFileRead` |
| `file_parse` | `ErrFileParse` |
| `source` | `ErrSource` |
| `secret_provider` | `ErrSecretProvider` |
| `post_load` | `ErrPostLoad` |
| `schema` | `ErrSchema` |
| `key` | `ErrKey` |
| `option` | `ErrOption` |
| `unknown` | Anything else: `reload.ErrInProgress`, `reload.ErrStopped`, `reload.ErrRunning`, an ended context, a `reload.NewFunc` loader's own error. Match those with `errors.Is`. |

The package's own errors never quote a value meant for a sensitive field. A decode failure on one is reported by field, type and at most the kind of value given (a number where a string belongs); a validation failure on one omits the rule's operand (`eq=...`); a parse failure is reported by file and line, with the cause when it is a second YAML document or a suffix with no parser, and the parser's message — which can quote the file — kept only in `ParseError.Err`; and type names leave out struct tags, which can hold a default or an example. Errors your own providers, hooks and validators return pass through unchanged, so keep values out of them.

## Observability

A load logs through `WithLogger`, and nothing without it: its error and `Snapshot` carry what a program acts on. A reloader logs its events through the logger `reload.New`, `reload.NewFrom` and `reload.NewFunc` take, which they require, since a reload that fails in the background is reported nowhere else but `reload.WithOnError` and `Stats()`. The loads it runs log to the loader's own logger. For silence, pass `slog.New(slog.DiscardHandler)`. The package never uses `slog.Default()` and imports no metrics library. Messages are fixed strings; what varies is in attributes. Reload events come only from `Run`: a manual `Reload` returns its outcome and logs neither its result nor its error.

Loading, at every load and reload:

| Level | Message | Meaning and action |
|---|---|---|
| Debug | `config sources loaded` | `sources`: every source the load read, in rank order. |
| Warn | `config file pipe yielded nothing; keeping what it held` | A reload found the pipe at `path` spent and used the file it delivered before; logged once for each file. Expected of `--config <(cmd)`, whose file changes only at a restart. For a named pipe, its writer opened it and sent nothing: check the writer. See [pipes](sources.md#file-size-and-pipes). |
| Warn | `config keys set under a former name; rename them` | A source used a field alias. `keys` names each former key, its current key and the source; rename them there. `Snapshot.FormerKeys` lists the same. |
| Debug | `environment variables are empty and set nothing` | `names`. An empty variable is not set, so each named key keeps its default or a lower source's value. Give the variable a value, or unset it. |
| Debug | `environment variables under the prefix name no config key` | `names`. A `WithUnknownKeys` or `WithAllowUnknownKeys` handler accepted them; without one they fail the load. Probably a typo in a variable name. Under a shared `WithEnvPrefixes` prefix it may be another service's variable: claim those with `WithVariablesOf`, naming its config type and prefixes. |
| Error | `config source panicked` | Code that reads a source panicked: `source`, `stack`. The load it was in failed with the source's error, and a reloader keeps its config; neither the entry nor the error holds what the code panicked with. The stack's first frames beneath the panic name the client to fix or replace. |
| Error | `config reload panicked` | Code a reload ran that reads no source panicked: `stage`, `stack`. The reload failed with the stage's category and the config in use stayed; neither the entry nor the error holds what the code panicked with. The stack's first frames beneath the panic name the hook, handler or method to fix. See [panics](reloading.md#panics). |
| Debug | `config inputs a higher-precedence source outranks` | `shadowed`: every shadowed input of a load that looks for them (`LoadSnapshot`, a reloader, a `WithShadowedInputs` handler). |

The reloader's `Run`. Every reload entry carries `trigger` (see [types you will read](#types-you-will-read)), and a file change adds `path`:

| Level | Message | Meaning and action |
|---|---|---|
| Info | `config reloader started` | `Run` armed its triggers: `file_watch`, `poll_interval`, `signal_count`. No such entry after startup means `Run` was never called, and nothing reloads on its own. |
| Info | `config reload triggered by signal` | `signal`: a `reload.WithSignal` signal arrived; a reload follows. |
| Info | `config reloaded` | A reload published a new config: `generation`, `changed_keys`, and `pending_restart` when changed keys wait for a restart. A poll that changed nothing logs it at Debug. The reload a watch runs as it starts names the `path` and why in `changed`: `before the watch started` for a file that differs from what the load read, and `unknown: the load the reloader started from kept no record of this file` for a `reload.WithWatchedFiles` path of a reloader `reload.NewFrom` built, which [reloads once for it](reloading.md#starting-from-a-load-already-made). |
| Error | `config reload failed` | A reload was refused and the previous config is live. `error` names the key and the cause; fix that source. `Stats().LastError` carries its category, and `retry_in` says when [a retry](reloading.md#timeouts-and-retries) follows. |
| Error | `config published but not fully applied` | The new config is live but an applier failed on it: the attributes of `config reloaded` and `error`. The applier is offered the keys again with the next config; `Snapshot().Appliers` shows what it still owes. |
| Error | `config applier panicked` | An applier panicked: `applier`, `trigger`, `generation`, `stack`. `config applier failed` follows it, or `reload.New`'s error at a first apply; neither they nor the entry hold what the applier panicked with. The stack's first frames beneath the panic name the code to fix. |
| Error | `config applier failed` | An applier errored or panicked: `applier`, `trigger`, `generation`, `error`. It acknowledged nothing and is retried. |
| Warn | `config input changed beneath a higher-precedence source; the change does not take effect` | A reload read an edit — a key set, changed or removed — that a higher source keeps from taking effect: `key`, the edited `source`, and `by`, the source kept. Remove `by`'s variable or flag, or change the value there. See [shadowed inputs](sources.md#shadowed-inputs). |
| Debug | `config reload waiting for the reload in flight` | An automatic trigger arrived during a reload; it reads the sources again once that one lands. |
| Error | `config reload success callback panicked`, `config reload error callback panicked` | A `reload.WithOnSuccess` or `reload.WithOnError` callback panicked: `stack`. The reload's outcome stands. The entry does not hold what the callback panicked with; the stack's first frames beneath the panic name the code to fix. |
| Info | `config reloader stopped` | `Run` returned after `Stop`. |
| Info | `config reloader context cancelled` | `Run` returned because its context ended; it returns `ctx.Err()`. |

The file watch. The first three mean file changes may not reload; poll and signal triggers are unaffected:

| Level | Message | Meaning and action |
|---|---|---|
| Error | `config file watch is missing directories; changes there will not reload` | A directory on a watched path cannot be watched; `error` names it and why. Check that the process can read it and, on Linux, the inotify watch limit (`fs.inotify.max_user_watches`). The watch is retried at every recheck, so the entry repeats until it succeeds. |
| Error | `config file watcher error` | The operating system's watcher reported an error, such as a dropped event queue: `error`. The periodic recheck still finds a change the watcher missed. |
| Error | `config file watcher closed unexpectedly; file-change reloads are off` | The watcher's event stream ended. File changes no longer reload until the process restarts: restart it to arm the watch again. |
| Warn | `closing config file watcher` | Releasing the watcher at `Stop` or when `Run` returned failed: `error`. Nothing reloads after it either way; a repeat across restarts points at the host's descriptor limits. |
| Debug | `config file symlink target changed` | `old_target`, `new_target`: a symlink on a watched path was re-pointed, as a Kubernetes volume update does. |

`Snapshot()` and `Stats()` are cheap and lock-free, so export them with function metrics read at each scrape, as the cookbook's [service](../examples/cookbook/service/README.md) does on `GET /metrics`:

<!-- excerpt: ../examples/cookbook/service/main.go -->

```go
func configMetrics(reloader *reload.Reloader[AppConfig]) *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "config_reload_failures_total",
			Help: "Reloads refused; the previous config stayed live.",
		}, func() float64 {
			failures := float64(reloader.Stats().Failures)
			return failures
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "config_generation",
			Help: "Generation of the live config: 1 at start, +1 per published reload.",
		}, func() float64 {
			generation := float64(reloader.Snapshot().Generation)
			return generation
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "config_pending_restart_keys",
			Help: "Changed keys that wait for a restart.",
		}, func() float64 {
			pending := float64(len(reloader.Snapshot().PendingRestart))
			return pending
		}),
	)
	return registry
}
```

Alert on a rising failure count: a service whose reloads keep failing is running on stale config. A pending-restart count above zero for longer than a rollout means a change is published but not in effect; `Snapshot().PendingRestart` names the keys.

## Types you will read

Values the package hands back that a caller switches on, logs or exports:

| Name | Values or fields | Where it appears |
|---|---|---|
| `reload.TriggerManual`, `reload.TriggerFileChange`, `reload.TriggerPoll`, `reload.TriggerSignal`, `reload.TriggerSourceChanged`, `reload.TriggerRetry` | `manual`, `file_change`, `poll`, `signal`, `source_changed`, `retry`: a closed set, safe as a metric label | `reload.WithOnError`'s `trigger`, `reload.ApplyEvent.Trigger`, `Stats().LastTrigger`, the `trigger` log attribute |
| `reload.TriggerInitial` | `initial` | `reload.ApplyEvent.Trigger` of an `ApplyInitial` applier's first call; never a reload |
| `Problem`, `Kind*` | `Kind`: `apply`, `timeout`, `validation`, `file_read`, `file_parse`, `source`, `secret_provider`, `post_load`, `schema`, `key`, `option` or `unknown`; `Message`: the error's text | `Diagnose(err)`, `Stats().LastError`, `reload.ApplierStatus.LastError`, `reload.ApplyOutcome.Error` |
| `Snapshot` | `Config`, `UnknownKeys`, `Provenance`, `Shadowed`, `FormerKeys` | `LoadSnapshot`, `Loaded.Snapshot`: what one load read |
| `reload.Snapshot` | The same five, with `Generation`, `Stats`, `Applying`, `Appliers` and `PendingRestart` | A reloader's `Snapshot()` and `reload.Result.Snapshot`: its state at one moment |
| `reload.ApplierStatus` | `Name`, `Invocations`, `Failures`, `LastApplied`, `LastFailure`, `LastError`, `Uncertain`, `Pending` | `Snapshot().Appliers`: each applier's account |
| `reload.ApplyOutcome` | `Applier`, the `Applied` and `Deferred` keys, `Error` | `reload.Result.Applied`: what each applier did for one published config |
| `reload.ApplierFailure` | `Applier`, `Err` | `reload.ApplyError.Failures` |
| `reload.AbandonedApplyError` | `Applied`: the appliers that applied generation 1, in order; `Err`: why `ctx` ended | `reload.New`, `reload.NewFrom`, `reload.NewFunc` when `ctx` ends after an `ApplyInitial` applier ran: roll those back |
| `Loaded` | `Snapshot`: what `LoadSnapshot` returns, its provenance only with `WithProvenance`; `ShadowedChanges`: the inputs a reload found changed to no effect; `FileDigest(path)`: the SHA-256 of the file as the load read it; `Loader()`: the `Loader` it came from, nil for one no `Loader` returned | `Loader.Load` and `Loaded.Reload` |
| `FormerKey` | `Key`, the field's key now; `Former`, the key as the source wrote it; `Source`. A key inside a sensitive value has `Key` name the enclosing field and `Former` empty | `Snapshot.FormerKeys`: the keys sources set under an [`alias`](schema.md#renaming-a-key) |
| `ShadowedInputsError` | `Inputs`, each a `Shadow`: `Key`, the outranked `Source`, and `By`, the source kept | A `WithShadowedInputs` handler's argument, and the load's error when the handler returns it |
| `Origin`, `Source`, `SourceKind` | `Input`, `Transforms`, `Exact`; a source's `Kind` (`zero`, `tag_default`, `code_defaults`, `defaults`, `base_provider`, `file`, `environment`, `override_provider`, `flag`, `secrets`, `post_load`, `mixed`, `unknown`), `Name` and `Prefix` | `Snapshot.Provenance`, from `LoadSnapshot` or a `Loader` with `WithProvenance`; `inspect.PrintExplain` |
| `Change`, `Value` | A change's `Key`, `Structural`, `Field`, and `Old` and `New`, each a `Value`: `Present`, `Nil`, `Type`, `Text` and `Redacted` | `Diff`, `RestartChanges`, `reload.Result.Changes`, `reload.ApplyEvent.Changes`, `reload.Snapshot.PendingRestart` |
| `Key`, `Segment`, `SegmentKind` | `SegmentField`, `SegmentKey`, `SegmentIndex`, `SegmentAny` (`[*]`) | `ParseKey`; applier prefixes and `Change.Key` are spelled in this grammar |
| `ReloadLive`, `ReloadRestart` | `live`, `restart` | `Field.Reload` and `reload` tags |
| `reload.DefaultFileWatchDebounce` | 500ms | `reload.WithFileWatch` with zero or a negative window |
| `reload.DefaultReloadTimeout` | 30s | An automatic reload's deadline without `reload.WithReloadTimeout` |
| `reload.DefaultRetryInitial`, `reload.DefaultRetryMax` | 1s, 1m | The first and the longest wait before a retry without `reload.WithRetry` |
| `inspect.JSONSchemaDraft` | `https://json-schema.org/draft/2020-12/schema` | The `$schema` of `inspect.JSONSchema`'s output |

Interfaces you implement:

| Interface | Implement it to |
|---|---|
| `Validatable` | Add a rule no tag can state, in `Validate() error` on the config, a section or an entry; see [validation](schema.md#validation). |
| `Defaulter` | Set defaults that depend on where a type is used, in `SetDefaults()`; see [code defaults](schema.md#defaults-in-code). |
| `ForeignTagDeclarer` | List the tag keys another library reads on a type, in `ForeignTagKeys() []string`, so the misspelt-tag check accepts them. |
| `ContextProvider` | Stop a remote provider's read when the load is cancelled: `ReadContext` and `ReadBytesContext` get the load's context. |
| `OriginProvider` | Name the source behind each key a provider returns, as kongprovider names each flag: `ReadWithOrigins` returns the data and a `Source` per key. |

`KeyOfValue(cfg, field)` is `KeyOf` for a field known by reflection, such as a flag's target.

## Reflection metadata

Config uses [gowalker](https://pkg.go.dev/github.com/ashtonian/pkg/gowalker)
for struct discovery, naming collisions, inline field routes and cached field
access. A config type is compiled once: its sections, list elements and map
entries are nodes of that compiled graph, whose field accessors read a section
or element in hand, and the reload-class check walks the same graph's
declarations, squashed sections included. Config retains its own decoding,
redaction, validation and source precedence rules. Structural inspection, load-time tag validation and decoding are
separate: diagnostics can print live values without decoding their examples.
Each keeps a metadata cache that holds every type it sees for the life of the
process, and none retains configuration values. Decoding's is one plan for each
type it sets: the keys of a struct's fields and how each value is converted.

The metadata (field routes, the key graph, tag checks, decode plans) grows with the config
types a program loads, inspects or prints, which is a fixed set unless the
program builds types at run time with `reflect.StructOf`.

## Testing

Load without touching the process environment or working directory: write files to `t.TempDir()` and pass `WithEnviron` a fixed list. A reloader under test needs no watcher — call `Reload` and assert on `Config()`:

```go
cfg, err := config.Load[AppConfig](ctx,
	config.WithFile(path),
	config.WithEnvPrefix("APP"),
	config.WithEnviron(func() []string {
		environ := []string{"APP_DB_PASSWORD=test"}
		return environ
	}),
)
```

## Options

Load and reload options copy their arguments when they are called — paths,
names, prefixes, signals and `WithDefaults` values — so a caller reusing a
slice or map afterwards changes nothing a load or a `reload.Reloader` reads or
watches. Providers, `WithEnviron` and callbacks are read live on every load.

Load options (`Option`):

| Option | Default | Description |
|---|---|---|
| `WithFile(path)`, `WithFiles(paths...)` | none | Optional config files, merged in order. |
| `WithRequiredFile(path)`, `WithRequiredFiles(paths...)` | none | Required config files. |
| `WithMaxFileBytes(n)` | `DefaultMaxFileBytes`, 16 MiB | The most a load reads of one config file; a larger file fails with `ErrFileRead`. It raises the bound and cannot remove it: `n` below one is `ErrOption`. See [file size and pipes](sources.md#file-size-and-pipes). |
| `WithFileParser(suffix, p)` | `.yaml`, `.yml`: YAML; `.json`: JSON; others: YAML | The koanf parser for files whose names end in `suffix`; the longest matching suffix wins, `""` matches every file, and a nil parser removes one. YAML is one document per file, and [a key with nothing after it](sources.md#empty-yaml-values) is not set. |
| `WithEnvPrefix(prefix)` | environment not read | Read `PREFIX_*` variables, an empty one as not set; the same as `WithEnvPrefixes(prefix)`. |
| `WithEnvPrefixes(prefixes...)` | environment not read | Read each prefix's variables as one layer, most specific first; for each key the first prefix that sets it wins, then its `env` tag. Empty and repeated prefixes are left out; last call wins. |
| `WithEnviron(fn)` | `os.Environ` | Where variables come from. |
| `WithKnownVariables(names...)` | none | Claim exact names read by the application; repeated calls accumulate. |
| `WithVariableFilter(fn)` | none | Claim otherwise unmatched names when fn returns true; last call wins, nil clears. |
| `WithVariablesOf[T](prefixes...)` | none | Claim every name a load of `T` under `prefixes` reads: another service's variables in a shared environment. Repeated calls accumulate; a `T` a load would refuse fails the load with `ErrSchema`. |
| `WithDefaults(map)` | none | Defaults by dotted path, above the code defaults (`SetDefaults`) and tags; repeated calls merge. |
| `WithBaseProvider(p, parser, opts...)` | none | A provider below the files. `parser` is nil for one that returns keys; `YAMLParser()` reads one that returns YAML as a `.yaml` file is read. |
| `WithOverrideProvider(p, parser, opts...)` | none | A provider above the environment. |
| `WithBaseEntries(read, opts...)`, `WithOverrideEntries(read, opts...)` | none | Stored entries keyed in the key grammar, read with the load's context on every load, among the base or override providers in the order added. An entry whose key does not parse or holds `[*]` cannot be set, and is never an unknown key ([stored entries](stored-settings.md#stored-entries)). |
| `WithDecodeHook(h)` | none | A function that sees each value before config converts it, and may convert it itself. It takes the types, the kinds or the `reflect.Value`s of both sides (`DecodeHook`); repeated calls run in order. |
| `WithUnknownKeys(fn)` | unknown keys and variables fail | Decide what unknown keys and variables do: report, accept, or fail. [Top-level `x-` keys](schema.md#top-level-x--keys) are not unknown. |
| `WithAllowUnknownKeys()` | unknown keys fail | Accept keys no field decodes, silently. |
| `WithKeysOf[T]()` | none | Claim every key `T` reads: another program's or command's keys in a shared file, provider or entry source. They leave every unknown-key report, and an entry naming one is dropped. Repeated calls accumulate; a `T` a load would refuse fails the load with `ErrSchema` ([shared files](schema.md#a-file-shared-with-another-program)). |
| `WithShadowedInputs(fn)` | listed in snapshots, never fail | Decide what inputs a higher-precedence source outranks do: accept, report, or fail with `ErrValidation`. |
| `WithSecretPopulator(fn)` | none: a `secret` tag that isn't `,optional` fails the load | Resolve secrets with a `SecretPopulator`; `SecretsFrom` makes one. |
| `WithPostLoad(fn)` | none | Normalize after secrets, before validation. |
| `WithValidator(v)` | go-playground, keys as field names | Replace the tag validator with a `Validator`: any type with `Struct(v any) error`, called through `StructCtx(ctx, v)` when it has that too. |
| `WithSkipValidation()` | validation on | Skip tag validation and every `Validate` method. |
| `WithLogger(l)` | none; a load logs nothing | Load diagnostics. |
| `WithProvenance()` | off | Record each value's origin on every load of a `Loader`, a reloader's included. `LoadSnapshot` records without it; `Load` and `Decode` ignore it. |

Provider source options (`SourceOption`):

| Option | Default | Description |
|---|---|---|
| `WithInvalidEntries(report)` | fail on invalid entries | Withhold each entry that fails, in the configuration every source makes and beside the entries it does not fail at, at a key it sets or at a key holding a value of it the merge keeps (a list grown past its `max`); decode failures and field rules only, before secrets, hooks and `Validate`. A failure at no key or under a higher source not using the option withholds nothing. At most 2k+1 judgements for k entries blamed. Retain lower sources; report sorted keys/errors on every load, once every source is read. Unknown keys remain reportable. |
| `WithUnknownEntries(report)` | the load's handler; unknown keys fail | Send the keys this source sets that no field reads to report instead of `WithUnknownKeys`: nil goes on, an error fails with `ErrValidation`, a nil report accepts them. A key is claimed only when every source that set any part of it uses the option (overridden ones included) and no default is there; the highest of them reports it. Otherwise it stays the load's. |

`Defaulter` is described in [defaults in code](schema.md#defaults-in-code);
`CheckKey`, `DecodeKey`, `CanonicalKey`, `DecodeEdits` and the entry options
in [stored settings](stored-settings.md). `RedactText` uses the diagnostic
[credential-shape policy](inspection.md#printing-and-usage).

Reload options (`reload.Option`):

| Option | Default | Description |
|---|---|---|
| `reload.WithFileWatch(debounce)` | off; `0` means 500ms | Reload when a config file changes. |
| `reload.WithWatchedFiles(paths...)` | none | More files to watch; for `reload.NewFunc`, the only ones. A directory stands for the files directly in it. A reloader `reload.NewFrom` built reloads once for them as its watch starts. |
| `reload.WithPollInterval(d)` | off | Reload every `d`; zero is off. |
| `reload.WithSignal(sigs...)` | off | Reload on a signal, such as `SIGHUP`. |
| `reload.WithReloadTimeout(d)` | 30s; `0` for none | End an automatic reload that has run for `d`, as a failure. |
| `reload.WithRetry(initial, longest)` | 1s doubling to 1m; `(0, 0)` for none | Try again an automatic reload that failed in a source, in the secret populator or at its deadline. |
| `reload.WithApplier(a)` | none | Push owned changes into the process; see [Applying changes](reloading.md#applying-changes). |
| `reload.WithTags()` | off | Route by inherited reload classes; restart changes wait even beneath a broad applier. Untagged schemas retain prefix routing. |
| `reload.WithTagChecks()` | off | Enable class routing and require live-key coverage and a live key per applier before loading. |
| `reload.WithOnSuccess(fn)` | none | Called with a `reload.Event` after each successful reload: the trigger, the config replaced, the one published and the result. |
| `reload.WithOnError(fn)` | none | Called after each failed reload, with the reload's context. |

The reload timeout ends only what honours a context: code that ignores its context still holds the reload, and a provider whose `Read` takes none is left behind. See [timeouts and retries](reloading.md#timeouts-and-retries).

Print options (`inspect.PrintOption`):

| Option | Default | Description |
|---|---|---|
| `inspect.WithFormat(format)` | `inspect.FormatTable`; `inspect.FormatYAML` for `inspect.PrintTemplate` | The output format. `inspect.PrintRedacted` writes table, `inspect.FormatJSON` and YAML; `inspect.PrintUsage` table, JSON, `inspect.FormatMarkdown` and `inspect.FormatEnv`; `inspect.PrintExplain` table and JSON; `inspect.PrintTemplate` YAML and JSON. Each refuses any other; `inspect.PrintEnv` has one format and ignores the option. |
| `inspect.WithWriter(w)` | `os.Stdout` | Where the output goes. |
| `inspect.WithSortByName()` | declaration order | Sort the rows by key: `inspect.PrintRedacted`'s table and JSON, `inspect.PrintUsage` and `inspect.PrintExplain`. |
| `inspect.WithIncludeDescriptions()` | off | Add each field's `desc` to `inspect.PrintRedacted`'s table and JSON; `inspect.PrintUsage` and `inspect.PrintTemplate` always show it. |
| `inspect.WithFallbackEnvPrefixes(prefixes...)` | none | The broader prefixes of a `WithEnvPrefixes` load, read beneath the one `inspect.PrintUsage`, `inspect.PrintTemplate` and `inspect.PrintEnv` are given; last call wins. |
| `inspect.WithUsageColumn(title, value)` | none | A column of `inspect.PrintUsage`'s table and Markdown after the variables, each cell `value(entry)`; repeated calls add columns in order. |
