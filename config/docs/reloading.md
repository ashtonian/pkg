# Hot reload

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

The reloader is the package `config/reload`. It takes a `Loader`, which holds the sources and options to load with, and options of its own.

```go
loader := config.NewLoader[AppConfig](
	config.WithFile(path),
	config.WithEnvPrefix("APP"),
	config.WithLogger(logger),
)
reloader, err := reload.New(ctx, loader, logger,
	reload.WithFileWatch(0), // 0: the default 500ms debounce
	reload.WithSignal(syscall.SIGHUP),
	reload.WithOnError(func(_ context.Context, trigger string, _ error) {
		reloadFailures.Inc(trigger)
	}),
)
if err != nil {
	return err // the initial load failed
}
err = reloader.Arm(ctx)
if err != nil {
	return err // a trigger cannot be set up, e.g. an unwatchable directory
}
runDone := make(chan error, 1)
go func() { runDone <- reloader.Run(ctx) }()
cfg := reloader.Config() // one atomic load; call it on every use
fmt.Println("rate:", cfg.Rate)

stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
defer cancel()
err = reloader.Stop(stopCtx)
if err != nil {
	return err // a reload may still be using its dependencies
}
select {
case runErr := <-runDone:
	if errors.Is(runErr, context.Canceled) {
		return nil
	}
	return runErr
case <-stopCtx.Done():
	err = stopCtx.Err()
	return err
}
```

