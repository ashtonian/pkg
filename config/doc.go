// Package config loads typed configuration for Go services from one tagged
// struct. The struct is the schema: its koanf, alias, env,
// envref, reload, default, sep, format, example, validate, desc, sensitive and secret tags
// give each field its key, former names, variables, default, list separator,
// text format, example, rules, description and secrecy. Loading, validation, redaction, usage
// tables, starter files and the JSON Schema all read them. [Load] merges
// struct-tag defaults, files, environment variables and explicit overrides
// into a *T, then resolves secrets, normalizes and validates it in one
// pipeline; [Reloader] re-runs that pipeline on a file change, signal, poll
// tick or application notification and publishes a new config only when it
// passed.
//
// # Quick Start
//
//	type AppConfig struct {
//	    Port    int           `koanf:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
//	    Timeout time.Duration `koanf:"timeout" default:"30s"`
//	    DB      struct {
//	        MaxConns int    `koanf:"max_conns" default:"25"`
//	        Password string `koanf:"password" validate:"required"`
//	    } `koanf:"db"`
//	}
//
//	cfg, err := config.Load[AppConfig](ctx,
//	    config.WithFile("config.yaml"), // optional
//	    config.WithEnvPrefix("APP"),    // APP_PORT, APP_DB_MAX_CONNS, ...
//	)
//
// # Keys and Tags
//
// [FieldsChecked] describes how a struct becomes keys and reports invalid or
// ambiguous schemas. [Fields] returns the same catalog, or nil on failure.
// [MatchFields] associates reflected targets with config fields in one traversal,
// for integrations such as CLI flag bridges. Unmatched targets have an empty
// Field.Path; ambiguous addresses return ErrKey.
//
// The koanf tag
// names a segment (",squash" merges into the parent, "-" skips, ",remain"
// collects the keys no other field reads in an exported map keyed by
// strings), pointers are
// followed, and a struct that decodes itself is one key. Every output names a
// value in one grammar — db.host, items[0].port, named["primary"].port, and
// items[*].port for any element — and [FieldFor] maps a key back to its
// declared field. Defaults, environment names, redacted printing,
// [PrintUsage] and the kongprovider flag bridge all use it. The other tags:
//
//   - default:"..." — the lowest-precedence value; key=value entries for a map
//   - sep:";" — the separator that splits a list's strings, or "none"
//   - format:"json" — a string set for a section, map or list is its JSON
//   - alias:"old" — former keys, still read, with a warning
//   - env:"PORT" — more variables, read as written, below the prefixed one
//   - envref:"true" — decoded strings name variables read by the application
//   - reload:"live" — inherited reload class; the default is restart
//   - example:"..." — a sample value for starter files, usage and the schema
//   - validate:"..." — go-playground rules
//   - desc:"..." — the description every output shows
//   - sensitive:"true" — redacted in diagnostics; "false" exempts a field its
//     name would redact
//   - secret:"<ref>" — resolved by [SecretsFrom], and redacted
//
// Invalid sensitive, alias, env, envref, reload, sep, format and example tags, a default on
// a section, malformed defaults, and validate tags the default validator
// cannot parse (requird, keys without dive) or whose dive the field's type
// cannot take (dive on an int, keys after a dive on a slice) on a field it
// reads on every validation fail with [ErrSchema] before sources are read.
// So does a tag key one edit from one config reads (defualt, envRef), in a
// load, every generator and checked redaction alike, unless the struct
// declaring the field lists it as another library's ([ForeignTagDeclarer]).
// A validate rule that parses but cannot apply to its field's type
// (min=abc), and an unparsable tag or misapplied dive in a struct behind a
// pointer, a slice, a map or an interface, fail with ErrSchema naming the
// field when validation reaches them. A value holding a cycle on a path the
// default validator walks — a pointer holding its own address, structs
// linked back to one another — fails with [ErrValidation] naming the field
// where it closes and the field it leads back to; go-playground would
// otherwise walk it forever. [KeyOf] names a field from its
// address. [ParseKey] exposes the same
// canonical grammar as typed segments, including quoted keys and wildcards.
//
// # Sources
//
// Highest wins: override providers ([WithOverrideProvider], e.g. CLI flags),
// environment variables ([WithEnvPrefix], [WithEnvPrefixes]), files ([WithFile],
// [WithRequiredFile]; YAML or JSON by suffix, any parser through
// [WithFileParser]), base providers ([WithBaseProvider]), programmatic
// defaults ([WithDefaults]), code defaults (a [Defaulter]'s SetDefaults, for
// what a tag cannot say: per program, per path), and default tags. Any
// [Provider], koanf's included, loads at either provider layer, with any
// [Parser]; a [ContextProvider] is read with the load's context.
//
// With WithEnvPrefix("APP"), APP_DB_MAX_CONNS sets db.max_conns: the name is
// looked up in the key tree, so an underscore inside a key survives. Names
// match exactly, case included, and a map key read from one is lower-cased.
// A map of structs reads APP_FEATURES_<KEY>_<FIELD>, any other map
// APP_LABELS_<KEY>. A field's env tag adds variables read as written, without
// the prefix (env:"PORT"); the prefixed variable wins over them. A variable
// that fits two keys fails the load with [ErrValidation] naming both; one
// that fits none is not loaded. [WithEnviron] replaces os.Environ.
//
// [WithEnvPrefixes] reads several prefixes as one layer, most specific first:
// with WithEnvPrefixes("APP_WORKER", "APP"), db.host reads APP_WORKER_DB_HOST,
// then APP_DB_HOST, then its env tag's names, so services sharing a binary
// share APP_* and override it under their own prefix. A variable that fits
// two keys across prefixes fails the load as within one.
// [WithKnownVariables], [WithVariableFilter], [WithVariablesOf] and decoded
// envref fields claim otherwise unmatched names for unknown-input reports and
// debug diagnostics.
//
// Keys match fields regardless of letter case, as decoding does; each
// source's keys are rewritten into the fields' spelling before the sources
// merge, so precedence holds whatever case a source used. A field's alias tag
// names former keys rewritten the same way, so a renamed setting keeps
// reading deployed files; the load logs a warning naming each. An element
// struct's default tags, and what its SetDefaults sets above them, apply to
// every map entry and slice element; an entry set to null stays null — write
// {} for an entry that takes its defaults.
//
// # Pipeline
//
//	merge → decode, unknown keys refused → secrets (WithSecretPopulator) →
//	post-load (WithPostLoad) → validate (the validator, then a Validatable's
//	Validate method)
//
// Decoding adds string → time.Duration, comma-separated string → slice (a
// field's sep tag names another separator, or none; elements are trimmed and
// empty ones dropped, see [ListElements]), key=value entries → map and
// encoding.TextUnmarshaler to mapstructure's weak typing; [WithDecodeHook]
// hooks precede the built-in hooks, and a sep field is split before any hook.
// A key no field decodes fails the load — a misspelled key cannot leave a
// service on the default it meant to override — unless a [WithUnknownKeys]
// handler accepts it, say after logging a warning; [WithAllowUnknownKeys]
// accepts every one, and [WithKeysOf] claims those another program's config
// type reads from a file the two share.
// [Snapshot.UnknownKeys] retains the accepted report with its published
// config. Clean publications clear it; refused or canceled attempts leave the
// previous report intact. Handlers, snapshots and results get detached copies.
// Put derivation and normalization in a post-load hook, not after Load
// returns: the hook runs inside the load, so a Reloader applies it before
// deciding whether to swap.
//
// # Errors
//
// Every error Load returns wraps one category sentinel — [ErrValidation],
// [ErrFileRead], [ErrFileParse], [ErrSource], [ErrSecretProvider],
// [ErrPostLoad], [ErrSchema], [ErrKey] — together with its cause, so errors.Is
// and errors.As reach either. A reload's error wraps [ErrReload] and the
// category beneath it; an applier that did not apply a config is [ErrApply];
// a reloader option that cannot be honoured is [ErrOption]. A
// [NewReloaderFunc] loader's own error reaches you as it returned it, and
// [ErrReloadInProgress], [ErrReloaderStopped] and [ErrReloaderRunning] stand
// alone. The package defines no error codes; map the categories to
// your own. The errors it writes quote no value meant for a sensitive field:
// a decode failure on a field that is, or could hold, a sensitive value — a
// decode hook's failure included — names the field and type only, and a
// [ParseError] names the source and line only. A failure on an ordinary field
// keeps its decoder's message, which may quote the value. Errors your
// providers, secret populator, post-load hooks and validator return pass
// through as written.
//
// # Hot Reload
//
//	reloader, err := config.NewReloader[AppConfig](ctx,
//	    []config.Option{config.WithFile("config.yaml"), config.WithEnvPrefix("APP")},
//	    config.WithFileWatch(0), // 0 = DefaultFileWatchDebounce
//	    config.WithSignalReload(syscall.SIGHUP),
//	    config.WithApplier(config.Applier[AppConfig]{
//	        Name:     "server",
//	        Prefixes: []string{"timeout"},
//	        Apply: func(ctx context.Context, ev config.ApplyEvent[AppConfig]) (config.ApplyResult, error) {
//	            server.SetTimeout(ev.Desired.Timeout) // ev.Changes names what it owes
//	            return config.ApplyResult{}, nil
//	        },
//	    }),
//	)
//	if err != nil {
//	    return err
//	}
//	if err := reloader.Arm(ctx); err != nil {
//	    return err // a trigger cannot be delivered, e.g. an unwatchable directory
//	}
//	go func() {
//	    if err := reloader.Run(ctx); err != nil {
//	        logger.Error("config reloader ended", "error", err)
//	    }
//	}()
//	defer func() {
//	    if err := reloader.Stop(shutdownCtx); err != nil {
//	        logger.Warn("config reloader did not stop in time", "error", err)
//	    }
//	}()
//
//	cfg := reloader.Config() // one atomic load
//
// A reload runs the whole pipeline and swaps only on success, returning a
// [ReloadResult]: the [Snapshot] it published, the keys that changed, and
// the edits a higher-precedence source kept from taking effect — a file's
// key that a leftover environment variable or a typed flag also sets — each
// also logged as a warning: a key meant to change live must be set only by
// sources that change. A failed reload keeps the previous config and is
// reported to [WithOnReloadError] and [Reloader.Stats]; a reload Run starts
// also logs its outcome, and [Reloader.Reload] returns it to its caller
// instead. [Reloader.Snapshot]
// returns the config, its generation and the reload stats from one moment,
// and encodes to JSON for a status endpoint. [WithApplier] registers code
// that pushes a published config into the running process — a log level, a
// pool's limits — by key prefix: each is called with the changes it owns,
// measured from what it last acknowledged, offered again after a failure,
// and what no applier applies is listed as waiting for a restart. Reloads are
// serialized: an automatic trigger waits for
// one in flight and then reads the sources again, while a manual
// [Reloader.Reload] returns [ErrReloadInProgress]. For a source the reloader
// cannot watch, call [Reloader.SourceChanged]. [NewReloaderFunc] gives a
// caller's own loader the same lifecycle. Published configs are shared by
// every reader and must be treated as immutable. A program that decides for
// itself when to load again uses a [Loader], which a Reloader is built on.
//
// # File Watch Limits
//
// [WithFileWatch] detects direct writes, rename-based saves, symlink swaps of
// the file or of any directory on its path, and directories removed,
// recreated or replaced further up — including Kubernetes ConfigMap and
// Secret volume updates. Paths resolve as the kernel resolves them, and a
// periodic recheck finds what sends no event: an ancestor directory renamed
// away and recreated, or — on macOS and BSD — a relink whose only trace is a
// temporary name renamed over the link. It cannot detect sources that are
// not files (environment variables, providers): use [WithPollInterval] or
// SourceChanged. A subPath-mounted ConfigMap never updates inside the
// container at all; mount the volume without subPath.
//
// # Diagnostics
//
// [WithReloadTags] opts into declared reload classes: restart keys are withheld
// from appliers and reported in PendingRestart, including beneath a broad
// prefix. [WithReloadTagChecks] also verifies live-key ownership before loading.
// Untagged schemas retain prefix routing. [RestartChanges] filters declarations
// for an offline diff; runtime ownership can defer additional changes.
//
// [Diff] lists every key whose value differs between two configs, comparing
// decoded values, with sensitive values redacted.
//
// [PrintRedacted], [RedactedMapChecked], [RedactedTreeChecked] and [PrintEnv] show a config
// with every sensitive value redacted: tagged sensitive:"true", beneath such a
// field, text-capable and named like a credential (unless tagged
// sensitive:"false"), or under such a map key. Numeric counters, booleans and
// durations keep ordinary diagnostics. The checked map/tree helpers return an error on an invalid
// structural schema or a misspelt tag key and never return partial results.
// They inspect live values without decoding default or example tags. [PrintUsage] lists every key an operator can set with its
// environment variable, type, default, reload class and description; a default that is, or
// could hold, a sensitive value is withheld ([Field.PrintableDefault]), as is
// such an example tag's ([Field.PrintableExample]). [PrintTemplate] writes the
// config file a struct describes: every key with its default, which loads back
// as the defaults, and a key with none commented out, showing its example.
// [LoadSnapshot], or a reloader [WithProvenance], records where each value
// came from — the default, file, environment variable, provider or flag the
// merge kept, and the stages that changed it after decoding — and
// [PrintExplain] prints it, values redacted. [Snapshot.Shadowed] lists what
// the merge did not keep: every input a higher-precedence source outranks;
// [WithShadowedInputs] judges them at every load. [JSONSchema] describes the config
// file for editors and linters — advisory, Load being the authority.
// [Usage] exposes the same safe catalog as values for custom documentation;
// [PrintUsage] also supports [FormatMarkdown]. [Tree] exports raw resolved
// values, including secrets, and [TreeFunc] lets callers apply a leaf policy
// with the declared Field metadata. Both return detached trees. Text-marshal
// errors propagate; opaque values with no scalar representation fail, and
// cycles use [CYCLE] rather than promising a round trip.
package config
