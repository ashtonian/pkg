// Package gowalker is struct-tag plumbing for libraries that their users
// configure by annotating their own structs: configuration loaders, database
// row mappers, CLI flag binders, redactors and validators. It finds a type's
// fields, names them by the library's tag convention, caches what the library
// derives per type, and reads or writes values by name or path. The library
// decides what its tags mean.
//
// The README (https://github.com/ashtonian/pkg/tree/main/gowalker#readme) has
// a quick start and a tour; the recipes
// (https://github.com/ashtonian/pkg/blob/main/gowalker/docs/usage.md) are
// complete programs; the API reference
// (https://github.com/ashtonian/pkg/blob/main/gowalker/docs/api.md) states
// every contract.
//
// # Reading tags
//
// [Compile] compiles a type, without an instance, with the shared [Default]
// engine, which names fields by their Go names. [Schema.Root] lists the
// fields; [Field.Tag] parses one tag in the name,option,option form, and
// [Field.Tags] returns the raw [reflect.StructTag]:
//
//	schema, err := gowalker.Compile[Settings]()
//	if err != nil {
//		return err
//	}
//	for _, field := range schema.Root().Fields() {
//		env, _ := field.Tag("env")
//		text, hasDefault := field.Tags().Lookup("default")
//		// ...
//	}
//
// # Naming conventions
//
// An [Engine] decides which fields exist and what they are called. Create one
// per convention, once, with [MustNew] in a package variable:
//
//   - [WithTaggedFields]("db") selects the fields a tag names explicitly.
//   - [WithJSONFields]("json") names the members encoding/json writes, by its
//     rules.
//   - [WithTaggedFields]("koanf", [UntaggedName](strings.ToLower),
//     [NestedFields]()) builds nested configuration keys.
//   - [WithFieldResolver] takes the library's own [FieldRule] per field, for
//     aliases, option-driven inlining or tag validation.
//
// Under WithTaggedFields and WithJSONFields every named field is a leaf, read
// or replaced whole: [Shape.Fields], [Shape.Match], walks and paths do not
// descend into it. Add [NestedFields] to reach nested sections.
// [WithAtomicImplementers] makes types that decode themselves, such as
// time.Time, leaves under any convention.
//
// # Per-type metadata
//
// [NewTypeCache] shares retained results and errors per type. Concurrent
// misses and types beyond capacity can run the builder repeatedly. A lookup of a
// kept type takes no lock. Keep the cache in a package variable and call
// [TypeCache.For] on the hot path.
//
// # Reading and writing
//
// [Schema.AccessName] returns a cached [Accessor] for one root field;
// [Schema.ResolveText] returns one for a nested path such as "server.port",
// which the caller keeps. [Get], [GetAs] and [Set] are one-call helpers using
// Go field names. A read returns a [Value] whose [State] tells [Present],
// [Nil] and [Missing] apart; GetAs reports Missing as [ErrMissing].
// [Accessor.Locate] hands a decoder the settable location. A failed write
// changes nothing, and allocation and numeric conversion are opt-in:
// [WithPointerAllocation], [WithMapAllocation], [WithCheckedNumbers].
//
// Compile Row for ordinary entity access: reads accept Row or *Row, and
// writes need *Row. Compile *Row when the pointer itself is the root; writes
// then need **Row. Reflected entry points take the exact declared root.
//
// # Walks
//
// [Schema.WalkType] visits the type graph and [Schema.WalkValue] a value's
// locations, each with a path that resolves again after the walk.
// [TypeVisit.Inherited] returns the nearest value of a tag on the route, for
// annotations a section passes down. [Schema.At] gives a nested node, such as
// a collection's element, a schema of its own. Walks have finite budgets and
// support pruning and early stop; change a value's structure after walking
// it.
//
// # Tag checks
//
// Compilation refuses a struct tag [reflect.StructTag] cannot read to its
// end, or that repeats a key ([TagError]). [Shape.MisspeltTagKeys] and
// [MisspeltTagKey] find tag keys that misspell one the library reads, for it
// to refuse them rather than ignore them. [Shape.Declarations] lists every
// declared field with what the view made of it, hidden fields included.
//
// # JSON helpers
//
// [Shape.Match] and [Shape.MatchBytes] return the field encoding/json decodes
// a member name into, and whether the name matched exactly or only by case.
// [Shape.JSONKey], [Shape.IsCanonicalJSONKey] and [Shape.CheckJSONKey] apply
// encoding/json's map-key rules.
//
// # Errors and concurrency
//
// Engine, schema, accessor and walk operations return an [*Error] matching
// one sentinel, such as [ErrSchema] or [ErrPath], for [errors.Is];
// [errors.As] reaches the Error, a [*NameConflict] or a [*TagError]. Error
// text names types, fields and tag keys, never values, map keys, path steps
// or tag values, which can hold secrets. Engines, schemas, type caches and accessors are safe for
// concurrent use and retain metadata, never the values passed to them;
// callers synchronize their own values.
package gowalker
