# gowalker

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/gowalker.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/gowalker) · [Changelog](CHANGELOG.md)

Struct-tag plumbing for Go libraries that their users configure by annotating
their own structs: configuration loaders, database row mappers, CLI flag
binders, redactors, validators. Gowalker finds the fields, applies your tag
naming convention, caches what your library derives per type, and reads or
writes values by name. Your library decides what the tags mean.

Go 1.27+ · standard library only · MIT

## Install

```sh
go get github.com/ashtonian/pkg/gowalker@latest
```

## When to use it

Use gowalker when your library:

- reads its own struct tags, such as `env:"PORT"`, `db:"id,pk"` or `reload:"hot"`,
  from types your users write;
- needs the same field list in several places — loading, help text, validation,
  printing — and those places must agree on names;
- reads or writes the same field across many values;
- has to handle nested sections, embedded structs, pointers, or a tag on a
  section that applies to everything inside it.

Skip it when you are encoding or decoding a format (use `encoding/json` and
friends), when application code reads one tag of one known struct once
(`reflect.TypeFor[T]().FieldByName` is enough), or when you need deep copy,
diff, or struct-to-struct mapping, which gowalker does not provide.

## Quick start: read your tags

No setup is needed for Go field names: `gowalker.Compile` uses a shared,
cached default engine. This program lists what a configuration library would
read from its users' settings struct:

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Settings struct {
	Port  int    `env:"PORT" default:"8080"`
	Label string `env:"LABEL" default:""`
	Debug bool   `env:"DEBUG"`
}

