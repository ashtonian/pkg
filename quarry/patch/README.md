# quarry/patch

JSON Patch and Merge Patch validation, SQL SET compilation, relation membership statements, and patch policy. Parsing checks the schema; application can still fail on runtime paths, tests, copy budgets, or destination constraints.

## Usage and configuration

| Guide | Contents |
|---|---|
| [Validation, typed documents, SQL compilation, and options](../docs/patches.md) | Consumer guide |
| [Relation membership writes](../docs/relations.md#change-membership) | Consumer guide |
| [Junction statements and transaction requirements](../docs/pair-tables.md#update-membership) | Consumer guide |
| [Error catalog](../docs/http-errors.md) | Consumer guide |

patch names no database: every piece of SQL whose form differs between databases is a method of the dialect it compiles for (`SQLDialect`, `RelationDialect`), so a new SQL provider is one type implementing them, in `quarry/filter` beside its read-side SQL (`filter.Dialect`). The set is sealed: both interfaces embed the module's internal dialect kind, and a type outside the module that embeds a built-in dialect to override a method is not a dialect quarry supports ([dialects](../docs/queries.md#configuration)).

Parsers read their limits from `core.ParserConfig`, `MaxDocumentDepth` among them: every value a patch or a create or replace body writes leaves its field's document at most that many levels deep, arrays and objects alike (E2074), since SQLite's JSON functions read no document nested more than 1,000 levels; SQL compilation takes `PatchSQLOption`s ([patch configuration](../docs/patches.md#configuration)) and a policy its `PolicyOption`s ([policy](../docs/patches.md#policy)).

Start with the [runnable package example](../README.md#quick-start). The focused [patch example](example_test.go) is compiled and output-checked in the unit suite.

## API reference

- Schemas: `GeneratePatchSchema[T]`, `GenerateServerPatchSchema[T]` (adds the `quarry:"create"` and `quarry:"server"` fields, for the server's own writes), `GenerateCreateSchema[T]` (a create body's members: the patch fields, the `quarry:"create"` fields and the key columns a client names), `NewPatchSchema`, `PatchSchema` (`AddPath`, `UpdatePath`, `Path` and `Paths`, which return copies, `MaxOperations`, `Clone`), `DefaultMaxOperations`, `PathSchema` (`AllowsOp`, `Nullable`, `RefusesClear`; `EnumValues` and `Bounds` advertise its value tags), `Validator`, `DefaultPatchOps`, `IsValidOp`, `Ops`
- Parsing: `NewParser(schema, cfg)` (`Parse`, `ParseOps`, and `ParseMembers`, the operations of a document written whole, a replace body's members, whose refusals name each member's path and no operation index), `ParseMergePatch(body, schema, cfg)`, `ParseMergePatchMap`, `ParseMergeMembers` (the members of a document written whole, a create body's, read as `ParseMergePatchMap` reads them), `ParsedPatch` (`AuditInfo`, `ParsedFor`: whether a parser validated it against a schema), `PatchOperation`, `RawPatchOp`, `PatchOp` (its `PatchOp*` constants, one per RFC 6902 operation and `array_append`); `ErrUnparsed` for a `ParsedPatch` no parser produced
- Applying to Go values: `NewApplier[T](gen, cfg)` (`Apply`; `CheckSchema`: refuses a schema with a path reaching a field promoted through an unexported embedded pointer, which no patch can write), the Go-value counterpart of `BuildPatchSQL`
- Composed updates, for any store ([composed updates](../docs/patches.md#composed-updates)): `ComposePatch(p, opts...)` (the composition options `WithAutoTimestamp`, `WithAutoTimestampAt`, `WithMonotonicTimestamp` (the later of a time and a step past the row's stamp), `WithAutoTimestampSQL`, `WithIncrement`, `WithSetTimestamp`, `WithSetNull`, `WithTimeFunc`; refuses every patch `BuildPatchSQL` refuses, with the same error), `ComposedPatch` (`Columns`: the SET clause's columns, in order; `Assigns`; `Empty`; `Preconditions`; `RelationOps`; `Touch`: the write of a row whose memberships the patch moves, its stamps and counters alone; `SQL(dialect, opts...)`: rendered for a dialect, with the rendering options `WithStartParam`, `WithTable` and `WithChangePredicate`; `Apply(row)`: applied to one row's stored values, in `core.StorageValue`'s form, as SQLite and PostgreSQL write them), `StoredRow` (a row's stored values by column), `RowWrite` (`Values`: one per column of `Columns`; `Changed`: `WithChangePredicate`'s verdict, compared as values, a document and an array in the forms SQLite's change predicate compares)
- SQL: `BuildPatchSQL` (`ComposePatch`, then `ComposedPatch.SQL`), `SQLDialect` (what a SQL provider implements for a patch: `MarshalValue`, `AssignedParam` (a value written whole, as the table's column takes it: `WithTable` names the table), `ChangedCondition` (a column written whole) and `ChangedDocumentCondition` (a document whose members are written), each one operand a caller may AND or OR, `MergePatch`, `ArrayAppend`, a document member's `MemberDocument`, `SetMember`, `RemoveMember`, `HasMember` and `IsObject`, and `MonotonicStamp` (a `WithMonotonicTimestamp` stamp over the stored one), each returning an error: a `*core.Error` coded `core.CodeOpNotSQLCompilable` refuses what the database cannot write, test or compare, which `BuildPatchSQL` reports as the operation's E2070; `filter.Dialect` is one), `RenderPreconditions`, `Precondition`, `PatchSQLResult` (`Assignments`, `ChangePredicate`), `ColumnAssignment` (`Column`, `Expression`), `PatchSQLOption` (`WithStartParam`, `WithTable`, `WithAutoTimestamp`, `WithAutoTimestampAt`, `WithMonotonicTimestamp`, `WithAutoTimestampSQL`, `WithIncrement`, `WithSetTimestamp`, `WithSetNull`, `WithTimeFunc`, `WithChangePredicate`)
- Relations: `RelationPatchOp` (`Values`: a target key per value, a `core.Key` for a key of several columns), `RelationVerb` (`RelationVerb*`: add, remove, replace), `RenderRelationOp` (the selected owner keys as `[]core.Key`; a target key above int64 is `core.ErrIntegerBeyondStorage`, which `BuildPatchSQL` and `ComposePatch` answer with E2077 on the operation's path, written for a `RelationDialect`, which `filter.Dialect` is, an `SQLDialect` with `KeyIn`, `KeyOperand`, `EquatedKey`, `RelationRows` and `RelationPairRows`: owner and target keys bind as one set each, every column compared as a filter compares its type (`RelationSchema.SourceTypes`, `TargetTypes`), a pair table's column and its target's key read as the dialect equates them (a `CITEXT` key against a `STRING` one as a `STRING` on CockroachDB), and an insert skips a pair the table holds under another spelling, a decimal `"1.50"` in a text column for `1.5`), `RenderRelationOpOptions` (`Owner` / `RelationOwner` and `TargetVisible`: guarded statements for a relation with a target table; `RelationOwner.Key` lists the owner's key columns), `RelationPairs` and `RenderRelationPairs` (a create's pairs of one relation, each owner with targets of its own, written in one statement whose pairs bind as one set), `RenderedRelationStatement`, `RelationPath` (a membership path from its relation and the target key's columns), `RelationKey` (a target key column's Go type and wire form; a key of several columns takes each key as an array of a value per column, in key order)
- Policy: `NewPatchPolicyConstraints` (`ForbidPaths`, `ConstrainValues`, `ValidateWith`: `PolicyOption`), `PatchPolicyConstraints`, `ValueConstraint`, `PatchValidator` (`func(op *PatchOperation) error`: a check of one operation, closing over the application's identity of the caller when it is a request's), `ApplyPolicy` (a policy, then a request's validators), `PatchPolicyFromWritableFields`
- Errors: `ECode*` (aliases of `core.Code*`, each code's one definition), `Codes`, `ErrSQLColumnMissing` (a schema path with no column, the server's: not a `core.Error`), `ErrRemoveNeedsNull` (`GeneratePatchSchema`: a field whose `patch_ops` name `remove` while its type holds no NULL); `ConstraintError` (`Constraint`, `Limit`: a declared constraint's E2077 cause), `NewConstraintError`; the `Details` keys `DetailValueCount` and `DetailValueLimit` (E2119), and `DetailFailureCount` (an operation's failure total, on its first error when it reports only the first 10)

## Code map

| File | Responsibility |
|------|----------------|
| `doc.go` | Package documentation |
| `input.go` | `Input`, `Prepare` and `Merge` validate an encoded merge document at its destination |
| `patch.go` | `Parser` — RFC 6902 validation and value normalization; an add at a native array's end (`/tags/-`) held to the array's element as its `array_append` (`arrayEnd`) |
| `document.go` | The two forms an operation's value is held in (normalized to its Go type, or the decoded JSON document) and their ownership: a value is the operation's own, copied from the caller's and bounded at `maxDocumentDepth`; an untyped array path's elements; a value's nesting as JSON writes it (`documentWithin`) |
| `merge.go` | `ParseMergePatch` — RFC 7396 |
| `apply.go` | `Applier` — a parsed patch applied to a Go value: direct field sets, or T's JSON document, applied over a `reflect.Value` by the non-generic `applier`, so each patched type compiles only the conversion from and to `T`, written to a working copy that copies each embedded parent before writing through it; `CheckSchema` refuses a path through an unexported embedded pointer, whose parent the copy can neither allocate nor copy; `ErrUnparsed` |
| `apply_jsonpatch.go` | RFC 6902 runs through json-patch with one copy budget, and its empty-key escape |
| `schema.go` | `PatchOp` and the operation set, `PatchSchema` and its versioned path set, `PathSchema`, `PatchOperation`, `ParsedPatch` |
| `generate.go` | Schema generation from struct tags, refusing a patch or server field promoted through an unexported embedded pointer, or whose type holds a document member promoted so; default operations |
| `validate.go` | The value check both wire formats run (`valueChecker.check`): operation, nullability, normalization, document depth (`documentDepth`, `core.ParserConfig.MaxDocumentDepth`), validators, element counts; past the operation (`checkValue`), the check an appended element passes (`appendedElement`); `Validator`, `ConstraintError` |
| `validators.go` | Path validators from value tags: `enum`, `minlen` / `maxlen`, `min` / `max`, per element on an array path (`minitems` / `maxitems` count an array set whole: `checkItems` in `patch.go`) |
| `compose.go` | `ComposePatch` — each column's operations folded in first-touched order (the last whole write the base and later appends onto it, an add at a native array's end among them, a merge, member writes over the stored document with their RFC 6902 preconditions settled from the patch's own operations or left to the row), server columns dropped, relation operations, the stamp and counters; every refusal `BuildPatchSQL` makes |
| `compose_apply.go` | `ComposedPatch.Apply` — the composed update applied to a row's stored values as the SQL writes them, its preconditions checked in patch order, and its change verdict compared as values |
| `sql.go` | `BuildPatchSQL` and `ComposedPatch.SQL` — a composed update rendered for a dialect: each column's SET expression, merge and append SQL, member writes through the dialect's member methods (`jsonb_set`/`#-`, `json_set`/`json_remove`), the change predicate (`WithChangePredicate`), each value written whole bound as the table `WithTable` names takes it (`AssignedParam`); `SQLDialect`, the write SQL a provider implements |
| `sql_member.go` | Document members: the path checks (a native array's element other than an add at its end, a name that reads as an array index, a member of a type that codes itself), their preconditions (`Precondition`, `RenderPreconditions`) and a member's read and write on a decoded document |
| `relation_sql.go` | Relation statements: one delete and one insert builder, owners and values each one set parameter compared by type (`RelationDialect.KeyIn`) and normalized by the one key rule (`core.NormalizeKey`), an insert without a target table reading the rows the dialect renders (`RelationDialect.RelationRows`), the held-pair guard for columns whose stored form is not their value, junction tenancy and target visibility |
| `policy.go` | Patch policy and value constraints, judged by what operations write (`writes.go`) |
| `pattern.go` | Path patterns: token check, matching (`*` one token, `**` zero or more), specificity order |
| `typed_json.go` | A merge patch's document values checked and normalized against the Go type of the member they write, map keys decoded and named as encoding/json does; a JSON Patch member's name and value held to that type (`checkDocumentMember`) |
| `writes.go` | The paths an operation writes and reads, and the members a written value holds |
| `errors.go` | E-codes |

## Build, run and test

From the module directory (`quarry/`):

```bash
go test -tags=unit ./patch/...           # validation, typed apply, policy, SQL compilation, Apply's edge cases; the patch example
QUARRY_POSTGRES_DSN=postgres://… go test -tags=integration -count=1 ./patch/...    # compiled patches executed on PostgreSQL
go test -tags=integration -count=1 -run 'TestCorpus/ComposedPatch' ./quarrysql/    # Apply against SQLite's UPDATE; ./quarrypgx/ with QUARRY_POSTGRES_DSN for PostgreSQL's
```

## Operations

patch validates operations and compiles them to SQL; it runs no statement and has no health check, metrics or logs of its own. Its failures:

- A `*core.Error` is the request's fault: an invalid operation or value (E2064–E2077), a policy refusal (E2084, E2085), a relation value it cannot take (E2118, E2119), and from SQL compilation a test or transfer it cannot render (E2068, E2070, E2117), including what the dialect refuses to write, test or compare (E2070, its path the operation's) or a document-member operation the patch's own operations make fail (E2077). Joined failures name each member's JSON Pointer ([errors](../docs/http-errors.md#error-codes)).
- `ErrUnparsed` is the server's: a `ParsedPatch` no parser produced reached a compiler. `ErrSQLColumnMissing` is the schema's: a path with no SQL column.
- `ComposedPatch.Apply` returns a precondition's E2077 for a row the patch does not apply to. Its other errors are the server's: a stamp of a SQL expression (compose with `WithAutoTimestamp` for a store that applies the patch itself), a counter at `math.MaxInt64`, or a stored value that is not of its column's type (a document or array that is not JSON text or not valid UTF-8, a counter that is not an integer), which means the store holds a value in a form other than `core.StorageValue`'s.
- A patch is bounded by `MaxOperations` (`DefaultMaxOperations`), a document's members (`ParseMembers`, `ParseMergeMembers`) by its schema alone, a relation operation by `MaxRelationValues` (`DefaultMaxRelationValues`), every written value by `MaxDocumentDepth` and typed copies by `MaxPatchCopyBytes` ([patch configuration](../docs/patches.md#configuration)).
- An E2074 on a value whose path is a whole field (`/attrs`) is `MaxDocumentDepth`: the value nests deeper than the bound once placed at the field. If a legitimate client hits it, raise `core.WithMaxDocumentDepth` (at most 1,000). An E2074 from `BuildPatchSQL` on SQLite wrapping `core.ErrDocumentBeyondStorage` means a parser was built directly with a `MaxDocumentDepth` above 1,000: build it from a validated configuration.

## Security

A path is checked against the schema before anything compiles, and a request's path text is never used as an identifier. Policy (`ForbidPaths`, `ConstrainValues`, `ValidateWith`, and a request's validators through `ApplyPolicy`) judges every path an operation writes, a `move`'s source included; forbid the system columns a client must not write, such as the tenant. Membership writes pair an owner only with targets the request may relate. See [policy](../docs/patches.md#policy) and [trust boundaries](../docs/operations.md#trust-boundaries).

## Dependencies

- *Imports*: `quarry/core`, `quarry/internal/{canonical,dialect,jsonmerge}`, `gowalker` (type text in errors), `jsonvalue` (declared JSON columns decode as rows scan them), `github.com/evanphx/json-patch/v5` (RFC 6902 application)
- *Imported by*: `quarry`, the example server, and servers that apply patches themselves
- *Package boundary*: standalone Quarry module

## References

[Package overview](../README.md) · [Integration recipes](../docs/integrations.md)
