# Scope

[gowalker](../README.md) · [Guides](../README.md#guides) · [API reference](api.md)

Gowalker is for libraries whose users configure them with struct tags: it
discovers fields, names them by your tag convention, caches what you derive per
type, and reads or writes values. Use it when several operations need to agree
on field names, nested locations and traversal. Your library defines what the
tags and fields mean.

Gowalker requires Go 1.27 and uses only the standard library. Its generic methods
provide typed entry points; paths and assignments are still checked at runtime.

## Supported operations

| Operation | What it provides |
|---|---|
| Read annotations | Parsed `name,options` tags or raw struct tags, absent and empty kept distinct; no value instance required |
| Name fields by tag | `db`-, `json`- and `koanf`-style conventions: untagged fallback names, embedded promotion, nested sections |
| Cache your metadata | Share retained results and errors across goroutines [within the cache bounds](api.md#per-type-metadata) |
| Inherit annotations | The nearest tag on a field's route, for section-wide settings |
| Inspect types | Exact declared types, raw struct fields, pointer/element/key relationships, and recursive type graphs |
| Define visible fields | Names, aliases, skip/inline rules, field-specific or type-wide leaves, exact/case-fold matching, and collision errors |
| Check JSON map keys | The key `encoding/json` reads a member name into, the name it writes back, and the key types it refuses |
| Resolve locations | Concrete field, map-key, index and dereference steps; a text subset; an empty path for the root |
| Read | Borrowed values with distinct present, nil and missing states; optional typed results |
| Write | Go-assignable values, optional lossless numeric conversion, explicit pointer/map allocation, map/interface writeback, existing index replacement, and the settable location for a caller's own decoder |
| Walk | Type or value traversal with pruning, stop, errors, recursion/cycle events, ordering and finite limits |
| Reuse metadata | Concurrent schema/accessor reuse, bounded engine caches and cached accessors for visible root fields |

All Go kinds can be described. Functions, channels and unsafe pointers are
leaves: gowalker does not call functions, operate channels or follow unsafe
pointers. Private fields remain unavailable through normal accessors.

## What consumers implement

Gowalker reads annotations without interpreting their values.
`WithTaggedFields` covers the common naming conventions; custom resolvers cover
the rest, such as aliases or option-driven inlining. `WithJSONFields`
reproduces `encoding/json`'s naming, embedded-struct promotion and tie rules,
so the fields it lists are the members `encoding/json` writes. Naming fields
like a codec does not implement that codec: omission, encoding, decoding and
marshalers stay with it.

| Consumer | Keeps responsibility for |
|---|---|
| Configuration library | Sources and precedence, defaults, decoding, validation, redaction, secrets and reload behavior |
| Database library | Columns and keys, SQL NULL, scanning, driver values and transactions |
| Serializer | Encoding, omission and custom marshalers; embedding rules other than `encoding/json`'s |
| Comparison or patch library | Equality, operators, matching and multi-value failure behavior |

Consumers can associate their own metadata with field handles. Gowalker does
not need to know whether a field is a secret, a primary key or a required option.
Small isolated uses of reflection, such as checking one type or allocating a
value, do not need to route through gowalker.

## Operations not provided

- Cloning, type-to-type mapping, projection or structural diff.
- Slice growth or append, map deletion, wildcard selection or batch transactions.
- Address-to-path lookup, source AST inspection or code generation.
- Implicit pointer/map allocation, string decoding or lossy numeric coercion.
- Private-field access, automatic object locking or snapshots of mutable data.

These limits keep shared structural behavior independent of consumer semantics.
The module does not promise compatibility with a codec merely because its tags
can be read.

## Failure and resource limits

Unknown fields, incompatible roots/keys, inaccessible values, invalid indexes,
ambiguous names and exceeded budgets return errors. A missing map entry or nil
ancestor is a successful `Get` with state `Missing`; `GetAs[T]` reports
`ErrMissing` for that same location. A reached nil value is distinct from both.

A failed core write leaves storage and optional allocations unchanged. Writes
through existing references update shared storage; explicitly replacing a
terminal pointer, map or slice can replace that reference. These guarantees
apply to one operation and do not undo user callback side effects. Callers
synchronize live values and avoid structural changes during a walk.

Compilation, paths and walks have separate finite budgets. Engine caches retain
a bounded number of roots, rather than a fixed number of bytes. See the
[budget table](api.md#resource-budgets) for defaults and counting rules, and
[performance](performance.md) for allocation measurements.
