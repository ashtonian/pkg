// Package config loads typed configuration for Go services from one tagged
// struct. The struct is the schema: its config, alias, env,
// envref, reload, default, sep, format, example, validate, desc, sensitive and secret tags
// give each field its key, former names, variables, default, list separator,
// text format, example, rules, description and secrecy. Loading, validation, redaction, usage
// tables, starter files and the JSON Schema all read them. [Load] merges
// struct-tag defaults, files, environment variables and explicit overrides
// into a *T, then resolves secrets, normalizes and validates it in one
// pipeline.
//
// # Quick Start
//
//	type AppConfig struct {
//	    Port    int           `config:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP listen port"`
//	    Timeout time.Duration `config:"timeout" default:"30s"`
//	    DB      struct {
//	        MaxConns int    `config:"max_conns" default:"25"`
//	        Password string `config:"password" validate:"required"`
//	    } `config:"db"`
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
// Field.Path; ambiguous addresses return ErrKey. [IndexTargets] and
// [MatchTargets] match several configs against one set of targets, each at
// the cost of its own fields.
//
// The config tag
// names a segment (",squash" merges into the parent, "-" skips, ",remain"
// collects the keys no other field reads in an exported map keyed by
// strings), pointers are
// followed, and a struct that decodes itself is one key. Every output names a
// value in one grammar — db.host, items[0].port, named["primary"].port, and
// items[*].port for any element — and [FieldFor] maps a key back to its
// declared field. Defaults, environment names, printing, the
// usage table and the kongprovider flag bridge all use it. The other tags:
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
//   - secret:"<ref>" — resolved by [SecretsFrom], and redacted; a load with
//     no [WithSecretPopulator] fails, unless the tag is ,optional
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
// that fits none is not loaded, and an empty one is not set: the key keeps
// its default or a lower source's value. [WithEnviron] replaces os.Environ.
//
// [WithEnvPrefixes] reads several prefixes as one layer, most specific first:
// with WithEnvPrefixes("APP_WORKER", "APP"), db.host reads APP_WORKER_DB_HOST,
// then APP_DB_HOST, then its env tag's names, so services sharing a binary
// share APP_* and override it under their own prefix. A variable that fits
// two keys across prefixes fails the load as within one.
// [WithKnownVariables], [WithVariableFilter], [WithVariablesOf] and decoded
// envref fields claim names under a prefix that no key reads, which fail the
// load otherwise.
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
// In a YAML file, a key with nothing after it is not set, so a section whose
// keys are all commented out keeps its defaults. A written null, as null or ~,
// sets the zero value.
//
// # Pipeline
//
//	merge → decode, unknown keys refused → secrets (WithSecretPopulator) →
//	post-load (WithPostLoad) → validate (the validator, then the Validate method
//	of each Validatable in the config, innermost first)
//
// Decoding reads text as its field's type: a number, a bool, a time.Duration, a
// list split at its commas (a field's sep tag names another separator, or none;
// elements are trimmed and empty ones dropped, see [ListElements]), a map's
// key=value entries, what an encoding.TextUnmarshaler makes of it, a url.URL or
// a time.Location. It refuses a number or bool its field cannot hold: 300 for
// an int8, 80.9 for an int, a number without a unit for a time.Duration, 1 for
// a bool, an unquoted 1.10 for a string. A value that fails is a [DecodeError].
// [WithDecodeHook] hooks see a value before it is converted, and a sep field is
// split before any hook.
// A key no field decodes, or a variable under the prefix that names no key,
// fails the load — a misspelling cannot leave a service on the default it
// meant to override — unless a [WithUnknownKeys] handler accepts it, say after
// logging a warning; [WithAllowUnknownKeys] accepts every one, and
// [WithKeysOf] claims those another program's config type reads from a file
// the two share. A top-level key beginning with x-, such as one holding a
// YAML anchor, is the file's own and not unknown.
// [Snapshot.UnknownKeys] retains the accepted report with the config; it is
// nil when there is nothing to report. The handler gets a copy of its own.
// Put derivation and normalization in a post-load hook, not after Load
// returns: the hook runs inside the load, so a reloader applies it before
// deciding whether to swap.
//
// # Errors
//
// Every error Load returns wraps one category sentinel — [ErrValidation],
// [ErrFileRead], [ErrFileParse], [ErrSource], [ErrSecretProvider],
// [ErrPostLoad], [ErrSchema], [ErrKey] — together with its cause, so
// errors.Is and errors.As reach either. A reloader option that cannot be
// honoured is [ErrOption]; the reload package adds the errors a reload has
// of its own. The package defines no error codes; map the categories to your
// own. The errors it writes quote no value meant for a sensitive field: a
// decode failure on a field that is, or could hold, a sensitive value — a
// decode hook's failure included — names the field, its type and at most the
// kind of value given, and a [ParseError] names the source and line and never
// quotes it. A failure on an ordinary field keeps its decoder's message,
// which may quote the value. Errors your providers, secret populator,
// post-load hooks and validator return pass through as written.
//
// # Reloading
//
// Package [github.com/ashtonian/pkg/config/reload] keeps a config live: it
// loads it again when a file changes, on a signal, on a timer or on request,
// and publishes the new one only when it passed the whole pipeline. It runs a
// [Loader], which a program that decides for itself when to load again can use
// directly.
//
// # Diagnostics
//
// [Diff] lists every key whose value differs between two configs, comparing
// decoded values, with sensitive values redacted. [RestartChanges] keeps those
// whose reload tag declares a restart.
//
// [LoadSnapshot], or a [Loader] with [WithProvenance], records where each value
// came from: the default, file, environment variable, provider or flag the
// merge kept, and the stages that changed it after decoding.
// [Snapshot.Shadowed] lists what the merge did not keep: every input a
// higher-precedence source outranks; [WithShadowedInputs] judges them at every
// load.
//
// Package [github.com/ashtonian/pkg/config/inspect] prints and documents a
// config: its values and where they came from with secrets redacted, a type's
// settings as a table, an environment or file template, or a JSON Schema.
package config
