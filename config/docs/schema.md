# Schema and validation

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

A config is a plain struct, and its tags are the whole schema: they say how each field is keyed, defaulted, validated, described and protected, and every part of the package reads them.

| Tag | Meaning | Read by | Example |
|---|---|---|---|
| `config` | The key. `-` skips the field, `,squash` merges a struct into its parent — an unexported embedded struct too, its exported fields promoted as `encoding/json` promotes them — `,remain` collects unknown keys in a map. Without a tag the key is the lowercased field name. | Every source and output; environment variable names derive from it. | `config:"max_conns"` |
| `default` | The lowest-precedence value; comma-separated for a slice, `key=value` entries for a map with string keys and non-struct values, which a source's entries merge with. Malformed entries in such a map default fail with `ErrSchema`. | The load; usage tables, starter files, the JSON Schema and flag help show it unless the field is sensitive. | `default:"localhost"` |
| `alias` | Former keys of the field, which sources may still set: a renamed setting keeps reading deployed files, and `Snapshot.FormerKeys` and a warning say which to rename. | Every source; the JSON Schema lists them as deprecated. | `alias:"maxconns"` |
| `sep` | The separator that splits a string set for a list — a default, a variable, a file's string — into elements, so an element may hold a comma: `sep:";"`. Elements are trimmed and empty ones dropped. `none` keeps the string as one element, as written. Without it, commas split, after any `WithDecodeHook` hook. | Every source and tag default, element defaults, starter files, the JSON Schema, examples. | `sep:";"` |
| `format` | `format:"json"`: a string set for the field — a variable, a default, a file's string — is the JSON of its value, for a section, map, list or interface that one variable should set whole. The JSON's keys are checked, aliased and defaulted like any source's. | Every source and tag default; usage tables, starter files and `inspect.PrintEnv` mark and write it as JSON; the JSON Schema accepts the value or its JSON text. | `format:"json"` |
| `env` | More variables for the field, read as written, without the prefix — a platform's `PORT`, a `DATABASE_URL`, a variable a renamed key used to have. Every prefixed variable wins, then the first set in the list. | Environment loading; usage tables, starter files, the JSON Schema's `x-config-env` and `Field.EnvVars` list them. | `env:"PORT,HTTP_PORT"` |
| `envref` | `"true"` marks a string or `[]string` whose decoded value names variables read by the application. Pointers are followed; `"false"` opts out. Other types or tag values fail with `ErrSchema`. | Unknown-variable claims, `Field.EnvRef`, JSON Schema `x-env-ref`. | `envref:"true"` |
| `reload` | A nonempty class inherited by descendants; an inner tag overrides its parent. The default is `restart`; `live` and other labels denote live changes. | `Field.Reload`, usage, JSON Schema `x-reload`; applier routing when `reload.WithTags` is enabled. | `reload:"live"` |
| `validate` | [go-playground/validator](https://pkg.go.dev/github.com/go-playground/validator/v10) rules. | Validation on every load and reload; `required` marks usage tables and starter files; the JSON Schema states the bounds, lengths and `oneof` enums. A `time.Duration` takes its bounds as durations. | `validate:"required,min=1"`, `validate:"min=1s,max=5m"` |
| `desc` | What the setting is for. | Usage tables, `inspect.PrintRedacted(..., inspect.WithIncludeDescriptions())`, starter-file comments, the JSON Schema `description`, kongprovider flag help. | `desc:"Database host"` |
| `example` | A sample value, decoded as a default would be; one its field cannot hold fails with `ErrSchema`. Never a value the service runs with. | Starter files write it, commented out, where there is no default; usage tables and the JSON Schema `examples` show it — unless the field is sensitive. | `example:"db.internal"` |
| `sensitive` | `"true"` redacts diagnostics — on a struct, slice, map or interface, everything inside it; `"false"` exempts a field that holds no secret though one of its names — its Go name, its key, an `alias` or an `env` variable — has a credential word (`key_prefix`). Numeric counters, booleans and durations do not redact from their names alone. | Printing, diffs, reload results and usage tables show `[REDACTED]`; starter files and the JSON Schema leave out its default and any rule that names a value. | `sensitive:"true"` |
| `secret` | Where the value lives in your secret store (see [Secrets](secrets.md#secrets)); implies `sensitive`. | `SecretsFrom` and `WithSecretPopulator`, after decoding and before validation. A load with neither fails unless the tag is `,optional`. | `secret:"prod/db#password"` |

- Pointers are followed. A struct that decodes itself — an `encoding.TextUnmarshaler` such as `time.Time` or `netip.Addr`, or a type with an `UnmarshalMapstructure(any) error` method — is one value, not a section, and so are a `url.URL` and a `time.Location`, which config reads from text itself. A value already of a type with that method, or a pointer to one, that a provider, `WithDefaults` or a `DecodeEdits` baseline hands over is set as a copy of itself: `UnmarshalMapstructure` reads only what a source writes, such as a map.
- Maps, slices and interfaces are values whose entries are keys of their own. An element struct's `default` tags apply to every map entry and list element a source creates, below what the source set; map defaults merge missing entries there too. A written `null` stays null; write `{}` for an entry that should take its defaults. In a YAML file, an entry with nothing after its key [is not set](sources.md#empty-yaml-values) and does not exist.
- An unexported field is no key, and a load ignores one with no tag from the table above. One with such a tag is refused with `ErrSchema`, naming the field, since decoding cannot set it and the tag would be ignored: export the field or drop the tag. `config:"-"` on it says it is no key, and its other tags are then left to whoever reads them. An unexported embedded struct tagged `config:",squash"` is promoted, as the table says.
- An embedded pointer to an unexported struct cannot be squashed: decoding cannot allocate it, so the type is refused with `ErrSchema`; embed the struct itself, or export its type.
- A `,remain` field collects the keys no other field of its struct, or of a struct it squashes, reads. Decoding fills one map keyed by strings that it can set, so the field must be exported (promoted through an unexported embedded struct is fine), a map keyed by strings, not also squashed, and the only one so tagged: anything else is refused with `ErrSchema` before any source is read. Each key it collects is a key of its struct (`plugins.foo`), owned by the remain field: its `sensitive` and `reload` tags are those keys', checked as any field's are, and a key beneath one is spelled, merged and checked by the map's element type, so `plugins.foo.PORT` from one source and `plugins.foo.port` from another are one key of a `map[string]Plugin`. A sensitive remain field's keys are withheld from diagnostics with its values. Its element type's declarations are checked as any field's type's are, at every entry point: a misspelt tag key or an example it cannot hold there is `ErrSchema` before any source is read. `Diff`, provenance and the reload machinery built on it compare each key a remain field collects as a key of its struct, routed to appliers by the remain field's `reload` tag; a sensitive remain field is compared whole, as a sensitive map is: one change at `section[*]`, redacted on both sides, whose `Field` is the remain field.
- Two fields of one struct may not share a key, and a key may not be `$`, the root's name in every message, or contain `.`, `[`, `]`, `*`, a quote, a backslash or a control character: such a type is refused with `ErrSchema` before anything loads.
- A tag `reflect` cannot read whole (an unquoted value, a stray character, a key written twice) is refused with `ErrSchema`, since `reflect` would read only part of it.
- A field with a `koanf` tag and no `config` tag is refused with `ErrSchema`: its key would be the lowercased field name, whatever the `koanf` tag says. Rename the tag. A struct that koanf itself also decodes carries both, `koanf:"rate" config:"rate"`.
- A tag key config does not read is refused when it most likely misspells one it does: one character inserted, deleted, replaced or swapped with its neighbour away from one of the keys above, or equal to one ignoring case, `-` and `_` (`defualt`, `vaildate`, `envRef`). A load, a reload, `CheckKey`, every generator (`inspect.Usage`, `inspect.JSONSchema`, `inspect.PrintTemplate`, `inspect.PrintEnv`, …) and checked redaction refuse it alike; raw inspection (`Fields`, `FieldFor`, `inspect.Tree`) does not, so it can diagnose the type ([declaration checks](inspection.md#declaration-checks)). The `ErrSchema` names the field, the key written and the key meant. A key another library reads that sits that close to one of config's is listed by the struct declaring the field:

  ```go
  type Column struct {
  	Name string `config:"name" defaults:"id"` // read by another library
  }

  func (Column) ForeignTagKeys() []string {
  	keys := []string{"defaults"}
  	return keys
  }
  ```

  The list covers the fields of the struct that declares the method, wherever they are reached, embedded ones included. A struct that embeds `Column` is promoted the method but not the allowance: a key on its own fields is still refused unless it declares a `ForeignTagKeys` of its own, so a misspelt `defaults:"80"` beside the embedded struct does not load as zero. The method must be pure and return the same keys each time; it may run more than once for one type. A type another package owns is covered by a defined type over it (`type Column lib.Column`) that lists its keys.
- The default validator's `validate` tags are checked before any source is read. A load, a reload and `CheckKey` refuse a tag the validator cannot parse — an undefined rule (`requird`), `keys` without `dive`, an empty rule — with `ErrSchema`, naming the field and the validator's complaint.
  - **Checked up front:** every tag the validator reads on every validation, whatever the config holds. That is the root's fields and the fields of every struct held by value beneath them: a squashed or embedded struct, a section, a `config:"-"` struct, a struct that decodes itself from text, and each element of an array of one or more elements that a `dive` reaches. It stops inside `time.Time`, past `nostructlevel`, and below a struct a `structonly` rule reaches, whose own tags it still reads.
  - **Not checked up front:** a struct the validator reads only when a value puts it there — behind a pointer, a map, a slice or an interface, beneath an `omitempty` or `omitzero` rule, or replaced by its `ValidatorValue`. An array of no elements (`[0]T`) is never walked, so nothing beneath its `dive` is checked. Such a struct may carry rules registered on another validator while the config leaves it nil or empty: a tag the validator never reads is never refused.
  - **A `dive` the type cannot take:** on every field the validator walks there, except those of a struct a `structonly` rule reaches, a `dive` the field's type cannot take, through pointers as the validator follows them, is refused the same way, naming the field and the rule: `dive` on an int, `keys` after a `dive` on a slice, a third `dive` on a `[][]int`. The validator would panic only once the field held something to walk, but the tag is wrong whatever the field holds.
  - **Reached during validation:** a tag the validator cannot parse, or a rule that parses but cannot apply to its field's type — `min=abc`, `len` or `oneof` on a kind they do not measure, `required_if` with an odd number of params, a misapplied `dive` in a struct not checked up front — fails the load with `ErrSchema` instead of a panic midway through it. The error names, by key, the field the validator was validating (`at items[0].list`), then the validator's message. The field's value is never shown; a tag's params are the source's own text.
  - **Other validators:** a `WithValidator` validator reads its own rules, registered ones included, and its panics are its own, as are those of your code the default validator calls (a `validateFn` method): a first load passes them on, and [a reload recovers them](reloading.md#panics). `WithSkipValidation` reads none.

Credential-name inference judges a name by its words: a struct field's Go name, its key, each former key its `alias` tag lists and each variable its `env` tag lists, and a map entry's key. Any one of a field's names makes it a credential's, since a printout shows the key and the variable and not the Go name behind them: `Upstream string` with the key `api_token` is redacted as `APIToken string` is. A name splits at every character that is neither a letter nor a digit, at each change from lower to upper case, between letters and digits, and before the last capital of an acronym that a lower-case letter follows, unless that letter is a plural's *s*: `APIKey` is *api key*, `HTTPAuthMode` *http auth mode*, `UserJWTs` *user jwts*, `db_password` *db password*; an all-capitals run such as `APIKEY` stays one word, and a run of letters and digits is also judged whole, so `APIkey` is *apikey*. The name is a credential's when one of its words is a credential word — `password`, `passwd`, `pwd`, `pass`, `passphrase`, `secret`, `token`, `key`, `apikey`, `accesskey`, `secretkey`, `privatekey`, `credential`, `cred`, `auth`, `authorization`, `private`, `dsn`, `jwt`, `bearer`, `webhook`, `signature`, `hmac`, `sas`, `salt`, `otp`, `totp`, `passcode`, `pin`, `license` or `assertion` — or its plural, or ends with one of five letters or more, as an unsplit compound does (`dbpassword`, `accesstoken`). A word that only contains one is not: `Keyspace`, `Tokenizer`, `Monkey`, `AuthenticationMode`, `Spinning` and `Salted` are not inferred sensitive. Neither is a name made of `session`, `sid`, `cookie`, `seed`, `nonce`, `ticket`, `code` or `cert`, which name ordinary settings (`cookie_name`, `cert_file`) as often as credentials: tag such a field `sensitive:"true"` when it holds one. A setting an inferred word hides, such as `license_type`, takes `sensitive:"false"`.

A URL's query parameter is judged by its name the same way, wherever the URL is printed: by those words and five more that name a credential in an HTTP message — `sig`, `session`, `sessionid`, `sid` and `cookie` — so `sig`, `X-Amz-Signature` and `access_token` are credentials and `design` and `page` are not. So is a parameter whose whole name, in any letter case, is `code`: it is the name OAuth gives an authorization code, and `country_code`, `postal_code` and `status_code` stay readable. A field or a map key named `code` is not a credential by its name. [Redacted text](inspection.md#printing-and-usage) shows what such a URL prints as.

Inference applies to text-capable types: strings, bytes, maps, interfaces, text decoders and containers that can hold text. An explicit `sensitive:"false"` overrides only the field's own names. Under a sensitive parent it has no effect: the parent wins. Beside a `secret` tag it contradicts the field, and a load refuses it with `ErrSchema`.

Every output names a value the same way:

| Key | Names |
|---|---|
| `db.host` | a struct field |
| `items[0].port` | a field of a list element |
| `named["primary"].port` | a field of a map entry; map keys are always quoted |
| `items[*].port` | any element or entry, in usage tables and `FieldFor` |
| `["a.b"].port` | a source key at the root that no field's key can spell, as a report of unknown keys names it |

`config.KeyOf(&cfg, &cfg.DB.MaxConns)` returns `"db.max_conns"` from the field itself, so code never spells a key that can drift from its field.

A key begins with a field, or with a quoted map key: the root is a struct, so a key that begins with a map key names a source key no field reads, and none begins with an index or `[*]`. `ParseKey(text)` exposes this grammar as a `Key` of typed `Segment` values, and every key the package writes reads back through it as itself. `Key.String()` returns canonical spelling, `Key.Fields()` removes collection selectors, and `Key.LastName()` returns the last field or map key. Malformed or empty keys return `ErrKey`.

### Map entries

A map entry is named by its key's text, whatever the map's key type: a string as it is, a number in decimal (`ports["80"]`), an `fs.FileMode` in octal (`modes["0644"]`), a bool as `true` or `false`, a `time.Duration` as its `String` (`timeouts["1m0s"]`), and a type with both `MarshalText` and `UnmarshalText` by what `MarshalText` writes (`levels["WARN"]` for a `slog.Level`, `routes["10.0.0.0/8"]` for a `netip.Prefix`). Every output that names an entry, from a diff to a validation failure, names it so, and keys beneath it are a section's keys like any other: `levels["WARN"].host`, through aliases and letter case.

A key's entry text is read as a load reads a file's key into the map. A number is read as [any number held as text](#numbers-as-text) is, so `ports["0x50"]` and `ports["080"]` both name `ports["80"]`, `ports["0120"]` names `ports["120"]`, and `ports[""]` names nothing; a bool reads `1`, `t` or `TRUE` as `true`. Each source's entry keys are rewritten to that text before the sources merge, so precedence holds whichever spelling each source used (`"080":` in a file is overridden by a stored `ports["80"]`), an entry's origin and shadowing are recorded under its text, and a source that writes one entry two ways (`"080":` and `"80":`) fails as a key spelled two ways. `CanonicalKey` writes each entry in its one text, so two spellings of one entry are one key: `timeouts["60s"]` and `timeouts["1m"]` are `timeouts["1m0s"]`, `levels["info"]` and `levels["INFO"]` are `levels["INFO"]`. Text whose key a map cannot hold as one entry names nothing: a float that is not finite, and text whose key writes a text that reads back to another key (a `MarshalText` that rounds, say).

A `WithDecodeHook` of yours that reads a key type its own way is not consulted: a key's spelling does not depend on a load's options. Where your hook reads a key from text the built-in decoding does not (`low` for a numbered level), `CanonicalKey`, `CheckKey`, `DecodeKey`, `DecodeEdits` and `WithOverrideEntries` refuse a key naming the entry that way; name it by the text its key writes (`levels["1"]`), as diffs and validation failures do. A load still names what fails inside such an entry by the key the source wrote: `levels["low"].bogus`. Your hook sees a source's key as written only where the built-in decoding cannot read it; a key it can read reaches your hook as its text (`"080"` as `"80"`).

A map keyed by any other type — an interface, a struct without text methods, a type with `UnmarshalText` but no `MarshalText` — is decoded whole: no key names its entries, its field owns everything beneath it, and a failure inside it names the map and its type, never the entry.

## Defaults in code

A `default` tag is the right place for a default that holds wherever the field's type appears. When it does not — a shared section that each program embedding it sets differently, or one type used at several paths with different defaults — set it in a `SetDefaults()` method on the type that owns the choice:

```go
type RedisConfig struct {
	PoolSize int           `config:"pool_size" default:"10"`
	TTL      time.Duration `config:"ttl" default:"5m"`
}

type Caches struct {
	Sessions RedisConfig `config:"sessions"`
	Queries  RedisConfig `config:"queries"`
}

// Query results churn: a bigger pool and a shorter TTL than sessions.
func (c *Caches) SetDefaults() {
	c.Queries.PoolSize = 50
	c.Queries.TTL = 30 * time.Second
}
```

`SetDefaults` runs on a value that already holds the tag defaults, so it changes only the fields it sets, and every source overrides it. Usage tables, the JSON Schema, starter files and key checks all show the defaults it sets. [Nested and overriding defaults](#nested-and-overriding-defaults) covers the order of the calls, collections, pointer sections and embedding.

### Nested and overriding defaults

```go
type QueueConfig struct {
	Channel string `config:"channel"`
	Topic   string `config:"topic"`
	Retries int    `config:"retries" default:"3"`
}

func (q *QueueConfig) SetDefaults() {
	q.Channel = "default"
	q.Topic = "events"
}

type Broker struct {
	Host string `config:"host"`
	User string `config:"user" default:"guest"`
}

type Brokers struct {
	Primary   Broker `config:"primary"`
	Secondary Broker `config:"secondary"`
}

// Only the primary broker has a default host.
func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }

type Worker struct {
	Queue   QueueConfig `config:"queue"`
	Brokers Brokers     `config:"brokers"`
}

// The worker's own channel and topic; every other queue field keeps its tag.
func (w *Worker) SetDefaults() {
	w.Queue.Channel = "worker"
	w.Queue.Topic = "jobs"
}
```

A load fills a fresh value with the default tags, then calls `SetDefaults` on every `Defaulter` in it, innermost first, so `Worker`'s overrides what `QueueConfig.SetDefaults` sets, and `queue.retries` keeps its tag's `3`. What the calls change is the code-defaults layer: above the tags, below `WithDefaults`, providers, files, the environment and flags. A field `SetDefaults` leaves alone keeps its tag — `brokers.primary.user` is still `guest`. Provenance names the layer `code_defaults`. Because the values are typed Go, a misspelled field or a value of the wrong type fails to compile rather than to load.

- **Pointer sections.** A nil pointer section whose type sets defaults is allocated for its `SetDefaults` and kept only if it then holds anything. Setting a section to `nil` in `SetDefaults` turns off what its tags would set, as a source's written `null` does.
- **Collections.** A map's or list's element type that is a `Defaulter` runs for every entry a source creates. The entry holds what the source wrote, then, for the fields it left out, what the element's `SetDefaults` sets, then the element's tags: a file's `routes: {a: {timeout: 1s}}` keeps its timeout and takes the rest from `Route`. A map or list `SetDefaults` itself sets merges like a source's: map entries one by one, a list whole, its elements taking their element defaults. A map keyed by a predeclared integer type, and a map keyed by `string` that drops an entry the field's `default` tag sets (`Labels` tagged `default:"a=1,b=2"` set to `{c: 3}`), replace the tag's map whole, as a typed map from `WithDefaults` does, and a higher source merges into them the same way: a file's `labels: {d: 4}` then loads `{c: 3, d: 4}`. A map keyed by a named integer type, and one keyed by a named string type that drops such an entry, replace the tag's map too, and a higher source replaces them whole, as it replaces such a map from `WithDefaults`.
- **Embedding.** An embedded struct's `SetDefaults` is promoted as Go promotes methods: it runs as the enclosing struct's, unless the enclosing struct declares its own, which then calls the embedded one when it should run. Two embedded `Defaulter`s whose methods collide promote neither and fail with `ErrSchema`, as does a `SetDefaults` with a value receiver, which could change nothing.
- **Values with unexported state.** A `netip.Prefix`, `[]netip.Addr` or `map[string]netip.Prefix` that `SetDefaults` sets loads as set, like a typed value from any source ([any koanf provider](sources.md#any-koanf-provider)).
- **Determinism.** `SetDefaults` must be deterministic and do no I/O: it runs at every load and reload, and for `inspect.Usage`, `inspect.JSONSchema`, `inspect.PrintTemplate`, `CheckKey` and `DecodeKey`, which all show and use these defaults. A sensitive field's default stays withheld from every one of them.

Caller `WithDefaults` still supplies runtime profiles — values the program knows only when it starts — above the code defaults.

## Decoding and unknown keys

A value already of its field's type is set as it is. Any other is converted, in a section, behind a pointer, and as a list's or a map's element alike:

- **Text for a number, a bool or a duration.** `"8080"` fills an `int` (see [numbers as text](#numbers-as-text)), `"true"` a `bool` in any spelling `strconv.ParseBool` takes, and `"1m30s"` a `time.Duration`.
- **Text for a list** is split at its commas: `"80, 443"` fills a `[]int`, and `"1s,2m"` a `[]time.Duration`. A field's `sep` tag splits on its own separator instead, before any hook. A `[]byte`, a slice type that reads text and an array take the text whole, an array as its first element.
- **Text for a map** is `key=value` entries: `"team=core, tier=1"`. A map of structs takes no text, unless its field is tagged `format:"json"`.
- **Text for a type that reads it** goes to its `UnmarshalText`. A `url.URL` is read by `url.Parse`, and a `time.Location` by its IANA name (`America/Chicago`, `UTC`, `Local`).
- **One value for a list** is its only element: `ports: 80` fills a `[]int` with `[80]`. A map is not one value: write `items: [{port: 80}]`, not `items: {port: 80}`.
- **An empty list for a map, and an empty map for a list,** are no entries and no elements.
- **A list for an array** may be the shorter, which leaves zeros after it. A longer one fails the load.
- **`null` in a list** is the zero value of the element's type.
- **Bytes for a string,** from a provider, are its text.
- **A struct for a section of another type,** from a provider or `WithDefaults`, replaces the section and sets the fields whose keys it shares. Where the one writes text and the other reads it, as a type that embeds a `netip.Prefix` does, its text is what is read.
- **A map for a struct that reads text** sets the struct's exported fields.

The elements and entries text is split into are trimmed of surrounding white space and empty ones are dropped, so `"a, b,"` and `"a,b"` set the same list; `ListElements` exposes that rule for integrations that split a list themselves. A list a file writes as a list keeps its elements as written.

Nothing else converts, a list for a map, a map for a list and a struct for a map among them: the load fails with `ErrValidation`, and `errors.As` finds a `*DecodeError` that names the key, the field's type and what is wrong with the value. `WithDecodeHook` adds [conversions of your own](#your-own-conversions).

An empty string in a file sets a `*url.URL` or `*time.Location` to nil, and one held by value to its zero value; an empty environment variable [is not set](sources.md#environment-variables). Neither type takes keys: `api: {host: example.com}` for a URL fails the load. `url.Parse` accepts most text, `localhost` included, as a relative URL, so check the scheme or host in a `Validatable` where the program needs one. The error for text that is not a URL names the key and never quotes the text, which may hold a password. Location names come from the host's time zone database: an `unknown time zone` error for a correct name means the host or image has none, so install `tzdata` or import `time/tzdata`, which embeds it in the program. A `time.FixedZone` has no name a load can read, so set one in code.

A number or bool a source holds as one — in a YAML or JSON file, `format:"json"` text, a provider's map or the map given to `Decode` — loads only when its field can hold it, and otherwise fails the load with `ErrValidation`:

| Value | Field | Loads |
|---|---|---|
| `127` | `int8` | `127` |
| `300` | `int8` | refused: out of range |
| `-1`, `70000` | `uint16` | refused: out of range |
| `80.0` | `int` | `80` |
| `80.9` | `int` | refused: not a whole number |
| `1e30` | `int` | refused: out of range |
| `1` | `float64` | `1` |
| `9007199254740993` | `float64` | refused: cannot be held exactly |
| `0.1` | `float32` | `0.1`, rounded as Go rounds it |
| `1e60` | `float32` | refused: out of range |
| `"30s"` | `time.Duration` | `30s` |
| `30` | `time.Duration` | refused: no unit |
| `true` | `int`, `float64` | refused: a bool, not a number |
| `1` | `bool` | refused: a number, not a bool |
| `"8080"` | `int` | `8080` |
| `"1.10"` | `string` | `"1.10"` |
| `123`, `1.10` | `string` | refused: a number, not a string |
| `true` | `string` | refused: a bool, not a string |

The error names the key, the field's type and the reason. For a sensitive field it leaves the value out, and gives a reason only when that says no more than that the value is a number or a bool:

```txt
'small' does not decode into int8: 300 is out of range
'timeout' does not decode into time.Duration: 30 has no unit; write a duration with one, such as "30s"
'version' does not decode into string: 1.1 is a number, not a string; quote it
'pin' cannot be decoded into int8 (the value is sensitive and not shown)
'password' does not decode into string: it is a number, not a string; quote it (the value is sensitive and not shown)
```

- **Strings.** Quote digits, `true` and `false` meant for a `string` field, a `[]string` element or a `map[string]string` value: unquoted, `1.10` is the number 1.1 before config sees it. A map's keys need no quotes: a key is the text the file writes, so `80: web` sets the entry `"80"` and `1.10: web` the entry `"1.10"`. A `json.Number` is its text, so it loads into a `string` as the source wrote it, and a `json.Number` field takes a number.
- **Text.** A quoted value or an environment variable is parsed as its field's type (see [numbers as text](#numbers-as-text)), which checks its range too: `APP_SMALL=300` fails as `small: 300` does.
- **Go values.** A value already of its field's type is set as it is, so a `time.Duration` from `WithDefaults`, `SetDefaults` or a provider loads.
- **Nested values.** List elements, map entries and pointers follow the same rules, and so does `CheckKey`.

### Your own conversions

A `WithDecodeHook` hook sees each value before config converts it, and returns the one to convert in its place. To keep reading files that write a duration as a number of seconds:

```go
seconds := func(_, to reflect.Type, data any) (any, error) {
	fillsDuration := to == reflect.TypeFor[time.Duration]()
	n, isInt := data.(int)
	if !fillsDuration || !isInt {
		return data, nil
	}
	timeout := time.Duration(n) * time.Second
	return timeout, nil
}
cfg, err := config.Load[AppConfig](context.Background(), config.WithFile(file), config.WithDecodeHook(seconds))
```

A hook may take the types, the kinds or the `reflect.Value`s of both sides, which are the three shapes of `DecodeHook`. One that returns nil leaves its field unset.

To convert one type everywhere, give the type the method instead: `UnmarshalText` to read text, or `UnmarshalMapstructure(any) error`, which gets the value as the source holds it, a map among them.

### Numbers as text

An environment variable, a `default` tag, a quoted value in a file, an unquoted integer in a YAML file, a provider's string and a map key are all text. The field's type decides how a number is read from it, the same way from each:

| Field | Text | Value |
|---|---|---|
| integer | `80`, `0080` | 80: decimal, a leading zero included |
| integer | `0x50`, `0o120`, `0b1010000` | 80: the base the prefix names |
| integer | `1_000` | 1000 |
| `fs.FileMode` | `644`, `0644`, `0o644` | mode `0644`: octal |
| float | `0.5`, `5e-1` | 0.5 |

- **Out of range.** `300` for an `int8` fails the load with `ErrValidation`, naming the key.
- **Empty text** is no number, bool or duration, and fails the load the same way: `port: ""` in a file is an error, not 0. An empty environment variable never gets this far: [it is not set](sources.md#environment-variables).
- **Floats are finite.** `NaN` and the infinities fail the load from any source, `WithDefaults` included, as text and as YAML's `.nan` and `.inf`. An infinity your own code sets in `SetDefaults` or a post-load hook stays.

An integer in a YAML file, or in the YAML a provider gives [`YAMLParser()`](sources.md#any-koanf-provider), needs no quotes: `port: 010` is 10, `mode: 644` and `mode: 0644` are both mode `0644`, and `mode: 800`, which is no octal number, fails the load. Only the integer, float or `fs.FileMode` a field holds, itself or in a list or map, reads the text. Elsewhere the number is the one YAML makes of it: `010` is 8 in an `any`, a `map[string]any` or a `,remain` field, in a type that decodes itself, and in an error about a `string` or `time.Duration` field.

A number a source holds as a number is not text, so these rules don't reach it:

- **A number in a JSON file** is its value: `{"mode": 420}` is mode `0644`. JSON has no octal, and refuses a leading zero.
- **A number from another parser**, given to `WithFileParser` or to a provider, is whatever the parser made of it: koanf's YAML parser reads `010` as 8. Give a provider of YAML bytes `YAMLParser()`, which reads them as a `.yaml` file is read.
- **A command-line flag** from `config/kongprovider` is read by Kong, in any base Go spells: `--port=010` is 8. Write `--mode=0644`.

### Unknown keys

A key that no field decodes fails the load with `ErrValidation`, naming the key and the field of the same struct it most likely misspells — a typo cannot leave a service running on the default it was meant to override:

```txt
config validation: keys no field of main.AppConfig decodes: server.prot (did you mean server.port?)
```

`errors.As` reaches an `*UnknownKeysError`, whose `Keys` give each key and its `Suggestion`, for a program to report them in its own words. Each key and suggestion is written in the key grammar above, so `ParseKey` reads it back to its place. A source key that cannot be a field's key, because it is empty, is `$` or holds `.`, `[`, `]`, `"`, `\`, `*` or a control character, is named as a map key: `server["a.b"]`, and `["a.b"]` or `["$"]` at the root. A key the source tree holds in two readings, such as `port.x` beside a `port` section holding `x`, cannot be placed, so it is named by the nearest key that holds it: `server`. At the root that is the root itself, named `$`; `$` is the root's name in every message, not a key `ParseKey` reads. A suggestion is the field fewest edits away, counting an adjacent transposition as one edit and ignoring case, within a third of the key's length (at least 2) and sharing at least one character in place; a key no field is that close to has none.

The check follows decoding exactly: it looks inside list elements and map entries of structs, through squashed structs, and lets through a map's own keys, anything beneath an interface, keys a `,remain` field collects, and [top-level `x-` keys](#top-level-x--keys). A section no field holds is one key (`legacy`, not `legacy.old`).

A variable under the `WithEnvPrefix` prefix that names no key [fails the load too](sources.md#unknown-variables).

`WithUnknownKeys(handle)` decides instead. The handler gets the unknown keys and variables whenever either exists, at every load and reload; a nil return accepts the load, an error fails it with `ErrValidation`. Accept and warn:

```go
warnUnknown := config.WithUnknownKeys(func(ctx context.Context, unknown *config.UnknownKeysError) error {
	logger.WarnContext(ctx, "config input no field reads", slog.Any("error", unknown))
	return nil
})
```

```txt
keys no field of main.AppConfig decodes: server.prot (did you mean server.port?); environment variables no field of main.AppConfig reads: APP_SERVER_PROT (did you mean APP_SERVER_PORT?)
```

Or accept some and fail on the rest, by returning a copy of `unknown` without the keys you expect, such as a setting you removed but deployed files still carry; another program's keys are better claimed with [`WithKeysOf`](#a-file-shared-with-another-program). Keys and variables are named, never their values. Diagnostics for keys inside a sensitive map, list or interface name only the enclosing field; this also applies to alias warnings and to a `*KeyError`, whose `Key`, message and `Err` text all stop there and leave out any reason that would name what lies inside. `WithAllowUnknownKeys()` accepts everything silently. A field typed `any` or `map[string]any` accepts everything beneath its key while the rest of the config stays strict. To accept what one source sets — a settings store that keeps rows for removed fields — and keep every other source strict, give that source `WithUnknownEntries` ([stored settings](stored-settings.md#unknown-keys-of-one-source)): the keys it claims go to its own callback, and the handler sees only the rest.

A successful `LoadSnapshot` or reloader publication retains its accepted report
in `Snapshot.UnknownKeys`, the keys `WithUnknownEntries` sources accepted
included; a clean publication sets it to nil. Refused or
canceled attempts preserve the previous publication's report. Reports contain
names and suggestions, never values, and every handler/snapshot/result receives
a detached copy. JSON uses `unknown_keys` with `keys` and `variables` arrays of
`key`, an optional `suggestion` and an optional `hint`, which says how to set
what a variable that misspells nothing was meant to; the Go `reflect.Type` is
omitted.

### Top-level `x-` keys

A top-level key that begins with `x-` is the file's own and not an unknown key, the convention Compose files and OpenAPI documents use for extensions. It gives a YAML anchor a place to live:

```yaml
x-database: &database
  host: db.internal
  port: 5432

primary: *database
replica:
  <<: *database
  host: replica.internal
```

`x-database` sets nothing and appears in no unknown-key report, and `inspect.JSONSchema` allows it, so an editor accepts the file too. An entry source drops an entry beneath such a key.

- **At the top level only:** `server.x-port` is an unknown key.
- **Lower case only:** `X-Database` is an unknown key.
- **Not beside an `x-` setting:** when the config has a top-level key or alias of its own that begins with `x-`, that field loads as any other does, and every other `x-` key is unknown, since it may misspell it. Claim the ones a file needs with a `WithUnknownKeys` handler.
- **Not a setting:** `CheckKey`, `DecodeKey` and `DecodeEdits` refuse `x-database` as an unknown key.

A `,remain` field at the top level collects these keys with the others.

### A file shared with another program

When two programs, or two commands of one, read one file, each load would fail on the other's keys. `WithKeysOf[T]()` claims the keys config type `T` reads, so they are left out of every unknown-key report, and an entry source drops the rows that name them:

```go
cfg, err := config.Load[ServeConfig](context.Background(),
	config.WithFile(path),
	config.WithKeysOf[WorkerConfig](),
)
```

The worker's `queue_url` and `db.pool` no longer fail the load, and a key neither type reads still does:

```txt
config validation: keys no field of main.ServeConfig decodes: listen_adr (did you mean listen_addr?)
```

A key is claimed when it names something `T` reads, as `CanonicalKey[T]` would accept it. A section the loaded type reads none of is one unknown key, so it is claimed whole: a misspelling beneath it is the other program's to report when it loads. A source writes no difference between a struct's fields and a map's entries, so a section one type declares as a struct and the other as a map is claimed either way. `WithVariablesOf[T]` claims the same type's environment variables under shared prefixes ([layered prefixes](sources.md#layered-prefixes)).

### Renaming a key

Because an unknown key fails the load, renaming a setting would break every file still using the old name. Keep the old name as an `alias`:

```go
type DBConfig struct {
	MaxConns int `config:"max_conns" alias:"maxconns,max_connections"`
}
```

Each source's keys are rewritten to the field's key before the sources merge, so precedence holds across old and new names, and a source that sets both fails as a field spelled two ways. `Snapshot.FormerKeys` lists the keys that used a former name, each with its source, and a load with a logger warns of them, so operators know to rename them; the JSON Schema accepts the old names, marked `deprecated`. Aliases must differ from every key and alias in the same struct, ignoring case, including through squashed fields. Provider origin annotations accept the same aliases and spelling as their data. An alias renames keys, not variables: give a renamed key's old variable an `env` tag.

## Post-load hooks

`WithPostLoad` runs after secrets and before validation — for normalization and derived values:

```go
normalize := config.WithPostLoad(func(_ context.Context, c *AppConfig) error {
	if c.DB.MaxConns == 0 {
		c.DB.MaxConns = 4 * runtime.NumCPU()
	}
	return nil
})
```

Do this work in a hook rather than after `Load` returns: inside the pipeline, a reloader validates the normalized config before it goes live.

## Validation

`validate` tags run on every load, and failures name config keys: `db.max_conns(min=1), port(max=65535)`. A cross-field rule's param names the fields it compares by key too — `max_wait(gtefield=min_wait)`, `store.bucket(required_if=store.type s3)`, `store.owner(required_with=store.bucket store.region)` — for the `*field` and `*csfield` comparisons, `fieldcontains`, `fieldexcludes` and the `required_*`, `excluded_*` and `skip_unless` families; a rule comparing against a sensitive field's value shows no param. `errors.As` reaches the `validator.ValidationErrors`. Rules no tag can express go in a `Validate() error` method on the struct they are about:

```go
// TLSConfig has a rule no tag states.
type TLSConfig struct {
	Enabled  bool   `config:"enabled"`
	CertFile string `config:"cert_file"`
}

func (c *TLSConfig) Validate() error {
	if c.Enabled && c.CertFile == "" {
		err := errors.New("cert_file is required when enabled is set")
		return err
	}
	return nil
}

type ServerConfig struct {
	TLS TLSConfig `config:"tls"`
}
```

A load runs it wherever the config holds a `TLSConfig`, after the tags and on the config the hooks produced, and names the key that holds it: `config validation: tls: cert_file is required when enabled is set`.

- **Which values:** the config itself, its sections and pointer sections that are set, each entry of a list or map, and values of named types, such as a `type Level string`. A `config:"-"` field, what an interface holds and an entry of a map whose keys have no text are not validated.
- **Order:** a `Validate` runs after those of everything its value holds, and only when they all passed, so a rule across sections can rely on each section's own. Sections apart from a failed one still run, and the load reports every failure, separated by `; `.
- **Embedding:** an embedded struct without a key of its own is named by the key of the struct that embeds it, and its `Validate` runs even when that struct declares its own. Where the struct declares none, Go promotes the embedded one and it runs twice. A struct that embeds a pointer to a `Validatable` under a key, and may leave it nil, declares its own `Validate`: Go would call the promoted one on the nil pointer.
- **Error text:** name keys from the struct down, since the load adds the key above them, and keep values out of it. A key inside a sensitive map or list is not named, only what holds it.

Kong also calls a `Validate() error` method on any struct its CLI embeds, during Parse, so it runs once more there. With the config struct embedded in a Kong command, wire it with [`kongprovider.Load`](../kongprovider/README.md), which loads before Kong validates, so both calls judge the loaded config.

`WithValidator` replaces the tag validator with any `Struct(any) error` (one with `StructCtx` gets the load's context); register `config.FieldName` as its tag-name function to keep errors named by key. `WithSkipValidation` turns validation off; unknown keys still fail.

The default validator walks the config value as go-playground does: every field whose tags it reads, through set pointers, interfaces and `ValidatorValue`s, into each struct it meets unless `nostructlevel` or `structonly` stops it, and into a slice, an array or a map only under `dive`. A cycle on that walk would keep go-playground walking forever, past the load's deadline, or until its stack overflows and the process dies, so the load refuses it first:

- **Refused:** a pointer holding its own address, structs linked back to one another, a map entry under a `dive` leading back to the struct holding the map, a field pointing back to the config, and a `ValidatorValue` returning a value of its own type. The load fails with `ErrValidation`, naming the field where the cycle closes and the field it leads back to by key, as a field error names them (`section.back holds a cycle back to section`; `$` is the config itself), and never a value.
- **Not refused:** a cycle the validator never walks into — behind `validate:"-"`, `nostructlevel` or `structonly`, in a collection without a `dive`, in an unexported field — and a struct reached through several fields.
- **Where cycles come from:** decoding never builds one. Code that sets values can: a post-load hook, `SetDefaults`, a typed default.
- **Cost:** whether a config type can hold such a cycle at all is decided once per type. A type whose walk reaches no type again through the pointers, slices and maps the validator follows, and meets no interface or `ValidatorValue` (either can hold anything, as can a remain field under a `dive`), is never walked, so most configs pay nothing. Any other value is walked once, each struct and collection of it once, before the validator's own pass.
- **Other validators:** a `WithValidator` validator walks values its own way and is not checked.