func main() {
	schema, err := gowalker.Compile[Settings]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		env, _ := field.Tag("env")
		text, hasDefault := field.Tags().Lookup("default")
		fmt.Printf("%s %s env=%s default=%q hasDefault=%t\n",
			field.Name(), field.Type(), env.Name, text, hasDefault)
	}
}
```

Output:

```text
Port int env=PORT default="8080" hasDefault=true
Label string env=LABEL default="" hasDefault=true
Debug bool env=DEBUG default="" hasDefault=false
```

`Field.Tag("env")` parses the common `name,option,option` form; `Tags()` is the
raw `reflect.StructTag`, whose `Lookup` tells an explicit empty default from no
default at all. Applying defaults and reading the environment stay in your library.

Compilation refuses a struct tag `reflect.StructTag` cannot read to its end, or
one that repeats a key. To refuse a misspelt key such as `defualt:"4"` instead
of ignoring it, see
[Refuse misspelt tag keys](docs/usage.md#refuse-misspelt-tag-keys).

## Guides

| Start here when you want to… | Guide |
|---|---|
| Copy a complete program for a job: per-type metadata, naming conventions, nested sections, inherited tags, nil and errors, writes, walks | [Recipes](docs/usage.md) |
| Check a method's inputs, results, errors or ownership rules | [API reference](docs/api.md) |
| Understand what is compiled, cached and reused | [How it works](docs/architecture.md) |
| Decide which behaviour belongs in your library | [Scope](docs/scope.md) |
| Avoid repeated work and understand allocation costs | [Performance](docs/performance.md) |

The [examples](example_test.go) run as tests and appear on
[pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/gowalker#pkg-examples).

## Pick a naming convention

The engine decides which fields exist and what they are called. Create one per
convention, once, in a package variable:

| Your users write | Engine |
|---|---|
| Go field names; tags are only annotations | none: use `gowalker.Compile[T]()` |
| `db:"id"`: only explicitly named fields, each a leaf | `gowalker.MustNew(gowalker.WithTaggedFields("db"))` |
| `json:"id,omitempty"`: the members `encoding/json` writes, named by its rules ([all of them](docs/api.md#tags-and-naming-conventions)) | `MustNew(WithJSONFields("json"))`; add `NestedFields()` to reach, match or walk nested objects, and `DropTies()` to drop tied fields as `encoding/json` does |
| `koanf:"port"`: untagged fields are lowercased, sections nest | `WithTaggedFields("koanf", UntaggedName(strings.ToLower), NestedFields())` |
| Aliases, option-driven inlining such as `,squash`, or tag validation | `WithFieldResolver(func(reflect.StructField) (FieldRule, error))` |

Fields whose types decode themselves, such as `time.Time` or a `sql.Scanner`,
should be leaves: add
`WithAtomicImplementers(reflect.TypeFor[encoding.TextUnmarshaler](),
reflect.TypeFor[sql.Scanner]())`. Two fields claiming one name fail compilation
with an error naming both.

## The pieces

| Call | Returns | Keep it for | Recipe |
|---|---|---|---|
| `gowalker.Compile[T]()` or `engine.Compile[T]()` | `*Schema`, cached by the engine | Every use of `T` | [Quick start](#quick-start-read-your-tags) |
| `schema.Root().Fields()` | `[]*Field`: `Name`, `Type`, `Tag(key)`, `Tags`, `Index`; `GoSelector` (`Audit.ID`) to name one in your errors; `Ordinal`, its place, with `NumFields` | Building your metadata; per-field state in a slice, such as the members a decoder has met | [Naming conventions](docs/usage.md#follow-a-naming-convention) |
| `schema.Root().Match(name)` | The field `encoding/json` decodes a member named `name` into, and whether it matched exactly or only by case (`ExactMatch`, `FoldedMatch`, `NoMatch`); `MatchBytes` for a decoder's bytes | Telling a member spelled in another case from an unknown one | [Matching member names](docs/api.md#matching-member-names) |
| `shape.JSONKey(name)`, `IsCanonicalJSONKey(name)`, `CheckJSONKey()` | The key `encoding/json` reads a member name into for a map keyed by the shape's type, the name it writes back, and whether it refuses the type as a key | Checking that a document spells each map key as `encoding/json` writes it | [JSON map keys](docs/usage.md#check-json-map-keys) |
| `schema.Root().Declarations()`, `MisspeltTagKeys(known)` | Every declared field with what the view made of it: named, unnamed, shadowed, tied, skipped; each tag key that misspells one of yours | Checking your tags on every field; reading fields the view hides, with `KeepHidden`; refusing a field behind an unexported embedded pointer, which no write can allocate (`UnallocatableParent`) | [Misspelt keys](docs/usage.md#refuse-misspelt-tag-keys) |
| `gowalker.NewTypeCache(engine, build)` | Your per-type metadata, shared while retained | Your library's hot path | [Per-type metadata](docs/usage.md#cache-per-type-metadata) |
| `schema.AccessName(name)` | `*Accessor`, cached by the schema | Reading or writing one field across many values | [Per-type metadata](docs/usage.md#cache-per-type-metadata) |
| `schema.ResolveText("server.port")` | `*Accessor`, not cached | Nested locations; keep it yourself | [Nested sections](docs/usage.md#nested-sections-and-paths) |
| `schema.WalkType(visit)` | Every field and nested type, with `Inherited(tag)`; with `WithDeclaredView()`, every named declaration, inline owners and fields that lost their name included | Catalogs, section-wide annotations, checking your tags along every route | [Section tags](docs/usage.md#tags-a-section-passes-down) |
| `schema.WalkValue(root, visit)` | Every value, with a path to resolve again | Redacting, collecting or rewriting values | [Walk a value](docs/usage.md#walk-a-whole-value) |
| `schema.At(shape)` | The `*Schema` of a node of the compiled graph, such as a collection's element, cached per node | Accessors relative to a nested value in hand, without compiling its type again | [Element in hand](docs/usage.md#fields-of-an-element-in-hand) |
| `gowalker.Get`, `GetAs`, `Set` | One read or write using Go names | Occasional access | [Zero, nil and missing](docs/usage.md#zero-nil-and-missing) |

Engines, schemas, caches and accessors are safe to share across goroutines.
Synchronize your own values: gowalker does not lock them.
[Security](#security) says what each retains.

## Terms

- **Leaf**: a value read or replaced whole; paths and walks do not descend
  into it. The API calls it *atomic* (`WithAtomicType`, `FieldRule.Atomic`,
  `Shape.Atomic`), meaning traversal, not synchronization. Each
  `WithTaggedFields` or `WithJSONFields` field is a leaf unless `NestedFields`
  is set; `WithAtomicType` and `WithAtomicImplementers` make whole types
  leaves. `WithJSONFields` still promotes an embedded leaf's fields, as
  `encoding/json` writes them.
- **Inline** / **promote**: expose an embedded struct's fields as if they were
  declared on the outer struct.
- **Present**, **Nil**, **Missing**: a read reached a value (zero included), reached
  a nil, or could not reach the location (absent map entry, nil parent).
- **Route**: the fields from the root to a visited type, used to find tags a
  section passes down to its fields.

## Configuration

An engine is configured once, by options to `New` or `MustNew`; it has no
other settings and reads no environment.

| Option | Default | Effect |
|---|---|---|
| `WithTaggedFields(key, ...TagOption)` | Go field names | Names fields by a tag; `UntaggedName`, `PromoteEmbedded`, `DashCommaName`, `KeepHidden`, `ValidName` and `NestedFields` adjust it |
| `WithJSONFields(key, ...TagOption)` | Go field names | `encoding/json`'s names under `key`; implies `ResolveByDepth` |
| `WithFieldResolver(fn)` | Go field names | Your own `FieldRule` per field |
| `WithCaseFoldNames()` | Exact matching | Lookup and collisions under Unicode simple folding |
| `ResolveByDepth()` | Every collision fails | The shallowest claim wins, then an explicit name |
| `DropTies()` | A remaining tie fails | Every tied field is dropped; requires `ResolveByDepth` or `WithJSONFields` |
| `WithAtomicType(fn)`, `WithAtomicImplementers(ifaces...)` | None | Types treated as leaves |
| `WithCacheCapacity(n)` | 256 | Root schemas retained; 0 retains none |
| `WithUnboundedCache()` | Off | Retains every type |
| `WithOnUncached(fn)` | None | Calls `fn` with each type a full cache did not keep |
| `WithLimits(Limits)` | `DefaultLimits()`: 4096 types, 65536 fields, depth 128, 256 path steps | Compilation and access budgets |

Walks take `WithWalkLimits` (default depth 128, 100000 nodes),
`WithLeaveEvents`, `WithUnorderedMaps`, `WithMapKeyOrder` and, for type walks,
`WithDeclaredView`; writes take `WithPointerAllocation`, `WithMapAllocation`
and `WithCheckedNumbers`. The [API reference](docs/api.md) defines each one.

## Operations

Gowalker is a library: it logs nothing, exports no metrics and starts no
goroutines. What an owner can observe:

- `Engine.CacheStats()` and `TypeCache.CacheStats()`. A rising `Uncached` means
  a type compiles, or its metadata builds, on every call: raise the capacity or
  use `WithUnboundedCache` (see [choosing a cache bound](docs/performance.md#choosing-a-cache-bound)).
  `WithOnUncached` reports each such type as it happens, to log or count.
- Compilation, reads, writes and walks fail with a `*gowalker.Error` matching
  one sentinel (`ErrSchema`, `ErrPath`, `ErrType`, `ErrLimit` and the others in
  the [API reference](docs/api.md#results-and-errors)), with the operation, the
  type, the path and the failing step. Compilation errors name the declaring
  type and field: a malformed or repeated struct tag (`*TagError`), two fields
  claiming one name (`*NameConflict`), or a name `ValidName` refuses. A
  `FieldResolver`'s error is kept as its own text, so the resolver names the
  field.
- Some calls return other errors: `TagKeys` a bare `*TagError`;
  `TypeCache.Get` and `For` your build function's error as it returned it;
  `path.Parse` and `Path.MarshalText` the `path` package's `ErrSyntax`,
  `ErrUnrepresentable` and `ErrLimit`. `MustNew` panics on an invalid option,
  and `NewTypeCache` on a nil engine or build function.
- `ErrPath` on a nested path such as `server.port` under `WithTaggedFields` or
  `WithJSONFields`: the section is a leaf. Add `NestedFields()` to the engine.
- `ErrLimit` means a type or path exceeded `Limits` or a walk exceeded
  `WalkLimits`; the budgets bound work, not time or bytes.

## Security

- Gowalker reads and writes exported fields only, through `reflect`'s safe API.
  It never imports `unsafe` and cannot read or allocate private fields, which
  keeps a caller from reaching storage the type's package hid. The unexported
  embedded struct `WithJSONFields` names, as `encoding/json` writes it, is a
  field whose value reads and writes return `ErrAccess`; only its exported
  fields are reachable.
- Error text names operations, Go types, field names and tag keys, which come
  from declarations, and a name a tag gives a field, as a name conflict
  reports it. It never includes values, map keys or path steps, which can be
  caller data, nor any other tag value, which can hold a secret such as a
  default password: an unnamed struct type is printed without its tags, in a
  generic type's arguments too, and `TypeText(t)` prints a type that way for
  your own errors. Read `Error.Path` and `Error.Step` to show a location, and
  `Error.Type` or `TagError.Tag` to show a tag, under your own policy.
- Text paths from untrusted input are bounded: `path.Parse` refuses input over
  65536 bytes and resolution refuses more than `MaxPathSteps` steps. Walks of
  untrusted values stop at `WalkLimits`; compilation of a hostile type stops at
  `Limits`.
- Engines, schemas, caches and accessors retain metadata only. An accessor
  retains the map keys of its own path, and nothing retains the values you
  pass.

## Dependencies

The standard library only, Go 1.27 or later. There are no external services.

## Build and test

From the repository root: `make test-gowalker` runs the race tests, `make lint`
vets and lints every published module, and `make gowalker-release-check` builds the
module from its release archive, runs its tests there, and runs the quick start
above and every program in the [usage guide](docs/usage.md) against their
printed output.

## Code map

| File | Responsibility |
|---|---|
| `engine.go` | `Engine`, options, limits, the schema cache and `CacheStats` |
| `tags.go` | Tag parsing, `TagKeys`, `WithTaggedFields` and `WithJSONFields`; `MisspeltTagKey`: the known tag key a misspelt one means; `Shape.MisspeltTagKeys` and `TagMisspelling`: every misspelling a struct's declarations carry |
| `shape.go` | Compilation: the raw type graph, field rules, inlining, name resolution, the view pass and `Declarations` |
| `json.go` | JSON map-key rules: `Shape.JSONKey`, `IsCanonicalJSONKey` and `CheckJSONKey`; the methods `encoding/json` calls on a type that codes itself, matched without importing `encoding/json/v2`, and the unexported embedded structs `WithJSONFields` drops for them |
| `json_go127.go`, `json_go128.go` | The `encoding/json` rules Go 1.27 and Go 1.28 differ on, one release's in each file; a build constraint takes the file of the Go that compiles the package |
| `schema.go` | `Schema`, `At`, path resolution and cached root-field accessors |
| `route.go` | Static routes for paths of struct fields and pointers |
| `access.go` | Reads and value states |
| `write.go` | Writes, allocation, `Locate` and checked numeric assignment |
| `walk.go` | Type and value walks |
| `cache.go` | `TypeCache` for your per-type metadata, and the bounded, write-once map behind it, the schema cache and the root-field accessors, read without a lock |
| `errors.go` | `Error`, sentinels and `NameConflict` |
| `path/` | Typed paths and their text grammar |

## License

[MIT](LICENSE).
