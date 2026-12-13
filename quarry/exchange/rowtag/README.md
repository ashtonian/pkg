# quarry/exchange/rowtag

The taggers [`quarry/exchange`](../README.md) names rows' states with, for `ETag`, conditional GETs and conditional writes (`exchange.WithTagger`): `Version`, from the column that counts a row's writes, and `Digest`, a hash of everything the row's state holds. An application that already versions or tags its rows writes its own `exchange.Tagger` instead, so the tags its clients and caches hold stay valid.

## Quick Start

```go
products := quarry.MustDefine[Product]("products", quarry.VersionColumn("version"))
res, err := products.Bind(provider)
// …
byVersion, err := rowtag.Version(res) // reads nothing beside the row
// …
byDigest, err := rowtag.Digest(res) // reads each Writable relation's keys too
// …
routes, err := exchange.Routes(res, scopeOf, exchange.WithTagger(byVersion))
```

## Choosing one

- **`Version`** names a row by its version column (`quarry.VersionColumn`) in decimal. Every write that changes the row, its memberships of `Writable` relations included, moves it, so it reads nothing beside the row's columns: a write's answer is tagged from the row it returned, with no read. A key deleted and created again starts again at 1, so a tag of the row the key held before matches the new row's. Where keys are reused, tag with `Digest`.
- **`Digest`** names a row by SHA-256, cut to 128 bits and written in unpadded base64url, of the read columns that encode as JSON members and lack the `quarry:"server"` tag (`quarry.Resource.AppendState`) and of the sorted related keys of each `Writable` many-to-many the scope may relate. It needs no version column. It reads each `Writable` relation's keys beside the row (`quarry.IncludeKeys`). A recreated row with identical covered values and keys gets the same tag. Two reads of one state name it alike on every provider. The encoding the digest covers may change in any release, which changes every tag once: clients holding a tag read the row again.

## Configuration

`Digest` takes `...DigestOption`; `Version` takes none.

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithMaxKeys(n)` | `int` | `DefaultMaxKeys` (10000) | The related keys of each `Writable` relation `Digest` reads for one row, which bounds what tagging one row costs. A row that relates more has no tag (`exchange.ErrNoTag`): its answers send no `ETag`, and `If-Match` holds for it only as `*`. Below 1 is refused |

## API Reference

- `Version[T](res *quarry.Resource[T]) (*VersionTagger[T], error)` — the version tagger. A resource without a version column is refused.
- `Digest[T](res *quarry.Resource[T], opts ...DigestOption) (*DigestTagger[T], error)` — the digest tagger. A `Writable` relation `quarry.IncludeKeys` cannot read (`Resource.CheckIncludeKeys`: one that does not correlate on the owner's key) is refused; one clients may not include (`Includable`) is read all the same.
- `(*VersionTagger[T]).Reads`, `(*DigestTagger[T]).Reads` — the get options a row is read with for `Tag`: none for `Version`, `quarry.IncludeKeys` of each `Writable` relation for `Digest`.
- `(*VersionTagger[T]).Tag`, `(*DigestTagger[T]).Tag` — a row's tag: text an entity-tag holds, which exchange quotes. `Digest`'s is `exchange.ErrNoTag` for a row a relation's keys were cut from at the cap.
- `DigestOption`, `WithMaxKeys`, `DefaultMaxKeys` — [configuration](#configuration).

## External Dependencies

None at runtime: the quarry module and the standard library (`crypto/sha256`).

## Build, Run, Test

```sh
go test -tags=integration -run 'TestCorpus/(RowTags|Conditional|SDKWire)' ./quarry/quarrysql   # and ./quarry/quarrymem, quarrypgx, quarrycrdb
```

The corpus holds both taggers to the state they name on every engine (`internal/corpus/conditional.go`): a column write and a membership change each give another tag, a read of one state the same one, and a row past `WithMaxKeys` none. One stored state has one digest on every engine (`g1Digest`). A row changed and changed back has its first digest again, unless it keeps a version column, which is part of its state. Scopes whose policies admit different targets of a policy-scoped relation give one row different digests, and a scope with no policy for those targets gets none. The recorded exchanges of `testdata/sdk_wire.json` are tagged by `Digest`, so every engine gives the same tags byte for byte.

## Operations

- **Every `If-Match` fails after an upgrade**: `Digest`'s encoding changed with the release, so every tag changed once. Clients read the row again; nothing is lost, since a refused write wrote nothing.
- **A row's answers carry no `ETag`**: it relates more keys of a `Writable` relation than `WithMaxKeys`. Raise the cap, or tag with `Version`.
- **A `Version` tag matches a row the client never read**: the key was deleted and created again, and the new row's version reached the old one's. Tag with `Digest` where keys are reused.
- **Tagging is slow on rows with large memberships**: `Digest` reads every related key of each `Writable` relation per tag. Lower `WithMaxKeys`, or tag with `Version`, which reads nothing.

## Security

A change confined to fields marked `quarry:"server"` or `json:"-"` leaves the digest unchanged. A matching `If-Match` still permits a write and `If-None-Match` can still yield 304. The server tag restricts writes, so a response can still expose that field. Omit it from the response or use `Version` or a custom tagger when such a change must invalidate a cached representation or a conditional write. An ordinary read-only column such as an update timestamp still contributes to the digest.

## Code Map

| File | Responsibility |
|------|----------------|
| `rowtag.go` | `Version`, `Digest`, their taggers, `WithMaxKeys`, `DefaultMaxKeys`: the state each covers, its encoding, the key cap |

## Dependencies

- *Imports*: `quarry`, `quarry/exchange`, standard library
- *Imported by*: the corpus (`internal/corpus`)
- *Package boundary*: the quarry module

## References

- [exchange](../README.md) · RFC 9110 §8.8.3 (ETag), §13 (conditional requests)
