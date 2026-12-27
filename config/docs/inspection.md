# Inspection and output

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

## Fields and struct tags

Use `FieldsChecked[T]()` when building an integration that needs to describe
settings. It returns `([]Field, error)` in declaration order. For example:

```go
type Settings struct {
	Port int `config:"port" default:"8080" desc:"HTTP port"`
}
fields, err := config.FieldsChecked[Settings]()
```

On success, the first result has `Path: "port"`, `Type: int`, `Index: []int{0}`,
and the original struct tags. `fields[0].Tag.Lookup("default")` returns
`"8080", true`. Inspecting those tags does not apply the default or call a
custom decoder. Fields and index slices are caller-owned copies of cached
metadata, so changing the result does not change future calls.

Use `FieldFor[T]("server.port")` to describe one key. `KeyOf(&cfg, &cfg.Port)`
finds the key for an actual field by its address. Both inspect metadata without
decoding default/example tags.

`FieldFor` resolves every key `CanonicalKey` accepts, spelled as `CanonicalKey`
spells it: the two read keys by one decision. A key inside a map or list
returns a field synthesized for every entry (`items[3].port` →
`items[*].port`). A key beneath an interface returns the interface's field,
which owns whatever its value holds. A key a `,remain` field collects —
`plugins.foo` when no field of `plugins` reads `foo` by any spelling —
returns the remain field, which owns it the same way: `Path` is the pattern
of every key it collects (`plugins[*]`, and `[*]` at the root), `Tag`,
`Type`, `Reload` and `Index` are the remain field's, and `Sensitive` is set
when the remain field or a struct holding it is sensitive, or when the key
is named like a credential and its value can hold text. A key beneath one
walks into the remain map's element type: anything beneath an `any`
belongs to the remain field, and `plugins.foo.port` beneath a
`map[string]Plugin` is `Plugin`'s `port` (`plugins[*].port`). A sensitive
remain field's keys may themselves be secrets, so diagnostics name only the
struct holding them (`vault`), as they name a sensitive map instead of its
entries.

For several reflected targets, such as CLI flag destinations, use
`MatchFields(&cfg, targets)`. It walks the config instance once and returns a
`[]Field` in target order. An empty `Path` means that target is not a config
field. Targets outside cfg, skipped fields and collection elements do not
match. Ambiguous addresses return `ErrKey`, and an invalid schema returns
`ErrSchema`. Nil ancestors are never allocated. Matching describes the current
instance: call again after replacing pointers or targets. No addresses are
stored in the global metadata cache.

To match several configs against the same targets, such as each command's
config against every flag of a CLI, index the targets once with
`IndexTargets(targets)`, which returns a `*TargetIndex`, and call
`MatchTargets(&cfg, index)` for each config. It returns a `[]TargetMatch`,
each a target's position and its `Field`, for the targets that are fields of
that config, by ascending position. It matches and fails as `MatchFields`
does. Building the index costs time and memory in proportion to the number of
targets, and each match in proportion to the config's own fields, whatever
the number of targets. A `TargetIndex` never changes, is safe for concurrent
use and holds its targets: build another after replacing a target or a
pointer that leads to one.

## Printing and usage

`inspect.PrintRedacted(cfg)` writes a config as a table, JSON or YAML;
`inspect.RedactedMapChecked(cfg)` returns text values keyed by path. Explicit
`sensitive`/`secret` tags and sensitive parents protect their values.
A field with a credential word among the words of its Go name, its key, an
`alias` or an `env` variable, and a map key with one — `APIKey`,
`db_password`, but not `Keyspace` (see
[credential names](schema.md)) — also redact text-capable
types, including strings, bytes, maps, interfaces and text decoders. Numeric counters, booleans and
durations do not redact from their names alone. `sensitive:"false"` exempts
a text field such as `key_prefix` from name inference; it cannot override
an enclosing sensitive tag or a `secret` tag, which still redact. A load
refuses `sensitive:"false"` beside a `secret` tag with `ErrSchema`. Checked
redaction refuses only a declaration that would print a value, a misspelt
tag key such as `sensitve:"true"`: a `sensitive` value a load refuses,
`sensitive:"yes"` or `sensitive:"false"` beside `secret`, still redacts.

