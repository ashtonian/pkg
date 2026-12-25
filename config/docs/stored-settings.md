# Stored settings

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

For a settings API, an admin screen or a table of overrides: check one key or a
batch of edits against the live config before storing them, spell every key
one way, and load the stored rows as a source that withholds the ones that no
longer validate.

## Checking one key

`CheckKey[Config](ctx, "server.port", "8080")` decodes one key against defaults
and validates it with the same hooks, tag validator and `Validate` method as
`Load`. `DecodeKey` returns the resulting `*Config` when a caller also needs
its typed values. A rejected key returns `*KeyError`: `Unknown` and `ErrKey`
distinguish an unknown key — the key itself, or a key inside its value that
no field reads, such as `primary.bogus` in `primary` set to `{"bogus": 1}`;
a known key with an invalid value matches `ErrValidation`. A key that does
not parse, or holds `[*]`, names no one value: it is `Unknown` and matches
`ErrKey` too, and its message says which (`key "pool[x]" does not parse:
selector [x] is neither an index, a quoted map key nor [*]`,
`key extra[*] is not concrete`). Schema/setup
errors and cancellation return directly, among them a `validate` tag the
default validator cannot apply to its field (`dive` on an `int`), which is
`ErrSchema` with no `*KeyError`. No partial config is returned on
failure. Error messages contain the key, not the value; wrapped causes are
for trusted diagnostics. A key within a sensitive map, list, interface or
remain field is named only as far as its enclosing field, in `Key`, the
message and `Err`'s own text alike, and a reason that would name what lies
inside is not shown; a key that does not parse is redacted (`RedactText`),
and its message quotes it, saying why it does not parse only when redacting
left it as it was.

These calls honor `WithDefaults`, `WithDecodeHook`, `WithValidator` and
`WithSkipValidation`. They read no provider, file or environment and run no
secret, post-load, unknown-input or shadowed-input callbacks. Other fields remain at defaults,
so cross-field rules judge that context. Keys use `ParseKey` syntax, with
aliases and case folding accepted for fields. List indexes must already
exist in defaults or append immediately after them; pass the whole list to
create several elements. Wildcards and sparse expansion are refused.