| Call | Does |
|---|---|
| `reload.New`, `reload.NewFunc` | Takes the loader or load function, and the logger its events go to; runs the first load and returns the reloader, or fails construction and publishes nothing, as listed below. |
| `reload.NewFrom` | Takes a load the program already made, and the logger; publishes it as generation 1 without reading a source. See [starting from a load already made](#starting-from-a-load-already-made). |
| `Arm(ctx)` | Sets up the file watch and signals and returns their error, so a service can refuse to report ready. Optional: `Run` arms itself. |
| `Run(ctx)` | Serves every trigger until `Stop` (returns nil) or `ctx` ends. One `Run` at a time: a call while another runs returns `reload.ErrRunning` and arms nothing. |
| `Reload(ctx)` | A manual reload, returning what it published, the keys that changed and the edits a higher-precedence source kept from taking effect; `reload.ErrInProgress` if one is running. |
| `SourceChanged()` | Asks for a reload after a change the reloader cannot watch. Never blocks; bursts coalesce. |
| `Config()`, `Snapshot()`, `Stats()` | The live config; the config with its generation and reload history from one moment; the history alone. Lock-free. |
| `Stop(ctx)` | Stops the triggers, cancels an automatic reload and waits for the in-flight reload until the deadline. If a loader or callback is still blocked, `Run` can still be active. Propagate the timeout and keep its dependencies alive until a subsequent `Stop` succeeds or the process exits. |

Construction fails, publishing nothing, when:

- **The first load fails:** the constructor returns its error.
- **`ctx` ends first,** before the loader starts or before generation 1 is published: the error wraps `ctx.Err()` and its cause, not `reload.ErrFailed`, and no further `ApplyInitial` applier runs. If an `ApplyInitial` applier had already applied generation 1, the error is a `*reload.AbandonedApplyError` whose `Applied` names those appliers in the order they ran, for you to roll back.
- **An `ApplyInitial` applier fails** or returns a restart key: the error is a `*reload.ApplyError` (`reload.ErrApply`, `Initial` set). The remaining `ApplyInitial` appliers still run, and the error's `Applied` names those that applied generation 1, before the failure or after it, in the order they ran, for you to roll back. If `ctx` also ended before the last applier returned, the error joins it with the abandonment above, whose `Applied` is the same list.

What a reloader guarantees:

- **Only a config that passed goes live.** A reload runs every source, secrets, hooks and validation before the swap. A failed reload keeps the previous config, and is reported to `reload.WithOnError` and `Stats().LastError`, which carries its category. A reload `Run` starts also logs its outcome; `Reload` returns its result and error and logs neither, so its caller reports them.
- **No change is lost.** Reloads are serialized; an automatic trigger arriving during a reload waits and reads the sources again. Signal a change with `SourceChanged`, not by calling `Reload` from an event handler.
- **A source that hangs or is down does not stop reloading.** A reload `Run` starts ends at a deadline and, when it failed for a reason that may pass, is tried again. See [timeouts and retries](#timeouts-and-retries).
- **One moment, one snapshot.** The config, its generation (1 at boot, +1 per successful reload), accepted `UnknownKeys` report, `Shadowed` inputs and stats are published together. A clean publication clears the report; refused or canceled loads keep the prior one. An applier failure keeps the new publication and its report.
- **Code that panics is a refused reload.** A source's and your own: the config stays live, the error carries the category of where it happened, and the stack is logged. See [panics](#panics).
- **Configs are shared.** Every reader gets the same `*T`; treat it, maps and slices included, as immutable. To change one, take a copy of your own with `config.Clone`.

`reload.WithOnSuccess` callbacks run after each swap with the old and new configs and the changed keys. `reload.NewFunc` gives a loader of your own the same lifecycle; name the files it reads with `reload.WithWatchedFiles`. `ExampleNew` shows a valid edit swapped in and an invalid one refused.

## Starting from a load already made

A program whose reload settings are in its config, or whose appliers act on parts it builds from the config, has to load before it can build the reloader. `reload.NewFrom` takes that load where `reload.New` takes the `Loader`:

```go
loader := config.NewLoader[AppConfig](config.WithFile(file))
loaded, err := loader.Load(ctx)
if err != nil {
	fmt.Println("load:", err)
	return
}
cfg := loaded.Snapshot.Config // the program builds its parts from this
reloader, err := reload.NewFrom(ctx, loaded, logger,
	reload.WithFileWatch(0),
	reload.WithPollInterval(cfg.Reload.PollInterval),
)
```

- **Each source is read once.** `NewFrom` publishes the load as generation 1 and reads nothing. `Config()` returns the `*T` the program built its parts from, and `ApplyInitial` appliers apply it.
- **An edit since the load is not lost.** Reloads are compared with the load the program runs: a source that changed before the reloader existed is in the first reload's changes, and a config file that changed is [found when the watch starts](#file-watching-and-kubernetes). With `reload.New` after a load of the program's own, the reloader starts from a second load, and what changed between the two is never reported.
- **A pipe keeps what it held.** `reload.New` after a load of the program's own reads `--config <(cmd)` a second time, finds it spent and fails with `ErrFileRead`. `NewFrom` reloads as `Loaded.Reload` does, which [keeps the file the pipe delivered](sources.md#file-size-and-pipes).
- **A `reload.WithWatchedFiles` path is reloaded once as the watch starts.** The load kept no record of it, so a change since the load cannot be told from none. The entry's `changed` attribute says so, and the watch compares the path from then on.
- **The `Loaded` is a `Loader`'s, and stays as it was.** A nil one, or one no `Loader` returned, fails construction with `ErrOption`.

`ExampleNewFrom` runs this.

## Applying changes

`Config()` serves code that reads the config on every use. Code that captured a value at startup — a log level, a pool's limits, a router's routes — needs the change pushed to it. An applier owns keys by prefix and is called with the changes it owns after each published config:

```go
logLevel := new(slog.LevelVar)
reloader, err := reload.New(ctx, loader, logger,
	reload.WithFileWatch(0),
	reload.WithApplier(reload.Applier[AppConfig]{
		Name:     "logging",
		Prefixes: []string{"log.level"},
		Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
			err := logLevel.UnmarshalText([]byte(ev.Desired.Log.Level))
			return reload.ApplyResult{}, err
		},
	}),
	reload.WithApplier(reload.Applier[AppConfig]{
		Name:     "database",
		Prefixes: []string{"db"},
		Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
			var restart []string
			for _, ch := range ev.Changes {
				if ch.Key == "db.host" {
					restart = append(restart, ch.Key) // a new host needs a new pool
				}
			}
			pool.SetMaxConns(ev.Desired.DB.MaxConns) // idempotent: a retry may repeat it
			result := reload.ApplyResult{RestartKeys: restart}
			return result, nil
		},
	}),
)
```

- **Ownership.** A prefix is a section (`db`), a value (`log.level`), a map entry (`features["audit"]`), a key a `,remain` field collects (`plugins.foo`) or a pattern (`features[*].gate`); the most specific prefix owns a key. A prefix is spelled as `CanonicalKey` spells a key, so it names what `Diff` names however it is written: a field by its key, not a former name or another letter case, and a map entry by the text of the key it decodes to (`timeouts["60s"]` owns `timeouts["1m0s"]`, `by_port["010"]` owns `by_port["8"]`); a map entry whose key does not read back as it decodes (`ratios["NaN"]`, `by_port["x"]`) fails construction with `ErrKey`, and two spellings of one key in one applier's prefixes are one prefix listed twice. A key a remain field collects is routed by the remain field's `reload` tag, as `Diff` names it. A sensitive remain field is compared whole, one change at `section[*]`, the one change key that holds a pattern: a prefix of exactly `section[*]` owns it, as does the section's prefix or one above it, and a prefix naming a key it collects, or anything beneath `section[*]`, fails construction with `ErrKey`, as one beneath a sensitive map does. A remain field that is not sensitive has a change per key it collects, so `[*]` on its section is no prefix, and neither is `[*]` on any other struct. What an applier defers at `section[*]` stays owed under that key, apart from the section's own key, whatever later happens to the section.
- **Measured from what was applied.** An applier is called once per published config with the keys whose published value differs from what it last acknowledged. Returning nil acknowledges them all, except the `RestartKeys` it returns.
- **Failures are retried.** An error or a panic acknowledges nothing; the keys it was given are offered again, `Retry` set, until a call applies them. Appliers must be idempotent.
- **Structures need one owner.** A map entry or pointer section that appears or disappears applies live only through an applier that owns it and everything beneath it; otherwise it waits for a restart.
- **Everything else waits for a restart.** With appliers registered, `Snapshot().PendingRestart` lists every change no applier took — unowned keys, restart keys, blocked structures — until it is applied or reverted. Register a no-op applier for keys your code reads from `Config()` on every use.
- **Startup.** Set `ApplyInitial` to have an applier apply the first load before the constructor returns; otherwise build that state from `Config()` yourself. A subsystem that may not run registers its applier only when it runs.
- **Published is not applied.** A config an applier failed on stays live: `Reload` returns its result together with a `*reload.ApplyError` (`reload.ErrApply`), whose `Failures` name the appliers that failed and `Applied` those that applied it. `Snapshot().Appliers` reports each applier's account, and `Snapshot().Applying` whether calls are still running.

Keeping the account is cheap: per applier, the reloader holds only the keys where what it applied differs from the published config, as copied values, and an applier that is up to date costs nothing.

## Declared reload classes

```go
type Database struct {
	Host     string `config:"host" reload:"restart"`
	MaxConns int    `config:"max_conns" reload:"live"`
}
```

`Field.Reload` resolves the nearest `reload` tag, including tags on enclosing
structs, maps, lists and squashed fields. Without one it is `restart`.
`live` and other nonempty single-word labels, such as `hot`, are live classes;
only `restart` requires a restart. A shared struct type that declares its own
reload tags at multiple schema paths fails with `ErrSchema`; place classes
on its owning fields instead. The check walks the type once per key path,
squashed sections included; a type whose walk takes more than 100,000 steps
(each field, pointer and element is one) or nests more than 128 deep fails
with `ErrSchema` rather than being checked in part.

Pass `reload.WithTags()` to enable this policy. A broad `db` applier then
receives `db.max_conns` changes while `db.host` remains in `PendingRestart`.
Restart changes are withheld during `ApplyInitial` too. Mixed structural
changes still require one live owner for the structure and all its children;
a restart child prevents the whole structural transition from applying live.
Reverting to the applied value clears the pending change.

`reload.WithTagChecks()` also enables the policy and checks that every live
schema key has an applier and every registered applier owns a live key.
Checks include collection patterns and run before reading sources: claiming
one literal map key cannot cover every possible entry. An untagged schema
retains prefix routing, including when either option is supplied. Metadata
is available without enabling routing, so callers can keep their own policy.

`RestartChanges(changes)` selects declared restart changes from a successful `Diff` for
an offline comparison. It does not account for missing/failed appliers or
blocked structural changes; runtime `PendingRestart` does.

## File watching and Kubernetes

`reload.WithFileWatch` resolves each path the way the kernel does and watches every directory the resolution passes through, so it sees direct writes, rename-based saves, symlink swaps anywhere on the path — including Kubernetes ConfigMap and Secret volume updates, which swap a `..data` symlink rather than write the file — and directories removed or recreated. A periodic recheck catches what sends no event. A change between the load and `Arm` is found by comparing each path with what it held at the load, which for `reload.NewFrom` is the load it was given. A directory given to `reload.WithWatchedFiles` stands for the files directly in it, those added later included: give it a mounted volume's path when a provider reads a key per file from there. The watch cannot see sources that are not files: poll them with `reload.WithPollInterval` or call `SourceChanged`. Nor does it watch a config path that is not a regular file: [a pipe](sources.md#file-size-and-pipes) is read once for each load. A volume mounted with `subPath` never updates inside the container; mount it without. Symlinks directly under the filesystem root, such as `/var` and `/tmp` on macOS, are followed but not watched for re-pointing: they belong to the OS, and watching `/` would hold a descriptor per entry and can block on automount points like `/net`.

**A key meant to change live must be set only by sources that change.** Moving settings from environment variables into a mounted ConfigMap file, so they can change without a restart, works only once the variables are gone: the environment outranks files, and a running process's environment never changes. A variable left behind pins its key — the file's edit is read, merged beneath the variable and has no effect. Typed CLI flags pin their keys the same way for the life of the process, because kongprovider copies them when the reloader is built. The reload still succeeds and the generation advances, so the reloader reports it:

```txt
level=WARN msg="config input changed beneath a higher-precedence source; the change does not take effect" trigger=file_change generation=2 key=log_level source="file /etc/app/config.yaml" by="environment APP_LOG_LEVEL"
```

`reload.Result.Shadowed` lists the same entries, `Snapshot().Shadowed` every input a higher source outranks at any time, and a `WithShadowedInputs` handler can refuse a load that has any. On a 2am page where an edit "did not apply": read `Snapshot().Shadowed` from the status endpoint, find the key, and remove the variable or flag its `by` names (or set the value there). See [shadowed inputs](sources.md#shadowed-inputs).

## Timeouts and retries

A reload that `Run` starts has a deadline, and one that fails for a reason that may pass is tried again. A manual `Reload` has neither: it keeps its caller's context and returns its error.

**The deadline.** `reload.WithReloadTimeout(d)` ends an automatic reload's context after `d`: 30 seconds unless set, and never with `0`. A reload it ends before a config is published has failed with `reload.ErrTimeout`, which matches `context.DeadlineExceeded` too. The previous config stays live, the attempt counts, and the error says where the load was:

```txt
level=ERROR msg="config reload failed" trigger=poll retry_in=1s error="config reload: config timeout after 30s: loading override provider 0: config source: context canceled"
```

- **It ends what honours a context:** an entries function, a `ContextProvider`, the secret populator, a post-load hook, a `reload.NewFunc` loader. Code that ignores its context still holds the reload, and every reload behind it.
- **A provider whose `Read` takes no context is left behind.** The reload fails at the deadline and the read goes on alone. Until it returns, each reload fails at once with `reload.ErrTimeout` and does not call the provider again, and `Stop` does not wait for it.
- **Appliers and `reload.WithOnSuccess` callbacks run under the same deadline,** after the config is published. A deadline that passes there leaves the config live: an applier it kept from being called reports `reload.ErrApply` and is called on the next reload.

**The retry.** `reload.WithRetry(initial, longest)` waits `initial` after an automatic reload fails and then reloads again, with the trigger `retry`. The wait doubles after each further failure, up to `longest`: one second up to one minute unless set, and no retry with `(0, 0)`. A reload that succeeds, whatever started it, ends the retries.

- **Retried:** a source or the secret populator failed (`ErrSource`, `ErrSecretProvider`), or the reload timed out.
- **Not retried:** what only an edit fixes. A value that does not decode or validate, a file that cannot be read or parsed, a provider's bytes that do not parse, a post-load hook's error.

## Panics

A reload recovers a panic in any code it runs, so an edit cannot end the process that reads it.

- **A source** that panics fails every load it is in, the first included: see [any koanf provider](sources.md#any-koanf-provider).
- **Your other code** is recovered by a reload: a decode hook, an `UnmarshalText`, `SetDefaults`, a post-load hook, `Validate`, a `WithValidator` validator, the `WithUnknownKeys`, `WithUnknownEntries`, `WithInvalidEntries` and `WithShadowedInputs` handlers, and `WithVariableFilter`'s function. So is the package's own.
- **The error** has the category an error from the same stage carries: `config.ErrPostLoad` for a post-load hook, `config.ErrSource` for a `WithInvalidEntries` report, and `config.ErrValidation` for the others, `SetDefaults` and a decode hook included. It names the stage, which is what the reload was doing (`validating`, `decoding`, `setting defaults`, `running hook 0` for the first post-load hook), and never what the code panicked with, which may quote a value: `config reload: config validation: panicked while validating`.
- **An applier or a callback** that panics leaves the published config live. An applier's error says `panicked`, and is retried as any failure is; its stack is in `config applier panicked`, and a callback's in the entry that names it. Neither shows what the code panicked with.
- **The stack** of code a load ran is in the Error entry `config reload panicked`, beside the same stage. The loader writes it, so give the loader `config.WithLogger`: see [observability](reference.md#observability).
- **The first load is not recovered.** `config.Load`, `Loader.Load` and `reload.New` pass the panic on: a process that cannot build the config it starts with should not start. `Loaded.Reload` recovers it as a reloader's reload does.

## A reload endpoint

The package mounts no HTTP routes; authentication is yours. Every result type encodes to JSON as is, with the config itself left out:

```go
mux.HandleFunc("POST /admin/config/reload", func(w http.ResponseWriter, r *http.Request) {
	result, reloadErr := reloader.Reload(r.Context())
	switch {
	case result != nil: // published; an ApplyError's outcome is in result.Applied
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result) // the client went away; nothing to do
	case errors.Is(reloadErr, reload.ErrInProgress):
		http.Error(w, reloadErr.Error(), http.StatusConflict)
	case errors.Is(reloadErr, reload.ErrStopped):
		http.Error(w, reloadErr.Error(), http.StatusServiceUnavailable)
	default:
		http.Error(w, reloadErr.Error(), http.StatusUnprocessableEntity)
	}
})
mux.HandleFunc("GET /admin/config/status", func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reloader.Snapshot()) // generation, stats, appliers, pending restarts
})
```

A reload that published answers 200 with its result even when an applier failed: that config is live, `Reload` returned it with a `*reload.ApplyError`, and the result's `applied` names each applier's outcome. A refused reload answers with its error and leaves the previous config live. `Example_reloadEndpoint` drives both through the mux.

## Reloading without a reloader

A program that decides for itself when to load again, such as a command that runs once per job, needs no triggers, appliers or published state. A `Loader` keeps one set of options and runs `Load`'s pipeline with them each time:

```go
loader := config.NewLoader[AppConfig](
	config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(environ),
)
loaded, err := loader.Load(ctx)
```

`Load` returns a `Loaded`: the config in `Snapshot`, and what the load needs to be compared with a later one. Reload it, not the `Loader`, to get that comparison:

```go
held, _ := loaded.FileDigest(file)
data, _ := os.ReadFile(file)
current := sha256.Sum256(data)
if current != held {
	next, reloadErr := loaded.Reload(ctx)
	if reloadErr != nil {
		fmt.Println("reload:", reloadErr) // loaded is still good
		return
	}
	loaded = next
}
```

- **A file that was read is required.** `Reload` fails with `ErrFileRead` when a config file the earlier load read is gone, as a reloader's reload does. A pipe that yields nothing more [keeps what it held](sources.md#file-size-and-pipes). `Loader.Load` starts over: it requires only `WithRequiredFile`, and fails on a spent pipe.
- **`ShadowedChanges` names the edits that did nothing:** each input that changed since the load it reloaded, while a higher-precedence source holds its key.
- **A rejected reload costs nothing.** `Reload` leaves the `Loaded` it is called on as it was; keep it and reload it again. That holds for code of yours that [panics](#panics) too.
- **`Files` and `FileDigest`** say what to watch, and whether a file has changed since the load read it.
- **A `Loaded` can start a reloader later.** `reload.NewFrom` [takes it](#starting-from-a-load-already-made), and `Loaded.Loader` returns the `Loader` it came from.
- **No source's value is kept.** A `Loaded` remembers keyed digests of what each source set, under a key made for its `Loader`.

`ExampleLoader` runs this.