All redacted renderers also apply `RedactText` to text and byte values. It
removes recognizable URL credentials, PEM blocks, credential key/value pairs,
Basic/Bearer credentials and JWTs while keeping non-secret context. A URL
with a password keeps its username, host and path
(`postgres://alice:[REDACTED]@db.internal/app`); userinfo with no password
is withheld because it may itself be a token (`https://[REDACTED]@api.internal/`).
A URL without a scheme (`//alice:[REDACTED]@db.internal/app`) is treated alike.
A URL's query keeps its parameters and loses the value of each one whose name
is a [credential's](schema.md), as a signed URL's `sig` and an OAuth
callback's `code` are:
`https://account.blob.internal/backups?sp=rw&sig=[REDACTED]`. Nothing else in
the URL is re-encoded or reordered. In running text a URL ends at the next
space or quote, so punctuation straight after one is masked with its last
value. A URL in another's path, query or fragment, or joined to it by a comma,
is redacted as one on its own is
(`https://api.internal/login?next=https://bob:[REDACTED]@db.internal/`); one
without a scheme is recognised there by its username and password. A query
parameter whose value is an escaped URL with a credential loses the value whole.
A URL that does not parse, as with a `/` in its password, loses everything up to
the last `@` before the next space or quote. `RedactText` exposes the same
policy for environment listings or logs. Shape matching is not a complete
secret detector; retain explicit sensitivity declarations. Raw `inspect.Tree` and
`inspect.TreeFunc` do not apply it.

`inspect.Usage[T]("APP")` returns `([]inspect.UsageEntry, error)` in declaration order;
`inspect.Usage[T]("APP_WORKER", "APP")` names the variables of a `WithEnvPrefixes`
load.
It describes whole collection inputs and entry patterns, with environment
names, type, description, required state, safe defaults/examples, allowed
values, bounds, former key names and resolved reload class. `Allowed` uses the same
`oneof` parser and withholding rules as JSON Schema. `EnvVars` preserves
precedence: the name under each prefix, most specific first, then the env
tag's names; `Env` is the first and `AlsoEnv` the rest. A key no variable
can set — a list of sections, a map keyed by anything but a string type, an entry
of a map inside a map entry — names none. `Field` contains caller-owned declared
metadata, including original tags, and is excluded from JSON.

A withheld default is empty in `Default` and sets `Withheld`; JSON therefore
omits `default` and emits `withheld: true`. The table shows `[REDACTED]`.
JSON retains `env` and `also_env` and adds `env_vars`, `allowed`, `deprecated`
and `reload`. Callers needing an arbitrary generator can consume this
catalog without rebuilding the schema walk.

`Bounds` is a conjunction of `inspect.UsageBounds` entries. Each names its target
(`value`, `duration` in nanoseconds, Unicode `length`, `items` or `properties`), optional minimum/maximum
as exact JSON numbers, exclusive flags and whether that clause admits the
field's zero value. Other clauses still apply. Sensitive values withhold
numeric/value operands but may expose size bounds. Markdown includes these
bounds. Rules after `omitempty` describe zero or the constrained value;
earlier rules still apply. Nil pointers and collections are distinct from
non-nil zero/empty values. Integer bounds and enums retain 64-bit precision.
Duration operands also retain exact signed 64-bit precision; Markdown renders
them as duration strings. For example, `validate:"min=1s"` yields a duration
minimum of `1000000000` and displays `duration >= 1s`.

A `Defaulter`'s `SetDefaults` supplies the same effective defaults to this
catalog, JSON Schema and templates as to loading, its own and its collection
elements'. `Field.Tag` remains the original
struct metadata. Credential-bearing defaults are withheld, so a template
leaves them to the declared default instead of loading a redaction marker.

`inspect.PrintUsage[T]("APP")` renders that catalog as a table, JSON,
`inspect.FormatMarkdown` or an environment template. For a `WithEnvPrefixes` load,
pass its first prefix and `inspect.WithFallbackEnvPrefixes` the rest:
`inspect.PrintUsage[T]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"))` lists
`APP_WORKER_DB_HOST, APP_DB_HOST`; the environment template exports the
first. Markdown escapes cell content,
including pipes and newlines, and adds a Bounds column: the allowed values
of a `oneof`, then the translated bounds, durations as durations
(`one of debug, info; value >= 1`, `duration >= 1s`). Both tables add a
Reload column, the resolved reload class, when some key's class is not
`restart`; when every key restarts, the column is left out:

```txt
KEY       ENV           TYPE           DEFAULT     DESCRIPTION
port      APP_PORT      int            8080        HTTP listen port
timeout   APP_TIMEOUT   time.Duration  30s         Request timeout
name      APP_NAME      string         (required)  Service name
password  APP_PASSWORD  string         [REDACTED]
```

`inspect.WithUsageColumn(title, value)` adds a column of the program's own to the
table and Markdown, after the variables: the flag that sets each key, say,
which [kongprovider](../kongprovider/README.md) computes from a Kong CLI.
JSON and the environment template are unaffected; `inspect.Usage` gives a program
each entry to extend them.

## Keys as printed

`ParseKey` applied to `named["a.b"].port` returns field, quoted-key and field
segments. `Key.String()` preserves that canonical spelling; `Key.Fields()`
returns `named.port`, and `Key.LastName()` returns `port`. Index selectors
and `[*]` patterns use distinct segment kinds. A key begins with a field,
or with a quoted map key naming a source key at the root that no field's
key can spell (`["a.b"]`); empty or malformed keys return an error wrapping
`ErrKey`.

A key beneath an interface is spelled as a file writes it, whatever the
interface holds: each map key a field wherever it can be one, quoted only
when it cannot (`extra.x`, `extra.l[0].y`, `extra["a.b"]`). A map the type
declares keeps its entries quoted above the interface its values are
(`tags["t"].u` for `Tags map[string]any`). Printing, `Diff`, reload changes,
validation failures and refused values all name such keys this way, as
`CanonicalKey` does; see [canonical keys](stored-settings.md#canonical-keys).

## Raw and policy-controlled trees

`inspect.Tree(cfg)` returns `(map[string]any, error)` with resolved values, including
secrets, detached from the config. It uses canonical config keys and scalar
representations the decoder accepts: duration text, an `fs.FileMode`'s octal
text (`"0644"`), text-marshaled values, byte strings, numeric byte arrays and ordinary scalar values. Supported
finite values load back with their sensitive values intact.

`inspect.TreeFunc(cfg, leaf)` passes each leaf's actual key, declared `Field` and
detached tree value to a policy function. Its return value replaces that
leaf. Sensitive maps, lists and interfaces reach the callback once, whole,
so a policy can withhold their keys too. A key a `,remain` field collects is
a key of its section in every tree and printed listing (`plugins.foo`),
judged as a map entry is, its `Field` the remain field's; a sensitive
remain field reaches the callback once, whole, at `section[*]`: a map it
returns sets keys of the section, so a callback that returns what it is
given gives `inspect.Tree`'s keys, and anything else is the section's `[*]` entry. `inspect.PrintRedacted`, `inspect.RedactedMap` and
`inspect.RedactedTree` show it as one `[REDACTED]` value there; `inspect.Tree` withholds
nothing and shows each key it collects. Empty and nil containers are leaves;
a nil callback is identity, and is `inspect.Tree`. Fields inside a dynamic interface
retain the interface's declared metadata. A redaction callback can return
`[REDACTED]` when `f.Sensitive && value != nil`. Because a callback judges
each leaf by its `Field`, `inspect.TreeFunc` with one checks declarations as
checked redaction does: a reached type with a misspelt tag key
(`sensitve:"true"`) returns `ErrSchema` and no tree, rather than hand the
callback a `Field` that says the value is not sensitive. `inspect.Tree` exports
values whatever the tags say, so it checks only the structure.

Cycles use the diagnostic `[CYCLE]` marker and cannot round-trip. Opaque
values without a scalar/text representation return `ErrSchema`;
`MarshalText` failures return with the key and no partial tree. A custom
decoder must accept its marshaler's output. Dynamic interface values retain
the tree's scalar forms, not arbitrary original Go type identity. Redacted
projection can withhold a sensitive opaque value without serializing it.

## Diffs

`Diff(old, next)` returns every key whose value differs between two configs, comparing decoded values rather than text, with sensitive values redacted on both sides:

```txt
port: 8080 -> 9090
password: [REDACTED] -> [REDACTED]
tags[1]: + api
features["audit"].rate: 10 -> 20
features["export"]: added (features[*])
features["export"].rate: + 1
```

Lists compare by index and maps by key; a section that appears, disappears or turns nil is a `Structural` change followed by the keys beneath it. A key a `,remain` field collects is a key of its section (`plugins.foo`), after the section's fields and by name, its `Field` the remain field's. A sensitive remain field is compared whole, as a sensitive map is: one change at `section[*]` (`vault[*]: [REDACTED] -> [REDACTED]`), there while the field collects a key, so the keys it holds are never listed. It is the one change whose key holds a pattern: `ParseKey` reads it and it is `Within` the section, but `CanonicalKey` refuses it as not concrete. `ExampleDiff` is the program behind this output.

## Where a value came from

`LoadSnapshot` loads like `Load` and records each key's origin; a `Loader` with `WithProvenance()`, and so a reloader built on one, records it on every load. `inspect.PrintExplain` prints it:

```go
snap, err := config.LoadSnapshot[AppConfig](context.Background(),
	config.WithEnvPrefix("APP"),
	config.WithEnviron(func() []string {
		environ := []string{"APP_PORT=9000", "APP_DB_PASSWORD=s3cret"}
		return environ
	}),
	config.WithPostLoad(func(_ context.Context, c *AppConfig) error {
		c.LogLevel = strings.ToUpper(c.LogLevel)
		return nil
	}),
)
```

```go
err = inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(os.Stdout))
```

```txt
KEY          VALUE       SOURCE
---------------------------------------------------
port         9000        environment APP_PORT
log_level    INFO        tag_default → post_load 0
db.host      localhost   tag_default
db.password  [REDACTED]  environment APP_DB_PASSWORD
```

The input is the source the merge kept — a default, a file by path, the exact environment variable, a provider, or a CLI flag by name — followed by the stages that changed the value afterwards. Scalar list and array elements have individual rows with their values; sensitive containers remain redacted. Sources are named, never quoted. Recording costs about a third more time than `Load`, and nothing unless asked for.

A source's `Kind` is one of these, the inputs lowest precedence first:

| Constant | Value | What set the value |
|---|---|---|
| `SourceZero` | `zero` | Nothing: the type's zero value |
| `SourceTag` | `tag_default` | A `default` tag |
| `SourceCodeDefaults` | `code_defaults` | A `Defaulter`'s `SetDefaults` |
| `SourceDefaults` | `defaults` | `WithDefaults` |
| `SourceBase` | `base_provider` | A `WithBaseProvider` source; `Name` is its position |
| `SourceFile` | `file` | A config file; `Name` is its path |
| `SourceEnv` | `environment` | A variable: `Name`, read under `Prefix` |
| `SourceOverride` | `override_provider` | A `WithOverrideProvider` source; `Name` is its position |
| `SourceFlag` | `flag` | A command-line flag, as an `OriginProvider` names it |
| `SourceSecrets` | `secrets` | The secret populator, as a transform |
| `SourcePostLoad` | `post_load` | A `WithPostLoad` hook, as a transform; `Name` is its position |
| `SourceMixed` | `mixed` | More than one source, for a value compared whole |
| `SourceUnknown` | `unknown` | Decoding: no source can be named |

What the merge did not keep is in `Snapshot.Shadowed`: every input a higher-precedence source outranks, with the key, the source that set it and the source kept. A snapshot records it with or without provenance; see [shadowed inputs](sources.md#shadowed-inputs).

## Config files from code

`inspect.PrintTemplate[T]("APP")` writes the config file the struct describes — every key with its default, description, type and variables (with `inspect.WithFallbackEnvPrefixes`, every prefix's in precedence order); secrets and keys without a default commented out. Loading it gives exactly the defaults, so a shipped file cannot drift from the code:

```yaml
# HTTP listen port
# int; env APP_PORT
port: 8080
db:
  # string, required, sensitive; env APP_DB_PASSWORD
  # password:
```

`inspect.RedactedTreeChecked(cfg)` returns `(map[string]any, error)`, giving a loaded config as nested maps for any koanf parser to marshal — YAML, JSON, TOML, dotenv — and `inspect.PrintEnv(cfg, "APP")` as the `export` lines that would load it, using each list field's `sep` (commas by default). Lists that cannot round-trip, including one empty string, an empty element or one with surrounding white space (splitting would drop or trim it), or multiple elements with `sep:"none"`, are commented out, and so are an empty string or list, since an empty variable is not set, and a float that is not finite; an `fs.FileMode` is written in octal, as a variable's text is read; secrets are never exported. A value `RedactText` changes, such as a URL with a password, is commented out too, with the credential masked: `# export APP_API='https://svc:[REDACTED]@api.example.com/v1'`; one of several lines, or a list holding one, is not shown at all. With `inspect.WithFallbackEnvPrefixes`, variables are written under the first prefix and a name another key reads under any of the prefixes is commented out.

## JSON Schema

`inspect.JSONSchema[T]()` returns a Draft 2020-12 schema of the config file — keys, types, descriptions, printable defaults and the validation rules JSON Schema can express — for editors and linters. `x-reload` records the resolved reload class and `x-env-ref` marks reference fields. `inspect.JSONSchema[T]("APP_WORKER", "APP")` adds `x-config-env` to each key a variable sets — every variable in precedence order, a map's entries with a `<KEY>` placeholder; a `$defs` entry, shared by the paths that reach it, names none. A struct, map or list a type holds within itself — `Children []Node` in `Node`, `type inspect.Tree []inspect.Tree` — is written once under `$defs` for each reload class and sensitivity the keys holding it pass down, so following any key's `$ref` reaches the `x-reload` and `writeOnly` `FieldFor` gives it; keys with the same policy share one entry, and further entries for one type are numbered (`app.Node_2` for a `Node` in package `app`). A reference to a map or list also carries its `type`, so the key's own size rules sit beside it. An object allows other keys (`additionalProperties: true`) when a `,remain` field collects them, its own or one in a struct it squashes, as decoding does; every other object allows none. The root also allows keys beginning with `x-` (`patternProperties`) when a load accepts them ([top-level `x-` keys](schema.md#top-level-x--keys)). A `,remain` field decoding cannot fill fails with the `ErrSchema` a load returns. It is advisory: `Load` is the authority, and a `required` key is not required in any one file, since a default or the environment may supply it.

Duration values remain strings. `x-config-duration-bounds` annotates their
runtime bounds with integer nanoseconds, using `minimum`, `maximum`,
`exclusiveMinimum`, `exclusiveMaximum` and `const` as applicable. Standard
JSON Schema validators ignore this annotation; `Load` enforces the rules.
The shared translator preserves conditional `omitempty` clauses and withholds
these value operands for sensitive fields.

## Inspection errors

Use these forms when callers need to distinguish an empty result from an invalid
schema. Schema errors support `errors.Is(err, config.ErrSchema)`; malformed keys wrap `ErrKey`.

| Function | Returns | Failure behavior |
|---|---|---|
| `FieldsChecked[T]()` | `([]Field, error)` in declaration order | Rejects a root that is no struct, a pointer to one included, and invalid or ambiguous keys |
| `MatchFields(&cfg, targets)` | `([]Field, error)` in target order | Matches addresses in one traversal; empty Path means no match; ambiguous addresses are ErrKey |
| `MatchTargets(&cfg, index)` | `([]TargetMatch, error)` by ascending target position | Matches the targets of an `IndexTargets` index in one traversal; a target that is no field of cfg has no match; ambiguous addresses are ErrKey |
| `inspect.RedactedMapChecked(cfg)` | `(map[string]string, error)` with text values keyed by path | Returns nil on structural errors and misspelt tag keys, including reached dynamic types |
| `inspect.Usage[T](prefixes...)` | `([]inspect.UsageEntry, error)` with safe printable metadata | Reports the schema errors a load reports; keeps raw struct tags only in the non-JSON Field member |
| `ParseKey(text)` | `(Key, error)` | Reports malformed keys with ErrKey |
| `CanonicalKey[T](key)` | `(string, error)`: the key as this package prints it, aliases, case and map-key quoting resolved | An Unknown `*KeyError` (ErrKey) for a key that does not parse or is not concrete, its message saying which (`key "pool[x]" does not parse: …`, `key extra[*] is not concrete`), or that names nothing T reads; `ErrSchema` for a declaration a load refuses, its `validate` tags aside |
| `Key.Within(p)` | `bool`: the key is `p` or beneath it | — |
| `inspect.Tree(cfg)`, `inspect.TreeFunc(cfg, leaf)` | `(map[string]any, error)` with raw or policy-transformed values | Returns no partial tree on schema/scalar/text-marshaling errors |
| `inspect.RedactedTreeChecked(cfg)` | `(map[string]any, error)` with nested redacted values | Returns nil on structural errors and misspelt tag keys; no partial tree |

Each function checks the declarations its result depends on — see
[declaration checks](#declaration-checks). The redacting and raw
forms inspect metadata without decoding default or example tags; `inspect.Usage`
validates tags as a load does and decodes defaults when a `Defaulter` sets
some.
`Fields`, `inspect.RedactedMap` and `inspect.RedactedTree` return their result alone, nil on
failure. `inspect.PrintRedacted` and `inspect.PrintEnv` return structural errors
before writing output.

Fields tagged `config:"Port"` and `config:"PORT"`, for example, conflict
because matching ignores case: `FieldsChecked[T]()` reports that with
`ErrSchema`, where `Fields[T]()` returns nil. Use the checked form when
building integrations. Loading uses the checked catalog; the Kong bridge validates metadata while
matching its flag targets in one traversal.

`inspect.RedactedMapChecked` and `inspect.RedactedTreeChecked` return nil and
`ErrSchema` if a reached type has invalid keys or a misspelt tag key, dynamic
values inside interfaces included, and never a partial result.

### Declaration checks

Every entry point checks a type's declarations to the depth its result
depends on, and the same declaration gets the same `ErrSchema` wherever it
is reached. A `,remain` field's element type is a type of the config like
any field's: each tier checks it, and the element types of remain fields
within it, as it checks the struct holding the field, so a load refuses
what `Diff` would refuse in it. A function whose type parameter is the
config type refuses a pointer to a struct there at every tier; `Fields` and
`DefaultsFromTags`, which return no error, return nothing for one.

| Tier | Checks | Entry points |
|---|---|---|
| Structural | The graph builds: keys valid and unique, tags readable, reload tags valid | `Fields`, `FieldsChecked`, `FieldFor`, `KeyOf`, `KeyOfValue`, `MatchFields`, `MatchTargets`, `inspect.Tree`, `inspect.TreeFunc` without a callback, `DefaultsFromTags` |
| Declared | Structural, and no tag key misspells one config reads | `inspect.PrintRedacted`, `inspect.RedactedMap`, `inspect.RedactedMapChecked`, `inspect.RedactedTree`, `inspect.RedactedTreeChecked`, `inspect.TreeFunc` with a callback |
| Schema | Declared, every config tag's value is one config can use, and no unexported field has one | `Load`, `Decode`, `LoadSnapshot`, `CheckKey`, `DecodeKey`, `DecodeEdits`, `CanonicalKey`, reloaders, `inspect.Usage`, `inspect.PrintUsage`, `inspect.JSONSchema`, `inspect.PrintTemplate`, `inspect.PrintEnv`, `inspect.PrintExplain`, `Diff` |
| Load | Schema, and the default validator parses every `validate` tag it reads on every validation, and can take each of its dives | `Load`, `Decode`, `LoadSnapshot`, `CheckKey`, `DecodeKey`, `DecodeEdits`, `reload.New` |

The structural tier is what raw inspection needs to diagnose a type whose
tags are wrong. The declared tier is what printing a live value needs: a
misspelt `sensitive` key would print a secret, so the value is refused
rather than printed, whoever populated it, while its defaults and examples
are not decoded — printing never invokes a custom unmarshaler for them, and
an invalid sensitivity value (`sensitive:"yes"`) still redacts
conservatively. Generators that show defaults, examples or rules check the
schema tier, as a load does, and templates and schema generation also
decode the values they show; `inspect.Usage` decodes defaults when a `Defaulter`
sets some.

A tag key another library reads that sits one edit from one of config's is
listed by the struct declaring the field, from a `ForeignTagKeys() []string`
method ([`ForeignTagDeclarer`](https://pkg.go.dev/github.com/ashtonian/pkg/config#ForeignTagDeclarer)),
so every tier reads the same allowance. The list covers the fields of the
struct that declares the method: a struct embedding it is promoted the
method but not the allowance, so its own fields' keys are still checked
unless it declares a `ForeignTagKeys` of its own. The method must be pure:
it may run more than once for one type.