The value sets its key as a source above the defaults would. A
`map[string]any` — what a file or `encoding/json` decodes to — merges into
what the defaults hold there key by key: `addresses["first"].port` set to
`9`, or `addresses["first"]` set to `{"port": 9}`, keeps that entry's host
and every other entry, whether the defaults hold them as a typed
`map[string]Server` or as nested maps. Any other value replaces what is
beneath it: a struct and a typed map such as `map[string]int` are the whole
section or map, as `WithDefaults` sets them, so `addresses["first"]` set to
`Server{Port: 9}` leaves that entry's host empty. `nil` sets the zero value,
as a null written in any source does. An index edits that element of
the defaults' list. A key beneath a value decoded from text, such as a
`netip.Prefix`, names nothing config reads. A key a section's
`config:",remain"` field collects is a key like any other, and so is an entry
of a map keyed by any type with text (see [map entries](schema.md#map-entries)):
`ports["80"].port`, `levels["WARN"].host`, its fields resolving through
aliases and case as any section's do. A map keyed by a named type is
replaced whole by a higher source (see [any koanf provider](sources.md#any-koanf-provider)),
and a key is one: `levels["WARN"].host` set over defaults holding that map
leaves the map one entry holding one host. The caller's defaults are never
changed, and the result shares nothing with them.

## Canonical keys

`CanonicalKey[Config](key)` returns a key spelled the one way this package
prints it: each field by its key, never an alias tag's former name or
another letter case (`MAIN.Port` → `primary.port`); a map entry quoted, by
the text of the key a load reads it as (`ports["0x50"]` → `ports["80"]`,
`timeouts["60s"]` → `timeouts["1m0s"]`; see [map entries](schema.md#map-entries));
and a key beneath an interface, or one a remain field collects, as a field
wherever it can be one (`extra["x"]` → `extra.x`); what lies beneath a key a
remain field collects is spelled by the field's element type, as beneath any
map entry. It refuses what `CheckKey` refuses as unknown,
with an `Unknown` `*KeyError`, and reads no value and no `validate` tag: a
key's spelling does not depend on validation. A store that keys its rows by
it holds one row per key, whatever spelling a client sent.

`Key.Within(p)` reports whether a key is `p` or beneath it, so a store can
find the rows a write of `p` replaces: `primary.port` and `primary` are
within `primary`, `pool[10]` is not within `pool[1]`, and a wildcard in `p`
stands for any map key, list index or field, the last because `CanonicalKey`
spells a key beneath an interface or remain field as one: `extra.x` is
within `extra[*]`. `Within` reads no schema, so a wildcard after a struct
matches its fields too. Compare keys `CanonicalKey` spelled.

## Validating a batch of edits

`CheckKey` judges each key against defaults, so a loop over a batch judges
no edit against the others: with defaults `min=0, max=10` and a rule
`min <= max`, `min=8` and `max=4` each pass alone and fail together, and
`min=12` fails alone while `min=12, max=20` is valid. `DecodeEdits` sets
every edit of a batch over one explicit baseline — a configuration, or the
defaults when it is `nil` — and decodes and validates the result once:

```go
candidate, err := config.DecodeEdits(ctx, baseline, map[string]any{
	"limits.min": 12,
	"limits.max": 20,
})
```

Edits follow `DecodeKey`'s keys and values, `nil` setting the zero value.
They apply in key order, an index by its number and a key before the keys
beneath it. One batch can append several list elements (`pool[1]`,
`pool[2]`, …), and a key beneath another sets what it names in the value the
other set: `primary` set to `{"port": 6}` merges into the baseline's section
and `primary.port` set to `7` then sets its port, while `primary` set to
`Server{Port: 6}` replaces the section first. A map set beneath merges into
the value the other set as into the baseline's: `addresses` set to
`{"a": {"host": "h", "port": 1}}` and `addresses["a"]` to `{"port": 2}` leave
`a` at `{h 2}`. The entries of one source apply the same way. A batch is refused whole when
any of its keys is. The error is one `*EditsError` whose `Refused` lists
every refused key, in key order (an index by its number: `pool[2]` before
`pool[10]`), whichever stage refused it; a `*KeyError`
that is not `Unknown` says why in its message, naming keys only:

| Edits | Refused key |
|---|---|
| A key naming nothing config reads | the key, `Unknown` |
| Text that does not parse as a key: `pool[x]` | the text, redacted (`RedactText`), `Unknown`; its message quotes it and says why (`key "pool[x]" does not parse: selector [x] is neither an index, a quoted map key nor [*]`) |
| A key holding `[*]`, which names no one value | the key, `Unknown`; its message says it is not concrete (`key extra[*] is not concrete`) |
| A key inside a value that no field reads: `primary` set to `{"bogus": 1}` | `primary.bogus`, `Unknown` |
| One value under two spellings: `port` and `PORT`, or a field and its alias | the key, once |
| An index past the next element of the list beneath — the baseline's, or one the batch sets | the index's key |
| A key beneath one set to a value that cannot hold it: `primary` set to `5`, or `nil`, and `primary.port` | the key beneath |
| Keys selecting both elements and fields of one value: `extra[0]` and `extra.x` | the element's key |

When every key applies but the candidate does not decode or validate, the
`*EditsError` names every edited key in `Keys` and keeps the decoder's or
validator's cause in `Err` for trusted diagnostics. The error wraps every
refused `*KeyError` and `Err`, so each keeps the category `DecodeKey` gives
it: `errors.Is` reaches `ErrKey` when an unknown key was refused and
`ErrValidation` when another refusal was made or the candidate failed, and
`errors.As` reaches the first refused `*KeyError`. The message names keys
and never a value. A `validate` tag the default validator cannot apply is
`ErrSchema` as it is, no batch's fault. On any
failure no candidate is returned. The baseline is only read, and the
candidate shares nothing with it or with the edits. The candidate is decoded
afresh from the baseline's keys, so an unexported field is zero in it; an
exported `config:"-"` field, which no key reaches, holds a copy of the
baseline's, as a typed section's does in a load, unless an edit replaces
what holds it. `WithDefaults` applies only when
the baseline is `nil`; otherwise the options apply as they do to `CheckKey`.

What `DecodeEdits` checks is the batch over the baseline, with Load's
hooks, validator and `Validate` method, and nothing else. It does not say
what the next load makes of the same entries: that load reads every source
again, so it sees a lower source that changed since the baseline was
loaded, misses a row the store has deleted since — which a live config used
as the baseline still holds — and applies options the call did not get. A
store whose rows are a load's entries checks a write with that load: build
the candidate table, load it with the options the service loads with, and
commit only the table that load accepts, as the
[settings-store recipe](../examples/cookbook/settingsstore/README.md)
does. Persisting, authorizing and ordering commits stay the writer's.

## Withholding invalid rows

For a store whose older rows may be invalid, pass a per-source option:

```go
reportRejected := func(ctx context.Context, rejected []config.KeyError) error {
	for _, r := range rejected {
		logger.WarnContext(ctx, "stored setting withheld", slog.String("key", r.Key), slog.Any("error", r.Err))
	}
	return nil
}
settings := config.WithBaseProvider(store, nil, config.WithInvalidEntries(reportRejected))
```

This withholds the source's invalid entries, leaving their lower-precedence
values intact. A provider's entries are its struct sections' fields, checked
field by field; a collection or self-decoding value is one entry. An entry
of `WithBaseEntries` or `WithOverrideEntries` is one stored key.

Entries are judged in the configuration every source makes: the sources
merged in rank order over the defaults, the entries of every source using
the option among them, decoded as `Load` decodes and checked against the
validator's field rules — the default validator's `validate` tags, or
`WithValidator`'s. **An entry is withheld when, beside the entries the
configuration does not fail at, it fails at a key it sets or at a key
holding a value of it that the merge keeps.** A failure at no key, and a
failure at a key that a source not using the option sets above the entries
with nothing of theirs kept beneath it, withholds nothing: the load fails
with it.

- **Where a failure is.** A value that does not decode is at its key, and a
  field rule at its field's. A rule comparing fields (`eqfield`, `ltefield`,
  `required_with`, `eqcsfield`, …) is also at each field its param names,
  never at the struct holding them. A `Validate` method's error, a
  `WithValidator` validator's that holds no field errors, and a failure the
  decoder places beneath a map it decodes whole are at no key.
- **Who is blamed.** A failure at a key is blamed on the entry that set the
  key last: the highest-ranked source to set it, and within a source the
  entry applied last. An entry sets a key when what it merges holds the key,
  or replaces a key holding it whole — a value that is not a map, or a typed
  map or section. An entry whose map merges key by key and holds nothing at
  the key does not: `db: {host: prod-db}` is not blamed for a missing
  `db.password`. A failure at a key is also blamed on each entry beneath it
  whose own key it set last, so stored rows that grow a list past its `max`,
  or a map past its `len`, are judged. An entry the merge cannot set, such
  as `pool[2]` past the next element, is blamed for that.
- **What is withheld.** Each round judges the entries left and tests every
  entry it blames for the first time beside the entries it does not blame.
  An entry blamed there is withheld. One that is not is kept: independently
  valid rows can conflict, and the loader does not choose rows to discard
  to resolve the conflict, so the load fails on it. Rounds repeat until one
  withholds nothing, so an entry left unable to apply by one withheld —
  `pool[2]` once `pool[1]` goes — is found by the next round.

So a value a higher source repairs is no entry's fault, an entry a higher
source sets over is not reported whatever it holds, a lower source's entry
valid beside a higher source's is kept with it, and a valid `cert_file` and
`key_file` pair is kept beside a `min_version` that breaks its `ltefield`
rule, which alone is withheld. Under `max=3`, over two default elements,
entries `pool[2]` and `pool[3]` keep `pool[2]` and withhold `pool[3]`;
two map entries each fitting a `max=2` map beside its default but not
together are both kept, and the load fails on the map's rule.

Entries are judged before secrets, post-load hooks and `Validate` methods,
which run once, in the load. A field rule comparing an entry's key with a
field they fill therefore judges against the value before they fill it, and
a required field they fill blames no entry. Under `WithSkipValidation` only
values that do not decode and entries that cannot be set are blamed.

A load reads every source before it judges any entry, so the callback runs
only once the last source is read: a slow provider delays it, and a source
that fails to read fails the load with nothing reported. The callback
receives sorted key/error pairs on every load, including an empty report;
nil discards reports. Its error fails the load with `ErrSource`.

A judgement merges the sources from the lowest that uses the option up,
decodes the result and runs the field rules. Judging takes one judgement
when it blames no entry and, for k entries it ever blames, at most 2k+1,
however many entries there are: each blamed entry is tested at most once,
and each round but the last withholds at least one, so there are at most k
tests and k+1 rounds. One bad row among a thousand costs three judgements. Each judgement starts from a copy of what lies beneath those
sources and copies the configuration tree once for each source it merges
and once more to decode.

Unknown keys still reach the normal diagnostics, including declared unknown
children of a withheld entry. A `validate` tag the default validator cannot
apply fails the load with `ErrSchema`, whichever entry brings the validator
to it. Read/parser errors and cancellation fail the load, with the cause
the context ended with, and a load whose context has ended reports
nothing. The option applies equally to `WithOverrideProvider`.

## Unknown keys of one source

A store that keeps rows for fields since removed would fail every load
under the strict default. Claim the keys such a source sets that no field
reads, without relaxing the check for every other source:

```go
logUnknown := config.WithUnknownEntries(func(ctx context.Context, unknown []config.UnknownKey) error {
	logger.WarnContext(ctx, "stored settings no field reads", slog.Any("keys", unknown))
	return nil
})
```

Pass it with the source it claims for, as in `WithOverrideEntries(loadSettings, logUnknown)` below.
The keys go to the callback instead of `WithUnknownKeys` or the strict
default: a nil return lets the load go on, an error fails it with
`ErrValidation`, the error kept as its cause, and a nil callback accepts
them silently. It is called at every load and reload that finds any, with
the keys sorted and each one's likely misspelling, and never once the
load's context has ended. `Snapshot.UnknownKeys` lists them beside the
keys the load-wide handler accepts.

A key is unknown exactly as for `WithUnknownKeys`: the decoder leaves it
unused as it decodes the merged sources. A key beneath an interface, one a
`config:",remain"` field collects, and the keys a self-decoding value or a
decode hook reads are not unknown. An entry naming nothing config reads is,
and under `WithInvalidEntries` on the same source so are the keys inside a
withheld entry's value. A key is claimed only when every source that set
any part of it (the key, or a key beneath it) uses the option, a source a
higher one set over and an entry that never merged included, and no
default is there; the highest-ranked of those sources reports it.
Otherwise the key stays with `WithUnknownKeys` or the strict default, so
the same key in a file still fails, beneath the claiming source or above
it.

Finding a key's sources costs no decode: the load looks the key up in what
each source merged and in an index of the keys it set that never merged, a
few lookups per source for each unknown key, as deep as the key. The
option applies to `WithBaseProvider`, `WithOverrideProvider` and both entry
options.

## Stored entries

A settings store keyed in this package's key grammar loads through
`WithBaseEntries` or `WithOverrideEntries`, with no translation between
grammars: `port`, `names["a.b"]` (a map key holding a dot),
`addresses["first"].port`, `pool[1].host`. A dotted provider cannot carry
those keys — `a.b` would nest, `["first"]` is not a segment — and
`NewMapProvider` keeps its own grammar for the stores already written in it.

```go
loadSettings := func(context.Context) (map[string]any, error) { // a settings table
	rows := map[string]any{ // keys as CanonicalKey spells them
		`names["a.b"]`:   "dotted",
		"pool[1].host":   "b.internal",
		"retired_option": true,
	}
	return rows, nil
}
cfg, err := config.Load[AppConfig](ctx,
	config.WithFile(path),
	config.WithOverrideEntries(loadSettings, logUnknown),
)
```

`read` is called with the load's context on every load and reload; what it
returns is copied, a nil map is an empty source, and its error fails the
load with `ErrSource`. The entries load among the base or override
providers in the order added. Each entry is one key set over the sources
merged beneath it, as `DecodeKey` sets one over defaults and in the order
`DecodeEdits` applies a batch. Field names resolve through aliases (the load
warns, as for any source) and letter case; `nil` sets the zero value.
Provenance names the entries only for what they set, and beneath a source
set above them their keys are replaced like any lower source's.

An index is a position in the list beneath the entries as each load merges
it. It sets that element, or appends one immediately after the last, and
leaves the other elements to the sources that set them, so a change to the
lower list takes effect at the next reload and is not reported shadowed.
When the lower list shrinks so an index lies beyond its next element — a
file drops `pool[1]` while an entry sets `pool[2].host` — that entry no
longer applies: the load fails, or `WithInvalidEntries` withholds it. Store
a whole list where the list beneath can change.

| Entry | Load |
|---|---|
| Names nothing config reads; or a key inside its value that no field reads | an unknown key, for the unknown-input handler or the source's `WithUnknownEntries` callback, with the field it most likely misspells |
| Does not parse as a key (`pool[x]`) | fails with a `*KeyError` matching `ErrKey`, quoting the text redacted (`RedactText`): `key "pool[x]" does not parse: selector [x] is neither an index, a quoted map key nor [*]` |
| Holds `[*]`, which names no one value | fails with a `*KeyError` matching `ErrKey`: `key extra[*] is not concrete` |
| One value under two spellings (`port`, `PORT`; a field and its alias) | fails with a `*KeyError` matching `ErrValidation` |
| An index past the next element of the list beneath | fails with a `*KeyError` matching `ErrValidation` |
| A key beneath one set to a value that cannot hold it, or keys selecting both elements and fields of one value | fails with a `*KeyError` matching `ErrValidation` |
| A value its field's `format` or `sep` tag cannot read | fails with a `*KeyError` matching `ErrValidation` |

Every refused entry is named, and every message names keys, cut short
beneath a sensitive container, and never a value. An entry that does not
parse or holds `[*]` is no unknown key, so neither `WithAllowUnknownKeys`
nor the source's `WithUnknownEntries` callback can accept it. Under
`WithInvalidEntries` the refused entries, and the entries the final
configuration fails on as that option judges it, are withheld and reported
instead. The
[settings-store recipe](../examples/cookbook/settingsstore/README.md)
canonicalizes a write's keys, checks the table it makes with the service's
own load, stores it in one serialized transaction and reloads.
