# Patches and JSON documents

[Package overview](../README.md)

## Choose the operation

```go
parsed, err := products.ParsePatch(body)                      // RFC 6902 JSON Patch
parsed, err := products.ParseMergePatch(body)                 // RFC 7396 JSON Merge Patch
updated, err := products.ApplyValidatedPatch(parsed, current) // apply to a Go value (patch.Applier)
set, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
update, err := patch.ComposePatch(parsed)                     // the update for any store: SQL, or Apply to stored values
res, err := products.Update(ctx, parsed, quarry.ByID(id), scope)  // the scoped UPDATE, run on the provider
plan, err := products.BuildUpdate(parsed, quarry.ByID(id), scope)   // its statements, not run
```

A field tagged `quarry:"server"` is a column only the server sets — a credential's fingerprint, a flag the issuer flips. `ParseMergePatch` refuses it, so no request body reaches it; `products.ParseServerMergePatch(body)` admits it alongside the patchable fields, for the server's own writes, and the result applies through `ApplyValidatedPatch` and `BuildPatchSQL` like any patch. A server field the field-name tag hides (`json:"-"`) is addressed by its column.

`BuildPatchSQL` folds each column's ordered operations into one expression; merge-patch objects merge into the stored document (nested nulls delete keys, siblings survive); `add`, `replace` and `remove` on a member of a JSON document write that member of the stored document (siblings survive) under RFC 6902's preconditions; `array_append`, and an `add` at a native array's end (`/tags/-`), append atomically. Operations SQL cannot express — `move`, `copy`, `test`, any other write of an array element — fail with E2068 / E2070 and apply through `ApplyValidatedPatch`. See [SQL compilation](#sql-compilation).

| Need | Use | Execution |
|---|---|---|
| Update a resource's rows, scoped to the tenant, live rows and policy | `ParseMergePatch` / `ParsePatch`, then `Resource.BuildUpdate` | One `UPDATE … RETURNING` (plus relation statements in its transaction) |
| Update selected fields or recursively merge object members | `ParseMergePatch` | SQL or typed apply, within supported typed-document shapes |
| Replace a complete JSON document | JSON Patch `replace` | SQL or typed apply |
| Append one native array element atomically | JSON Patch `array_append`, or an `add` at the array's end (`/tags/-`) on an element path the schema allows (`/tags/*`) ([appending](#appending-to-an-array)) | SQL or typed apply |
| Add, replace or remove one member of a JSON document, siblings kept | JSON Patch on a path pattern the schema allows (`/attrs/*`) | SQL, failing as RFC 6902 does where the stored document lacks the member ([document members](#document-members)), or typed apply |
| Test a value, copy/move a value, or insert, replace or remove an array element | `ParsePatch` then `ApplyValidatedPatch` | Go application; persist with appropriate concurrency control |
| Set server-owned fields | `ParseServerMergePatch` | Trusted server code only |

### Reading a patch request

`Resource.ParsePatchRequest(contentType, body, opts...)` reads a `PATCH` request's body in the grammar its `Content-Type` names, as the patch routes (`exchange.Routes`) read it: `application/merge-patch+json` (`quarry.MediaTypeMergePatch`) or `application/json`, which the SDK sends, is a merge patch; `application/json-patch+json` (`quarry.MediaTypeJSONPatch`) is a JSON Patch. Any other media type, or none, is 415 E2123, its `details.accept` the three types ([body media types](http-errors.md#body-media-types)). The body is read no further than `MaxInputSize`, the size the patch parsers hold a body to, or 1 MiB when `MaxInputSize` is unlimited (`(*core.ParserConfig).PatchBodyLimit`); a longer one is E2063. A binding that speaks another encoding carries the body to JSON text first, its media type with it (`application/merge-patch+msgpack` to `application/merge-patch+json`: [encodings](../quarryhttp/README.md#encodings)).

A body that cannot be read to its end, because the client went away or sent less than its `Content-Length`, is a `*quarry.BodyReadError` wrapping the reader's error, for a patch and a list body alike. It is not a `core.Error`, so `exchange.Problem` returns it as it is and a route leaves it to the application (`quarryhttp.WithErrorHandler`), and not a server fault: answer it as a bad request at `WARN`, as the [example server](../examples/server/server.go) does, without an `ERROR` entry.

## Validation

JSON Patch bodies must be arrays of operations; resource Merge Patch bodies must be objects. A root `null` is rejected rather than treated as an empty update. An operation carries only the value it writes: a `remove` of a field, a `move` and a `copy` have no `PatchOperation.Value`, whatever `value` member the client sent. A `remove`, a merge-patch null and a `move`'s source are null writes, so the path's validators run with null.

Every patch schema — generated, or built with `patch.NewPatchSchema` — has `PatchSchema.MaxOperations` `patch.DefaultMaxOperations` (50) unless it is set (0 is unlimited). It bounds the operations a patch counts, never a create or a replace body, which names each member of its schema once however many there are (`ParseCreateMembers`, `Parser.ParseMembers`). Code generators can read this constant without constructing a resource. JSON Patch may repeat an operation on one field up to this count; a body budget must account for each operation's path and value envelope. The parser's raw-input byte limit and declared field-value bounds remain independent limits.

A relation operation's value is a list of target keys, decided when it parses so that nothing the parser accepts is refused later for its shape. A key is never null (E2118), so a relation's membership type cannot be nullable (`[]*string` fails schema generation and `patch.RelationPath`). A merge-patch `null`, like a JSON Patch `replace` with `null`, is the clear — the same operation as `[]` — since RFC 7396 reads null as removing the member and the member is the membership; the schema document's `nullable` for a relation path says so. An `add` or `remove` names at least one key (E2118), and a value that is not a list, or a key of the wrong type, is E2077. Each key takes its target key's wire form: a JSON string for a key tagged `json:",string"` (`patch.RelationPath`'s `wire`). The parsers keep each key once, in the order first named, and refuse more than `PatchSchema.MaxRelationValues` (`patch.DefaultMaxRelationValues`, 1000; 0 is unlimited) with E2119 (422), whose `Details` hold the count (`patch.DetailValueCount`, `"count"`) and the limit (`patch.DetailValueLimit`, `"limit"`), before any SQL exists. The schema document serves it as `max_relation_values`. Every key is a junction row written or removed per owner, the rows the update targets, so one write's membership changes are bounded as a product too: `quarry.Limits.MaxPairs` (`quarry.DefaultMaxPairs`, 10,000) bounds the target's rows times the keys its relation operations name, summed over the operations ([write limits](schema-configuration.md#write-limits)). A key target past it is E2098, matching `quarry.ErrTooManyRows`, with the pairs it names (`details.count`) and the limit (`details.limit`), before any statement runs; a filter target holds at most `MaxPairs` over those keys rows (`UpdatePlan.MaxRows`), so one that matches more is refused as one past `MaxRows` is, before anything is written. A replace's removal of the members it leaves out is not counted: the pairs stored bound it, not the request. The schema document serves the bound as `write.max_pairs`.

A schema's paths are its own: `NewPatchSchema(resource, paths)` checks every key as a policy checks its patterns (a JSON Pointer, its leading `/` included, whose tokens are each a literal, `*` or `**`; `name` or `attrs/*` is refused, since a request path would never match it), every path schema and its operations, and keeps copies of the path schemas, so changing one after the call changes nothing the schema parses; `AddPath` adds a copy of a path — refusing one the schema already has — which every parse that starts after it sees; a resource's patch schemas take theirs in `quarry.CustomizeSchemas`, while it is built. `Clone` copies a schema deeply. `Path(key)` returns a copy of a key's path schema and `Paths()` yields copies in key order, so changing one changes nothing the schema parses; `UpdatePath(key, update)` changes a declared path (a validator, a narrower operation set), checked as `NewPatchSchema` checks one, for every parse that starts after it. An exact key is matched before a pattern, and patterns most specific first. `patch.IsValidOp` and `patch.Ops` name the recognized operations.

A field tagged `json:",string"` takes its value as a JSON string holding it (`{"id":"9007199254740993"}`), as it reads in responses; a bare JSON number is E2077, while a Go number passed in code is the value. A `test` compares canonical text, and a `copy` or `move` between a quoted and an unquoted field is refused ([quoted values](schema-configuration.md#quoted-values)).

Both wire formats judge each value by one rule — the operation is allowed on the path, a clear is nullable and takes `remove`, the value normalizes, its validators pass, an array set whole holds the element counts — and frame failures their own way: a JSON Patch failure names its operation's index (`at index 0`, `Error.Index`), a merge patch's names only the path. A merge null on a field that cannot hold null reports that it is not nullable rather than that `remove` is not allowed. A parse with a nil schema is an error. A rejected patch returns no executable `ParsedPatch`. Independent member/operation failures are collected with `errors.Join`: merge members are ordered by name and JSON Patch operations by input order. Each invalid value remains a `*core.Error` with its path, operation index where applicable, and E2077. `errors.As(err, &pe)` still selects the first parse failure. Malformed document syntax and document-wide size/count/depth limits fail before value validation.

Declared constraints carry a `*patch.ConstraintError` as the parse error's cause. `Constraint` is `enum`, `minlen`, `maxlen`, `min`, `max`, `minitems` or `maxitems`; `Limit` is the schema's bound text or comma-separated enum allowlist. Value-specific messages are retained. Each invalid array element has its own parse failure; element-count failures are reported alongside value-tag failures. Type/shape failures do not invent a declared constraint.

```go
var pe *core.Error
if errors.As(err, &pe) {
    var constraint *patch.ConstraintError
    if errors.As(pe.Cause, &constraint) {
        // pe.Path identifies the member; constraint.Constraint and Limit
        // identify its declared rule without parsing the message.
    }
}
```

Traverse joined errors through `Unwrap() []error` to collect every parse failure. One operation reports at most its first 10, an array failing once per element included; when it fails for more, its first error's `Details` holds how many (`patch.DetailFailureCount`, `"failures"`). The TypeScript SDK mirrors the constraint names and limits; multiple merge-patch failures throw `SchemaValidationErrors`, whose `errors` contains the individual failures and whose inherited field/code identify the first.

Paths are RFC 6901 JSON Pointers: `/labels/a~1b` addresses the key `a/b`, and `~0` escapes a tilde. Patterns match tokens: `*` matches exactly one token and `**` zero or more, wherever it stands, so `/labels/**` matches `/labels` itself. A token is a literal, `*` or `**`: a policy refuses a pattern whose token holds `*` among other characters (`/internal_*`) when it is built. An empty key is a token, so `/labels/*` admits `/labels/` but not `/labels//x`. Among overlapping patterns the most specific decides: more leading literal tokens, then fewer `**`, then fewer `*`.

| Check | Behavior |
|---|---|
| Allowed path and operation | Reject undeclared paths (E2076) and disallowed operations (E2064) |
| Clearing takes `remove` | A clear of a field is a `remove` by every spelling: a merge-patch null, and a JSON Patch `replace` or `add` of null at the field itself, are E2064 where the field's operations allow no `remove`, the latter saying why. A null within a document is a JSON value of the document, and a relation's null is its clear (a `replace` with no keys). A create body's null clears nothing stored and needs no `remove`; a replace body's null for a nullable field is held to the stored NULL ([replace](writes.md#reading-a-replace-body)) |
| Required value | `add`, `replace`, `test`, and `array_append` require a `value` member; missing is E2075 |
| Explicit null | A value, not an omitted member; `ParseOps` callers set `RawPatchOp.HasValue` to distinguish it |
| Nullability | Top-level null/remove requires a type that holds NULL (`core.IsNullableType`): a pointer, slice, map or interface, or a type whose zero value writes NULL and scans NULL back (`sql.NullInt64`, `sql.Null[T]`), which a clear sets to that zero value — not a slice whose `minitems` is above zero, which a clear would empty (E2077). A null for a field that holds none is E2077 on every path: a create, a replace, a merge patch and a JSON Patch alike. Schema generation refuses `patch_ops` naming `remove` on any other type with an error wrapping `patch.ErrRemoveNeedsNull`. Inside a document an element or member takes null where encoding/json writes one: a pointer, slice, map or interface, or a type whose own JSON writes its zero value as null (`decimal.NullDecimal`, `uuid.NullUUID`); not `sql.NullString`, which it writes as its fields |
| Nullable wrappers | A column of a nullable wrapper (`core.NullWrapperOf`: `sql.NullInt64`, `sql.NullTime`, `sql.Null[T]`, `uuid.NullUUID`, `decimal.NullDecimal`) takes its value's type, operations and values: `replace` with `7` writes 7 and applies `{Int64: 7, Valid: true}`, a clear writes NULL and applies the zero value, and `test`, `copy` and `move` read the value or null. Inside a document a wrapper is the object encoding/json writes for it |
| Field value | Normalize exact integers, canonical decimal text, canonical UUIDs/timestamps, array elements, and typed documents; invalid values are E2077. A value with no Go type to shape it — a member below a field, an interface field, a path with no `GoType` — is held as its decoded JSON document (`map[string]any`, `[]any`, `json.Number`), so a `ParseOps` or `ParseMergePatchMap` caller's typed Go value (a `map[string]string`, a struct) is judged by policy as SQL stores it; one JSON cannot hold (`NaN`) is E2077. Every string in the value, a document's member names included, is valid UTF-8 without U+0000 (`core.CheckText`), or E2077; a path or `from` that is not is E2075, and a merge patch member name E2076. A typed Go value is checked as its JSON encoding writes it, invalid UTF-8 as U+FFFD |
| Value ownership | A parsed patch owns its values: changing what was passed to `ParseOps` or `ParseMergePatchMap` after the parse changes nothing it holds, and each `ApplyValidatedPatch` (`Applier.Apply`) result holds values of its own, so a handler may adjust one result and still build the UPDATE from the same patch. A field typed as an interface with methods keeps the value it was given. A Go value that holds itself is refused: E2077 in a JSON Patch, E2074 in a merge patch, as an object nested past `MaxDepth` |
| Fixed arrays | Replacement must have exactly the Go array's length; `array_append` cannot grow it |
| Enum, bounds and policy | Enforce the `enum`, `minlen` / `maxlen` and `min` / `max` validators (per element on an array path; null passes, as nullability decides it) and caller-supplied path/value policy; a value outside them is E2077 |
| Element counts | An array a top-level `replace` or `add` sets whole holds the path's `minitems` / `maxitems` (E2077). An element added, appended or removed, and an array moved or copied in, change an array the parser does not see: the store's constraint counts those |
| Transfer source | `move` needs permission to remove its source; top-level source must be nullable, and its validators accept null. Typed source/destination kinds must be compatible, pointers aside |
| Runtime transfer destination | Validate the resolved value against destination nullability and validators after preceding operations run |
| `test` | Exact JSON comparison; `1.0` equals `1`, but missing paths or different document members fail E2077 |

Integral decimal/exponent values remain exact through the supported integer range. Fractional JSON literals that would change on float64 decimal round-trip are rejected rather than rounded. A [decimal field](schema-configuration.md#decimals) takes any JSON number or numeric string exactly, as its canonical text. A `test` operand preserves its supplied shape rather than filling missing struct members.


Default operations per type. `remove` follows nullability: it is dropped for non-nullable fields (and rejected in `patch_ops` on them) and added for nullable scalars such as `*bool` or `*uuid.UUID`. `GeneratorOptions.DefaultPatchOps` replaces a type's defaults as given:

<!-- BEGIN rendered patch-operations: edit the code, then go test -tags=unit -run TestDocTables -update -->

| Type | Default operations |
|---|---|
| string | replace |
| int | replace |
| float | replace |
| decimal | replace |
| bool | replace |
| timestamp | replace |
| date | replace |
| time | replace |
| interval | replace |
| inet | replace |
| cidr | replace |
| macaddr | replace |
| uuid | replace |
| json | replace add remove |
| array | replace add remove array_append |
| object | replace add remove |
| any | none |
| geo | none |
| relation | replace add remove (junction rows) |

<!-- END rendered patch-operations -->

A merge patch is bounded like the JSON Patch it stands for: a member nested `d` objects deep is a `d`-segment pointer (`MaxDepth`, E2074), and each top-level member and each nested object that merges counts as one operation against `MaxOperations` (E2066). Scalar and array members count toward neither — however many an object holds, they compile to one bound value, and an array replaces whole rather than merging.

Every value a patch or a body writes is also bounded by `MaxDocumentDepth` (default 64, at most 1,000): the document it leaves at its field nests at most that many levels, arrays and objects alike, or the operation is refused with E2074 naming its path before any SQL is built. That covers a merge patch member (an array inside a merging object counts here, at the depth the merge places it), a JSON Patch `add`, `replace`, `test` and `array_append` value, and each member of a create or replace body. A value starts as many levels below its field as its path names members (`/attrs/a/b` starts two down), and an appended element one further. SQLite's JSON functions read no document nested more than 1,000 levels, so a deeper one stored would fail every filter, `$contains`, path sort, path facet and merge that reads the column, for every tenant whose list scans the row. As a second line, the value a SQLite update binds whole and every created row's value are held to 1,000 levels in their stored form (`core.ErrDocumentBeyondStorage`, the same E2074), which matters only to a parser built directly with a `MaxDocumentDepth` that `Validate` would refuse.

### Keeping broken constraints

A parser refuses a patch at the first declared constraint it breaks. An application that validates whole rows, reports every broken rule at once and words the messages itself parses with `quarry.WithPatchFindings()` instead: the constraints the patch breaks stay on it as `parsed.Findings()`, in patch order, and the function of the update's [`Judge`](#judging-rows) decides the rows.

```go
parsed, err := products.ParsePatchRequest(contentType, body, quarry.WithPatchFindings())
for _, finding := range parsed.Findings() {
	// finding.Path "/state", finding.Constraint core.ConstraintEnum, finding.Limit the enum's values;
	// finding.Null for a null the column cannot hold; finding.Member "/profile/name" for a document member
	// left as its type never writes it; finding.Err the E2077 a parse without the option returns
}
```

A finding is a broken `enum`, `min`, `max`, `minlen`, `maxlen`, `minitems` or `maxitems`, a validator's `*patch.ConstraintError`, a null for a field whose column holds none, or a member of a typed document that the patch could leave as the document's type never writes it; a value that breaks several has one for each, up to the first ten of one operation. Everything else is refused with the error a parse without the option returns: the grammar, an unknown member, an operation the field does not allow, a value of another type, a merge into a type with JSON methods of its own, a relation's keys, the [policy](#policy) and the request's validators.

SQL writes a document without decoding it, so a merge patch is held to the Go type of the document it merges into. Three merges are that last kind of finding, each naming the member in `Finding.Member` by its path in the row:

| Merge patch | `Finding.Member` | What the row would hold |
|---|---|---|
| `{"profile":{"name":null}}`, where the type always writes `name` | `/profile/name` | A profile without its name |
| `{"profile":{"address":{"city":"Oslo"}}}`, where the profile may have no address | `/profile/address/zip` | An address without its zip, unless the row holds one |
| `{"profile":{"limit":0}}`, where `limit` is `omitempty` | `/profile/limit` | A zero the type leaves out |

A JSON Patch `remove` of a member the type always writes is the first one, and an `add` or a `replace` of an empty value the type leaves out (`add /profile/limit 0`) the third, each `Member` the operation's `Path`; an `add` to a fixed-size array names the array, and so does a `remove` of one's element. A merge null or a JSON Patch `remove` of an entry of an `omitempty` map or list is no finding: an update drops the map or the list it empties ([document members](#document-members)). A JSON Patch `add` or `replace` of part of an object is no finding: it writes the member whole ([document members](#document-members)). `Path` is the field for a merge (`/profile`), as for every other finding. A merge of several such members has a finding for each, while a parse without the option names the first. The parse reads no row, so a partial object is a finding even where the row holds the rest of it.

A patch with findings is written by an update with a `Judge` and by nothing else. An update without one, `ApplyValidatedPatch`, `patch.Applier.Apply`, `patch.ComposePatch`, `patch.BuildPatchSQL` and the builds return `quarry.ErrUnjudged` (`patch.ErrUnjudged`) and write nothing: the handler forgot the option, so answer it as the server's own failure. An application that writes the patch to a store of its own judges it itself, refuses one with a `Null` or a `Member` finding, which no judgment can accept, and composes it with `patch.WithFindingsJudged()` ([composed updates](#composed-updates)). The option changes a patch's parse alone; a create's and a replace's body are refused as ever.

### Appending to an array

`array_append` is an extension operation: it appends one element to an array, initializing a missing or null array. A Go fixed-size array (`[2]int`) cannot grow, so it is not given `array_append` and declaring it in `patch_ops` fails schema generation. A null appended element is valid only when the element type is nullable: `[]*int` can contain null, `[]int` cannot. Nullable pointer elements are also preserved during whole-array replacement.

RFC 6902's own append, an `add` at the end of a native array field (`/tags/-`), is that `array_append`. The schema allows it as it allows any path below a field, by a path for the elements (`/tags/*`, added with `AddPath` or in `quarry.CustomizeSchemas`), whose operations and validators it passes. It is then the array's `array_append` of its value, whatever operations the array's own path allows: the value normalizes as the array's element and the array's validators judge it, E2077 otherwise; it compiles to the same SQL, folds with the column's other operations as an `array_append` does, and starts a missing or null array empty, where RFC 6902 would fail an add to null, in SQL, in a [composed update](#composed-updates) and in `ApplyValidatedPatch` alike. An element no provider stores, an integer above int64 for a `[]uint64`, is E2077 naming the `add` ([integer storage](providers.md#integer-storage)). Any other write of a native array's element — an `add` at an index (`/tags/0`, `/tags/3`), a `replace` or `remove` of one — is E2070 in SQL and applies through `ApplyValidatedPatch`; so is an `add` at the end of an array inside a document (`/attrs/list/-`) or of a slice the field stores as a document (`[]decimal.Decimal`). An append to a list type that writes itself (`driver.Valuer`) in a column that is no native array, which holds the text `Value` writes, is E2077 when the update is composed, unless an earlier operation writes the list whole ([types that write themselves](schema-configuration.md#types-that-write-themselves)).

## SQL compilation

`BuildPatchSQL(parsed, dialect, opts...)` folds each column's ordered operations into one expression, so repeated operations on a column compose instead of overwriting each other:

| Operations on a column | SQL |
|---|---|
| replace / add | `col = $n` (documents bound as JSON) |
| remove, or a null value | `col = NULL`; a slice or map field stores its empty value — slice and map columns are usually NOT NULL with an empty default |
| array_append, or add at a native array's end (`/tags/-`) | `array_append(COALESCE(col, '{}'), $n)` (PostgreSQL, and CockroachDB but for a `CITEXT[]` column, which it appends to through no function: `array_append(COALESCE(col::STRING[], '{}'), $n)::CITEXT[]`, the column told apart by the catalog check's read, `WithTable` naming its table), `parse_canonical(json_insert(COALESCE(col, '[]'), '$[#]', json(?n)), 'array:<type>')` with the element bound as JSON (SQLite), so booleans, numbers and strings keep their JSON types; after a replace the result binds as one array |
| merge-patch object | SQLite `parse_canonical(json_patch(COALESCE(col, '{}'), ?n), 'document')`; PostgreSQL, per object level, the target as an object (else `{}`) `- $deleted::text[] \|\| $members::jsonb` plus one two-argument `jsonb_build_object($key, …)` per nested object — a level with nested objects names its target once in a scalar subquery that its children read, so the SQL and its arguments grow linearly with the patch and no call nears PostgreSQL's 100-argument limit; a `json` column (declared `core.SQLJSON`) is read as `jsonb` and the result stored back. Into a struct document column (a struct type that is no `core.CustomJSON` and no `driver.Valuer`) the merge is one branch of `CASE WHEN <the column holds an object> THEN <the merge> ELSE <the merged object written whole, bound as its JSON text> END`, so a column holding NULL stores the document a write of the object whole stores, spelled as a merge's is. A merge patch writes its column with one operation, so nothing else folds with it |
| add / replace / remove on a member of a JSON document | PostgreSQL `jsonb_set(col::jsonb, $p::text[], $v::jsonb, true)` / `(col::jsonb #- $p::text[])`, SQLite `json_set(col, ?p, json(?v))` / `json_remove(col, ?p)`, one call per operation, nested in patch order, the last within one `parse_canonical(…, 'document')`; after a whole-field replace, add or remove in the same patch, the members apply in Go to the value it leaves (a map field's cleared value is `{}`, so `remove /meta` then `add /meta/x` stores `{"x":…}`, as Apply does) and one document binds. Each operation's RFC 6902 precondition the patch does not settle itself goes into `Precondition` ([document members](#document-members)) |
| move, copy, a native array's element other than an add at its end (`/tags/0`, `replace` or `remove` of `/tags/0`), an array element in a JSON document, `array_append` below a field or on a JSON document | E2070 |
| test | E2068 |

### Document members

An operation below a JSON document field (`/attrs/color` under a `/attrs/*` or `/attrs/**` pattern) compiles against the stored document, so the members it does not name survive. RFC 6902 makes a `replace` or `remove` of a missing member, and an `add` whose parent is not an object, fail the whole patch; `jsonb_set` and `json_set` set a member whether it exists or not, so `BuildPatchSQL` states each operation's requirement as a `patch.Precondition`:

| Operation | Requires of the document as the earlier operations leave it |
|---|---|
| replace, remove | the member exists |
| add | the member's parent is an object (a NULL or non-object document fails an add of a top-level member) |

What the patch's own earlier operations decide is settled at compile time: a `remove` of a member the patch added holds, a second `remove` of one member fails, and after a whole-field `replace` the rest apply to its value in Go. One settled as failing is E2077 from `BuildPatchSQL`, with the operation's `Index`, as `ApplyValidatedPatch` reports it. The rest depend on the stored row: `PatchSQLResult.Precondition` is their conjunction over the stored columns, sharing the SET clause's placeholders and counted in `ParamCount`, and the `UPDATE` must AND it into its WHERE. `PatchSQLResult.Preconditions` lists them, and `patch.RenderPreconditions` renders the conjunction and a `CASE` naming the first operation a row fails, for a statement of its own.

The single statement enforces the preconditions as a WHERE guard: a row that fails one is not written. A row that is not written cannot say why, so `Resource.BuildUpdate` adds `UpdatePlan.Conflict`, a read of the rows `Current` locked that returns the index of the first failing operation; `Update` runs it with `Owner`, after `Current`, and returns its E2077 with that operation's `Index` and `Path`, keeping nothing ([Resource updates](#resource-updates)). A caller running `BuildPatchSQL` itself treats a target row its guarded `UPDATE` did not return as that failure.

A member is addressed by object keys only. PostgreSQL's `#>` and `jsonb_set` read a token that looks like an integer as an array index, so a member whose name reads as an index (`/attrs/0`, `/attrs/-`) is E2070 unless the field's Go type makes its parent an object (a struct or a map, `map[int]T` included); a member of an array is E2070 always. A member whose name holds `"` or `\` is written as any other: SQLite's JSON path quotes the label with its escapes, which every SQLite `quarrysql.New` opens a provider on reads as the member ([supported SQLite](../quarrysql/README.md#supported-sqlite)), and PostgreSQL binds the names as text. A member below a type that codes itself as JSON (`core.CustomJSON`: `MarshalJSON` or `UnmarshalJSON`, or encoding/json/v2's `MarshalJSONTo` or `UnmarshalJSONFrom`, on the value or its pointer) is E2070, since only its decoder can judge the stored document. Below any other declared Go type, `ParsePatch` holds the member to it, for SQL and `ApplyValidatedPatch` alike: a struct member by its exact JSON name, a map key as encoding/json writes it (`/sizes/07` for `map[int]T` is refused; name it `/sizes/7`), an added or replacing value that decodes as the member, its tag options applied, and a `remove` only of a struct member the type leaves out at its zero value (`omitempty` or `omitzero`): SQL deletes the member, which the type would write again, so `remove /dims/w` of a plain `W int` is refused, as a merge patch's `{"dims":{"w":null}}` is; replace it with `0`. So is a `remove` of a fixed-size array's element, which changes how many elements it holds. Each is E2077, and each remove a finding under `WithPatchFindings`. A `remove` of an entry of a map or a list the type leaves out when it is empty (`omitempty`) works whatever the row holds: where it leaves the map or the list empty, the same statement drops the member, which the type writes nothing for, so `remove /profile/labels/a` of the last label stores the profile without `labels`, not `"labels":{}`. The drop comes after the patch's last operation on the field, so a later `add` to the map keeps it, and removing the last two keys in one patch drops it. `ComposedPatch.Apply`, the rows a `Judge` is shown and `ApplyValidatedPatch` drop it alike; SQL writes no element of an array, so a list's element is removed by `ApplyValidatedPatch` alone. An `add` or a `replace` writes its member whole, as a whole write of the field writes it ([typed document behavior](#typed-document-behavior)), so the row stores what a replace of the document it leaves would: a part of an object is filled with its members' zero values (`add /profile/home {"city":"Oslo"}` stores `{"city":"Oslo","zip":""}`), a null the member holds none of is its zero value (`replace /profile/name null` stores `""`), and a typed number takes its type's one spelling (`replace /profile/ratio 1.50` stores `1.5` for a `float64`, where PostgreSQL's jsonb would keep `1.50` and CockroachDB's `1E+2` for `1e2`), and a member or a map key within the value named otherwise than its type writes it takes the name its type writes, as a whole write's decode reads it (`add /profile/home {"City":"Oslo"}` stores `{"city":"Oslo","zip":""}`); the path itself names a stored member exactly, so `replace /profile/home/City` is refused. Below an interface, a `json.RawMessage` or a type that codes itself the value is stored as sent. One whose document the type writes by no value is E2077, and a finding under `WithPatchFindings`: an empty value of a member the type leaves out when it is empty (`add /profile/limit 0` for `omitempty`; remove the member instead), and an `add` to a fixed-size array, which changes how many elements it holds.

Values bind through the dialect's `MarshalValue(value, core.TypeInfo)` (`filter.Dialect`): documents as JSON text; on PostgreSQL a scalar as its canonical text (`core.CanonicalText`; a float as the shortest text that reads back as the same float64, NaN and the infinities as `float8` spells them) and an array as one array literal of its elements' texts, written as PostgreSQL writes an array (`{a,"b c"}`), which the column's own type reads, so pgx sends each in every query mode and the column stores what its input reads, whatever type it has (a date a text column holds as `2026-01-02`); on SQLite an array as JSON text and a timestamp as its canonical text ([timestamps](schema-configuration.md#timestamps)); a `driver.Valuer` read as the value it writes and one that writes nil as NULL (`core.StoredScalar`); a document's that writes bytes binds them as a string for a column the dialect's catalog declares one of text, since pgx writes bytes to a parameter it does not know as text in `bytea`'s hex. An integer above int64, which no provider stores ([integer storage](providers.md#integer-storage)), is E2077 naming the path before any statement runs. A hand-built `PathSchema` naming no Go type binds an array typed by its elements. SQLite's `MarshalValue` is `core.StorageValue`, the form [composed updates](#composed-updates) read and write, with a document or an array in [the one text of its value](../quarrysql/README.md#stored-documents-and-arrays), which the in-place writes above store through `parse_canonical`.

`quarry.ColumnType` / `core.WithColumnTypes` carries the physical storage profile into patch paths and binding. A declared JSON string, byte slice or scalar slice binds its Go JSON encoding; native SQL arrays keep their array representation. Declared JSON, by `ColumnType` or by a storage tag written out on the field (`storage:"jsonb"`, `"json"` or `"text"`), uses this encoding, and a native array its elements, even when the Go value implements `driver.Valuer`; any other column of such a type takes the value it writes of the whole list, map or struct the patch's operations make ([types that write themselves](schema-configuration.md#types-that-write-themselves)), and elements or members the type refuses are E2077. The database cannot reach inside the text such a column holds, so a merge patch's object for it, an operation below it and an append to its stored list are E2077 unless an earlier operation of the patch writes it whole.

A path that is neither a relation nor has a `SQLColumn` fails with `patch.ErrSQLColumnMissing`, a plain error: the schema is the server's, and the request's path text is never used as an identifier. Relation paths go to `PatchSQLResult.RelationOps`; `RenderRelationOp(op, dialect, ownerPKs, opts)` renders their junction statements for the caller's transaction and fails closed on a tenant-scoped junction without `RenderRelationOpOptions.TenantValue` (or explicit `Unscoped`). The owners and the values each bind as one array parameter — `col = ANY($n)` / `col <> ALL($n)` on PostgreSQL, `col IN (SELECT value FROM json_each(?n))` on SQLite — so a statement's parameter count does not depend on how many there are ([pair tables](pair-tables.md#update-membership)). Without a target table, the insert reads the owners and the values as the rows the dialect renders for them. It refuses an operation it cannot render: an `add` or `remove` with no values, a null key, or keys of two types.

`PatchSQLResult.Assignments` exposes each folded `ColumnAssignment{Column, Expression}` before rendering the comma-separated `SetClause`. Both forms share `Args` and placeholder numbering. `Resource.BuildUpdateBatch` composes these expressions for distinct per-key column patches; its [transaction and exact-preimage contract](operations.md#varied-native-update-batches) applies to every chunk. A row patch with a document-member precondition the stored row decides is E2070 there: update that row with `BuildUpdate`, whose `Conflict` reports the operation it fails.

A SET clause is not a complete UPDATE. `Resource.BuildUpdate` builds the complete statement ([Resource updates](#resource-updates)); without a resource, add a trusted table/column projection, scoped WHERE, and correctly offset placeholders, and reject or deliberately handle an empty patch before executing SQL. The [example server](../examples/server/server.go) runs every update through `Resource.Update`. With `WithChangePredicate()`, `ChangePredicate` ANDed into that WHERE writes only the rows the patch changes; it uses the SET clause's placeholders, so the WHERE's own still start after `ParamCount`.

## Patches built in code

A server that builds a patch need not encode JSON to parse it back. `MergePatchMap(map[string]any{...})` validates a merge patch given as a map exactly as `ParseMergePatch` validates its body — a nested `map[string]any` merges into a document, any other value (a Go value of the path's type, such as a `time.Time` or a struct, which replaces the document whole) replaces, and null removes, null being what encoding/json writes as null: `nil` or a nil pointer, map or slice, at any depth — and `ValidateOperations([]patch.RawPatchOp{...})` validates JSON Patch operations as `ParsePatch` does. `ServerMergePatchMap` and `ValidateServerOperations` do the same against the server patch schema, for the server's own writes. A `patch.ParsedPatch` assembled by hand would skip validation, so it is refused: `BuildPatchSQL` and `ApplyPolicy` return `patch.ErrUnparsed` for a patch no parser produced. A resource goes further and takes only the patches its own patch schemas validated (`ParsedPatch.ParsedFor`): `ApplyValidatedPatch`, `BuildUpdate` and `BuildUpdateBatch` return `quarry.ErrForeign` for one assembled by hand or parsed by another resource.

## Resource updates

`Resource.Update(ctx, parsed, target, scope, opts...)` applies a validated patch on the resource's provider; `Resource.BuildUpdate(parsed, target, scope, opts...)` returns the statements it runs, in the provider's dialect. The WHERE carries the target (`ByID`, `ByIDs`, `ByKey`, `ByKeys` or `ByFilter`), the tenant floor (`Scope.Tenant`, required on a tenant-scoped resource: `ErrTenantRequired`; normalized once to the [tenant key](relations.md#tenant-key), `ErrTenantInvalid` when a tenant column the resource reaches cannot hold it), live rows only, and `Scope.Policy`. Its placeholders continue after the SET clause's.

```go
res, err := products.Update(ctx, parsed, quarry.ByID(id),
	quarry.Scope{Tenant: tenantID, Policy: policy},
	quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"))
if err != nil {
	/* ErrNoTarget, ErrKeyInvalid, ErrWriteScope, ErrTenantRequired, ErrTenantUnbound, ErrTenantInvalid or a patch error,
	   built before any statement; or a *StatementError, the database's: the row and membership
	   changes are rolled back together */
}
if len(res.Changed)+len(res.Unchanged) == 0 { /* not found */ }
// res.Changed: the rows the update wrote, their columns or their memberships.
// res.Unchanged: the rows it left. res.RelationRows: the junction rows it
// deleted and inserted.
```

| Patch | `plan.Owner(locked)` | `plan.Writes` | `plan.Assigns` |
|---|---|---|---|
| Writes a column | `UPDATE … SET … WHERE … RETURNING <columns>` | true | true |
| Changes relations only | `SELECT <columns> … WHERE …` plus the dialect's row lock (`FOR UPDATE` on PostgreSQL), so two replacements of one relation cannot interleave their delete and insert | true | false |
| Empty | `SELECT <columns> … WHERE …` — a scoped read | false | false |

The rows `Owner` returns are the rows the scope admits. Zero rows means the target is absent, deleted, another tenant's or outside the policy; answer that as not found. A patch that writes members of a JSON document ([document members](#document-members)) ANDs its `Precondition` into `Owner`'s WHERE and is planned with `Current` and `Conflict`: when a target row's stored document fails an operation's precondition, the update returns that operation's E2077, as `ApplyValidatedPatch` does, and writes no row, rather than skipping the row as not found. Under `SkipUnchanged` the `UPDATE` returns only the rows it changed, and `plan.Current` tells an unchanged target from a missing one ([Skipping unchanged rows](#skipping-unchanged-rows)). On PostgreSQL an `UPDATE` of a target that can hold several rows (`ByIDs`, `ByKeys`, `ByFilter`) that no `Current` guards is planned with `plan.Lock`, which locks the targets in key order before `Owner` and returns their key columns: an `UPDATE` locks rows in the order its plan reads them, so two updates of overlapping rows read in opposite orders would each hold a row the other waits for (`40P01`). `Current` or `Lock`, whichever the plan has, decides the targets, and `Conflict` and `Owner` reach the rows it locked and no other ([locked targets](#locked-targets)). Relation statements are rendered for the keys `Owner` returned, tenant-scoped as the update was, and run in its transaction. `Owner` runs before them, so a [computed column](queries.md#computed-columns) over a relation's pairs reads the pairs as they were; when the patch changes a relation of a resource with a computed column, `Update` reads those rows' `Columns` again after the relation statements, held to the update's tenant.

An application that runs the plan itself runs, in one transaction: `Current` or `Lock` when the plan has one, the keys (`Resource.Key`) of the rows it returned being `locked` (`Lock` returns the key columns, in key order); then `plan.Conflict(locked)` when `HasConflict` reports one (a row is that operation's E2077: roll back); then `plan.Owner(locked)`, whose rows are the ones the update wrote when `plan.Assigns` reports an `UPDATE` and the targets it left otherwise, `Current`'s rows that `Owner` did not return being the ones `SkipUnchanged` left; both are nil when the first statement returned no row, as the update then writes nothing; then, when `HasRelations` reports any, `plan.Relations(owners)` for the keys (`Resource.Key`) of those rows, changed then unchanged, each statement's affected rows the junction rows it deleted or inserted; then `plan.Touch(owners)` for the unchanged rows whose memberships the relation statements moved, which the update wrote after all ([membership writes](#membership-writes)); then `plan.Reread(owners)`, once for the changed rows and once for the unchanged, whose rows replace the ones read before. `Touch` and `Reread` are nil when there is nothing to run. Render each unchanged row's relation statements on their own, so their affected rows say whether its memberships moved. A filter target holding more rows than `plan.MaxRows` is refused before `Owner` runs; `MaxRows` is the call's `Limits.MaxRows`, or fewer when the patch's relation operations would pass `Limits.MaxPairs` over that many rows.

### Locked targets

An update's first statement, `Current` or `Lock`, decides its targets: it locks them, in key order on a dialect with row locks, and the statements after it reach those rows and no other. `plan.Conflict(locked)` and `plan.Owner(locked)` are rendered for the keys of the rows it returned: the condition that a row's key is one of them is ANDed into their WHERE, its set bound last as a parameter per key column (`= ANY($n)` on PostgreSQL, `json_each(?n)` on SQLite), so the statement's text does not depend on how many rows were locked. Under READ COMMITTED each statement reads its own snapshot. Without the binding, a row that another transaction restores, or writes to match the target, after the first statement ran would be reached by `Owner`, which would lock it after rows of higher keys: two such updates each hold a row the other waits for (`40P01`), and a judged replace ([replaces](writes.md#replaces)) writes a row its judge never read. With it, such a row is not the update's, as if it had committed just after the update's first statement. No locked row writes nothing, and `Owner(nil)` and `Conflict(nil)` are nil for a plan with a first statement. A plan with neither, one key's unguarded update, is `Owner` alone: `Owner(nil)` is its statement, and keys given to it are refused. An application that runs the plan itself takes the keys from the first statement's rows: `Lock` returns the key columns alone, in key order, which `products.KeyScanner()` scans, its `Scan` returning each row's `quarry.Key`; `Current` returns the resource's `Columns`, scanned with `products.RowScanner()`, each row's key `products.Key(row)`.

The binding costs a round trip on PostgreSQL and CockroachDB: `Update` sends the first statement in a batch of its own and the rest in a second once its rows are known, so every update with a first statement, a guarded update of keys (`SkipUnchanged`, a restore) and an update of several keys among them, sends two batches; one key's unguarded update sends one. A hard delete's `Lock` binds its pair removals and its `DELETE` alike ([deletes](writes.md#deletes)), and an [update batch](operations.md#varied-native-update-batches) needs no binding: it fails unless its `Current` read every row it names, and each row's statement names its key.

`products.Update(ctx, patch, target, scope, opts...)` does all of this on the resource's provider and returns a `quarry.UpdateResult`. `Changed` holds the target rows the update wrote: their columns, or their memberships ([membership writes](#membership-writes)); `Unchanged` holds the rows it left: every row of an empty patch, every row of a relation-only patch whose memberships it moved none of, and under `SkipUnchanged` the rows the patch already described. `RelationRows` counts the junction rows the relation statements deleted and inserted. Every update runs in one transaction — a savepoint inside the resource's, under `In` ([transactions](integrations.md#transactions)) — settled once every returned row has scanned, so its rows and memberships change together and an error means nothing was written, unless it is `quarry.ErrCommitUnknown`: a COMMIT sent and never answered, which may have been applied ([server errors](operations.md#server-errors)). `Conflict` runs after `Current`, in `Owner`'s batch, before it: a conflicting update's write is rolled back with the rest, and the update returns the conflict's E2077 whatever `Owner` did. A replace or add writes one junction row per matched owner and value: a `ByFilter` update over many rows writes as many pairs as its rows times the patch's values, so bound the target.

| Option / target | Effect |
|---|---|
| `ByID(id)`, `ByIDs(ids...)`, `ByKey(k)`, `ByKeys(ks...)`, `ByFilter(f)` | The rows to change; a zero target is `ErrNoTarget` rather than every row, and a key the key columns cannot hold is `ErrKeyInvalid`, refused as the key before any statement binds it. `ByID` and `ByIDs` name a one-column key's values; `ByKey` and `ByKeys` name `quarry.Key`s, a value per key column, and a key of another length is `ErrKeyInvalid` naming both ([keys](schema-configuration.md#keys)) |
| `Stamp(column, at)` | Set `column` to `at` on every row the update writes; `at` must be non-zero. Stamps of several columns compose, and a later stamp of a column replaces an earlier one. A stamp of the resource's `UpdatedAt` column replaces its [update stamp](schema-configuration.md#update-stamps) for the call, an earlier time than the row's stamp included |
| `StampSQL(column, expr)` | `Stamp` with the trusted SQL `expr` — the database clock, such as `NOW()` |
| `Increment(column)` | Set the integer `column` to one more than it holds on every row the update writes — a counter the server moves; `RETURNING` reports the moved value. Repeat for each counter; composes with the stamps. A lifecycle column is refused |
| `WithLimits(l)` | Bound the call's rows, over the resource's `WriteLimits` limit by limit: a target naming more keys than `l.MaxRows`, or a filter matching more rows, fails with `ErrTooManyRows` and writes nothing, as does a patch whose relation operations name more junction rows over the target than `l.MaxPairs` (E2098) ([write limits](schema-configuration.md#write-limits)) |
| `SkipUnchanged()` | Update only the target rows the patch's columns change, so a row the patch leaves as it is keeps its stamp and counters and `RETURNING` omits it; `plan.Current` reads every target row. See [Skipping unchanged rows](#skipping-unchanged-rows) |
| `Judge(fn)` | Call `fn` with every target row, as it stands and as the patch leaves it, under the row locks and before anything is written; its error stops the update and is returned as it is. `fn` must not use the resource's provider. The builds refuse it. See [Judging rows](#judging-rows) |
| `Scope.Governance`, `Scope.IncludeDeleted` | Refused with `ErrWriteScope`: an update reaches only its own tenant's live rows |

The options are typed by the writes they apply to: `Stamp`, `StampSQL` and `WithLimits` are `WriteOption`s, which every write takes, and `Increment` and `SkipUnchanged` are `UpdateOption`s, which `Update`, `UpdateBatch`, `BuildUpdate` and `BuildUpdateBatch` take; a `CreateOption` or `DeleteOption` configures only its own verb. The compiler refuses an option a call does not take.

A resource's [lifecycle columns](schema-configuration.md#lifecycle-columns) need no option: every update stamps its `UpdatedAt` column on each row it writes at the later of the resource clock's time (`quarry.WithClock`, given to `Bind`), read once for the whole update, and a step past the stamp the row holds ([update stamps](schema-configuration.md#update-stamps)). A call's stamp or increment of a lifecycle column quarry writes itself is refused before any statement runs, naming the column and the option that declared it: `CreatedAt`, and `UpdatedAt` for an increment (`quarry: gadgets: increment: writes the UpdatedAt column "updated_at", which quarry writes`); so is a stamp or increment of the soft-delete column. A counter column, such as a version an application keeps, is data: it moves only when a call increments it (`Increment("version")`). The key and tenant are refused as below.

A patch never writes the key or the tenant column. `New` refuses a request or server patch path over either, naming the path and the column: the update's WHERE holds the scope's tenant and the row's key, so the write would move the row out of its tenant or away from every relation correlated on its key, and a tenant transfer is not a patch. `BuildUpdate` and `BuildUpdateBatch` refuse a stamp or increment that names one (`cannot change identity column`). The soft-delete column is quarry's: `Define` refuses a writability word on its field, and a call's stamp of it is refused. An update reaches only live rows, so restoring one is the server's own statement.

Each column is stamped once: a later `Stamp` or `StampSQL` of a column replaces an earlier one, in its place. Each stamp column and each increment column must be one of the resource's columns, an increment column an integer one, none a [computed column](queries.md#computed-columns) (`quarry.ReadExpr`), which the table does not hold, and no column may be both stamped and incremented or incremented twice. A patch's own write to a stamped or incremented column — a request's or the server's — is dropped: the server's value wins, and a patch writing only those columns writes nothing. `Dialect` is a dialect both the filter and patch compilers speak; `filter.PostgresDialect` and `filter.SQLiteDialect` are.

### Membership writes

A membership is part of the row a read answers (an include, a relation filter, a computed column over the pairs), so a patch that adds or removes one writes its row, as a patch that writes a column does. The row's `UpdatedAt` moves past the stamp it held by the rule a column write follows, the later of the resource clock's time and a step past the held stamp, so a clock at or behind the held stamp still moves it ([update stamps](schema-configuration.md#update-stamps)); its `VersionColumn` moves one up; the call's `Stamp` and `Increment` columns move; its ETag moves with them; and it is reported in `Changed`. A relation operation that moves nothing (adding a membership the row holds, removing one it does not, replacing a relation with the targets it holds, naming targets the scope may not relate) writes nothing of the row: it stays `Unchanged`, its stamps and counters as they were.

Every provider decides it by the same rows. The rows whose columns `Owner` wrote are written already, and their membership changes run together. Each other target's relation statements run on their own, so the junction rows they delete and insert say whether its memberships moved; then one `touch` statement, `plan.Touch(owners)`, writes the rows whose did, in the update's transaction, in the round trip after the relation statements: `UPDATE … SET <stamps and counters> WHERE <tenant> AND <key> = ANY(<owners>) RETURNING <columns>`, its `SET` clause the one `Owner` stamps and counts by (`patch.ComposedPatch.Touch`). In a `ByIDs`, `ByKeys` or `ByFilter` target only the rows whose memberships moved are touched; the others stay `Unchanged`. A resource that declares no `UpdatedAt` or `VersionColumn`, under a call with no `Stamp` or `Increment`, has nothing to touch: `plan.Touch` is nil and the moved rows are `Changed` as `Current` or `Owner` read them.

### Skipping unchanged rows

A patch that sets what a row already holds still writes it: the stamp and counters move, and a consumer that emits an event per updated row emits one for nothing. `SkipUnchanged()` ANDs the patch's change predicate into the `UPDATE`'s WHERE — null-safe comparisons of each column the patch assigns with the value it assigns, reusing the SET clause's placeholders and binding nothing of their own — so only rows that change are written, stamped, counted and returned. A note's `{"title":"Agenda","rank":2}` with `StampSQL("updated_at", "NOW()")`, `Increment("version")` and `SkipUnchanged()`:

<!-- output of ExampleSkipUnchanged_stamped -->
```text
SELECT "notes"."id", … FROM "notes" WHERE (("notes"."tenant_id" = $1 AND "notes"."deleted_at" IS NULL) AND "notes"."id" = $2) FOR UPDATE
[t1 n1]
UPDATE "notes" SET "rank" = $1, "title" = $2, "updated_at" = NOW(), "version" = "version" + 1 WHERE (("notes"."tenant_id" = $3 AND "notes"."deleted_at" IS NULL) AND "notes"."id" = $4) AND (("rank" IS DISTINCT FROM $1 OR "rank"::text COLLATE "C" IS DISTINCT FROM ($1)::text) OR ("title" IS DISTINCT FROM $2 OR "title"::text COLLATE "C" IS DISTINCT FROM ($2)::text)) AND "notes"."id" = ANY($5) RETURNING "notes"."id", …
[2 Agenda t1 n1 {n1}]
```

The first statement is `plan.Current`: the same scoped WHERE without the predicate, with the dialect's row lock. The second is `plan.Owner` for the keys of the rows `Current` returned, here `n1`'s, bound last: it writes those rows and no other ([locked targets](#locked-targets)). `Update` runs `Current` first, then `Owner`, in one transaction, and splits the target rows:

```go
res, err := notes.Update(ctx, parsed, quarry.ByID(id), scope,
	quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"), quarry.Increment("version"), quarry.SkipUnchanged())
if err != nil {
	return err
}
if len(res.Changed)+len(res.Unchanged) == 0 {
	return ErrNotFound
}
// res.Changed: written, stamped and counted — emit events for these.
// res.Unchanged: matched, left as they were.
```

`Current` goes first because its lock holds every target while `Owner` compares them, so the two split one set of rows: the unchanged rows are exactly those the update compared and left. Run the other way, under READ COMMITTED a row another transaction changes or deletes between the two statements would read as it then stands, or not at all. SQLite has no row lock; the transaction must hold the write lock from `Current` to `Owner` so no other writer commits between the two: the SQLite provider begins the transactions it settles itself with `BEGIN IMMEDIATE`, and an application's own transaction (`quarrysql.Tx`) needs a connection that begins transactions so, `_txlock=immediate` ([SQLite configuration](../quarrysql/README.md#sqlite-configuration)). The PostgreSQL provider sends `Current` in a batch of its own, then `Owner` for the rows it locked ([locked targets](#locked-targets)). `Unchanged` is the rows `Current` read whose keys the rows `Owner` returned lack: a row the patch changed and moved out of a `ByFilter` target is in `Changed` alone. `ExampleSkipUnchanged` prints both statements and is checked by the unit lane.

| Patch, under `SkipUnchanged` | `plan.Owner(locked)` | `plan.Current` | What changed |
|---|---|---|---|
| Assigns a column | `UPDATE … WHERE … AND <change predicate> AND <key> = ANY(<locked>) RETURNING <columns>`: the rows it changed of those `Current` locked | `SELECT <columns> … WHERE …` plus the row lock | `Changed`: Owner's rows; `Unchanged`: the matched rows it left; neither holds a row: not found |
| Changes relations only | `SELECT <columns> … WHERE …` plus the row lock, as without the option | nil: Owner returns every target row | A target whose memberships the relation statements moved is `Changed`, stamped and counted by `plan.Touch`; every other is `Unchanged`. `RelationRows` counts the memberships removed and added (each junction pair needs a unique key, which `ON CONFLICT DO NOTHING` relies on) |
| Assigns nothing: empty, or server columns alone | `SELECT <columns> … WHERE …` | nil | `plan.Writes` is false and every target is `Unchanged`: nothing changes |

A patch with columns and relations changes the memberships of every target row, changed and unchanged: `Update` renders the relation statements for the keys of both, in the same transaction. A row whose columns the patch leaves and whose memberships it moves is written all the same, with the option or without it ([membership writes](#membership-writes)).

"Unchanged" means the write would leave the column reading as it does: the stored value is compared with the value the update assigns — the expression the SET clause computes, so a merge that sets what a document already holds is unchanged and an append never is. A false "changed" costs a write; the comparisons are built never to report a false "unchanged".

| Column | PostgreSQL | SQLite |
|---|---|---|
| Any | `(col IS DISTINCT FROM <value> OR col::text COLLATE "C" IS DISTINCT FROM (<value>)::text)`, one operand however a caller combines it: the text a read returns, byte for byte, NULL equal to NULL. Every type quarry writes but a document and a decimal has one output text per value, so the text is the value. The equality types the placeholder as the column — an enum, a domain — since PostgreSQL types it at its first use and the WHERE precedes the SET clause | `col COLLATE BINARY IS NOT <value>` (`IS NOT` is null-safe on every SQLite version): byte for byte whatever collation the column declares (NOCASE, RTRIM), numbers by value under the column's affinity. A column of a type whose text spells one value more than one way — the rows below that say "by value" — must also differ by value: `(col COLLATE BINARY IS NOT <value> AND parse_canonical(col, '<kind>') IS NOT parse_canonical(<value>, '<kind>'))`, the form [`parse_canonical`](../quarrysql/README.md#change-comparison) gives two values of one value, which `ComposedPatch.Apply` compares too |
| Text (string fields, enum labels) | A change of case or accents counts where the column's equality ignores it: citext, a nondeterministic collation | The same, against NOCASE and RTRIM |
| Interval (a string field) | `1 day` and `24 hours` differ: equal intervals, other text | By text |
| Float | `-0` and `0` differ | By value; a REAL column stores `-0.0` as `0.0` |
| Decimal | By value, `col IS DISTINCT FROM <value>` alone: quarry binds and reads a decimal in one canonical text (`1.50` binds as `1.5`), and a `numeric(p,s)` column stores scale `s` whatever text is bound, so value equality is the read's equality. The one boundary: a scale another writer stored in an unconstrained `numeric` column (`1.50` where quarry writes `1.5`) is not part of the value, and a patch of the same number leaves it | By value: its canonical decimal text, as `parse_decimal` reads an INTEGER, a REAL or TEXT. A TEXT column holds decimals exactly, so a value another writer stored with a scale or an exponent (`1.50`, `0.15e1`) is the value `1.5` quarry writes. In a NUMERIC or REAL column the stored comparison, under the column's affinity, also leaves unchanged a value past 15 significant digits that the column rounds as it stores it, which reads back rounded either way |
| Timestamp | One instant, whatever offset the patch wrote | By value: one instant, whatever offset and precision the stored RFC 3339 text has |
| Civil date, UUID, time, interval, inet, cidr, macaddr | Their text: one value, one text. An `Interval` whose fields differ — `P1M` and `P30D`, `P1D` and `PT24H` (`1 day` and `24 hours` as PostgreSQL writes them) — counts as changed though PostgreSQL's equality, and every provider's interval filter, matches them ([interval equality](schema-configuration.md#interval-equality)), as SQLite and `Apply` compare it | By value: their canonical text (`core.NormalizeStored`), so a UUID in upper case or braces, a time `10:30:00.000`, an inet `192.0.2.1/32` and a MAC address `08-00-2B-01-02-03` are the values quarry writes, and an `Interval` compares by its fields as on PostgreSQL. A legacy midnight timestamp in a date column is no date's text: it counts as changed, and the write stores the date |
| JSON document | `col::jsonb::text COLLATE "C" IS DISTINCT FROM ((CASE WHEN false THEN col ELSE <value> END))::json::jsonb::text`, whatever the column's type, which the `CASE` gives the placeholder: jsonb's text, which is canonical — key order, whitespace and duplicate keys do not count; a number's scale (`1.0` against `1`), which a read returns, does. A `json` or `text` column compares as a `jsonb` one: a document whose stored text differs only in whitespace or key order counts as unchanged, although a read returns that text. A `text` column holding text that is not JSON fails the update (`invalid input syntax for type json`) | By value, as jsonb's equality compares: members sorted and unspaced, a duplicated member by its last value, and each number by its value (`1e2`, `100` and `100.0` are one, `-0` is `0`), exactly however many digits it takes. A number's scale does not count, since SQLite stores none ([stored documents](../quarrysql/README.md#stored-documents-and-arrays)): `1.0` written over `1` is unchanged here and a change on PostgreSQL. A row another writer stored in another spelling is unchanged and keeps that spelling; an update that skips nothing stores the one text. A stored document that is not JSON text, or not valid UTF-8, fails the update (`parse_canonical: document: decoding the stored document: …`) |
| What a type writes itself: a struct, map or list type that is a `driver.Valuer`, or whose pointer is, such as `pgtype.Timestamptz`, in a column neither declared a JSON type nor a native array | As stored, by the text the column's type gives each: `col::text COLLATE "C" IS DISTINCT FROM ((CASE WHEN false THEN col ELSE <value> END))::text`. The value may be no JSON, and the column's type may have no equality operator, as `json` has none; the `CASE` types the placeholder as the column without one. A `jsonb` column's text is one per document; in a `json` or `text` column another spelling of the same JSON is a change, and a `numeric(p,s)` column pads what it stores, so `1.5` written over `1.50` is one too. Declare the column JSON (`quarry.ColumnType(column, core.SQLJSONB)`) to compare it as a document ([`SkipUnchanged_ComparesWhatATypeWrites`](../internal/corpus/document_unique.go)) | As stored: `col COLLATE BINARY IS NOT <value>` |
| A document a merge or a member write changes ([document members](#document-members)) | Compared as `jsonb` text whatever the column's type (`jsonb`, `json` or `text`): the merge or the members are written over the stored document read as `jsonb`, whatever type wrote it | By value, as above, against the text `json_patch`, `json_set` and `json_remove` return |
| Native array | Its text: element by element, in order. Each element type quarry writes has one output text per value — a UUID in lower case, a timestamp in the session's zone, a date in its `DateStyle`, an inet without a host's `/32`, a macaddr with colons, an interval in its `IntervalStyle` — so the text compares each element by its value, the units of an interval and the sign of a float's zero included | By value: element by element, in order, each as its type's value (`[ "X" ]` against `["x"]` in a UUID array, a timestamp's offset, `5e-1` against `0.5` and `-0` against `0` in a float array, `P1DT0H` against `P1D`), an interval keeping its units |
| A slice of decimals (`[]decimal.Decimal`) | A document, not a `numeric[]`: its elements are strings, so `["1.50"]` and `["1.5"]` differ | The same |
| Cleared value | A slice or map field clears to empty, unchanged when already empty; others to NULL | The same |

A value the column rounds as it stores it — a timestamp finer than the column's precision, a decimal beyond a `numeric(p,s)` scale — is compared as the patch gave it, so sending it again counts as changed every time and writes what the column already holds. A document in a PostgreSQL `json` or `text` column is read as `jsonb` wherever a patch compares it, merges into it or writes its members, as a `jsonb` one is; a merge's or member write's jsonb result is stored as jsonb's text, cast to the type the dialect's catalog declares the column ([json and text columns](schema-configuration.md#documents-in-json-and-text-columns)). A stored document or array that is not JSON fails an update that skips unchanged rows on every store — PostgreSQL's cast to `jsonb`, SQLite's `parse_canonical` and `Apply` refuse it alike — and the resource refuses to read it; an update that compares nothing replaces it. A scalar that holds no value of its column's type, which only SQLite stores — text that is no UUID or timestamp, a legacy midnight timestamp in a date column, a BLOB — compares as stored there and in `Apply`, so it counts as changed and the write stores quarry's text; the resource reads only the legacy date, as its date. A value PostgreSQL's type holds that quarry's does not (a time of `24:00:00`, an infinite timestamp or interval) never equals one quarry writes, so it counts as changed too. A document number outside `numeric`'s range (more than 131072 digits before the point, or a display scale past 16383, such as `1e200000`), which a `json` or `text` column holds and a `jsonb` one cannot, fails a PostgreSQL update that compares it, stored or written, with `value overflows numeric format` (`22003`), as it fails a merge or member write into it; SQLite and `Apply` compare it exactly, and an update that compares nothing writes it. On SQLite, a column with no affinity (an untyped or `ANY` column) compares an integer and a real of one value as equal although a read reports their storage classes apart; scanned into the field's Go type they read the same. Each assigned expression runs up to twice in the WHERE for every target row and once more in the SET clause for the rows that change, so a merge costs up to three times what it does unguarded. On SQLite the WHERE calls `parse_canonical` twice for each row whose by-value column's stored text differs from the written one, and not at all for a row that holds it.

### Judging rows

`quarry.Judge(fn)` calls the application's function with the rows an update is about to write, under their row locks and before anything is written:

```go
judge := quarry.Judge(func(ctx context.Context, rows []quarry.JudgedRow[Product]) error {
	for _, row := range rows {
		// row.Key names the row, row.Stored is it as it stands, row.Patched as the patch
		// leaves it, and row.Patch.Findings() the constraints the patch breaks and
		// the document members it could leave as their type never writes them.
		err := validate(row.Patched)
		if err != nil {
			return err
		}
	}
	return nil
})
res, err := products.Update(ctx, parsed, quarry.ByID(id), scope, judge)
```

An error from `fn` stops the update, writes nothing to any row, and is returned as `fn` returned it, so `errors.As` and `==` find the application's own type. The option works on `Update` by any target, `UpdateBatch`, `Replace` and `Restore`; several `Judge`s run in the order given, and the first to refuse ends the update.

- **What it is called with.** One call holds every target row the scope admits, the ones the patch leaves as they are included, in no set order. A filter's rows and a batch's come together; each batch row's `Patch` is its own. With no target row it is not called, and the update reports none, as without it.
- **What `Patched` holds.** What the `UPDATE` returns, except for what only the database computes, which keeps its stored value: a computed column (`ReadExpr`), the `UpdatedAt` stamp and the call's `Stamp` and `StampSQL` columns, the version and the `Increment` columns. Three more differ in form: a value its column's type rewrites is the patch's own (a decimal before its column's scale, a string before its padding), an untyped document in a text column is the same document in other text, and a column the resource does not read (`ReadColumns`) and a relation field are empty, as in `Stored`. Two updates of one row are judged one after the other, the second against what the first wrote.
- **What it costs.** No statement when the update already reads its targets before it writes them: under `SkipUnchanged`, for a filter, several keys or a batch, and for a patch that writes members of a document. An update of one key without any of these sends one more, the locking read (`Current`).
- **What it cannot accept.** A null the column cannot hold (`Finding.Null`), since there is nothing to store, and a document member the patch could leave as its type never writes it (`Finding.Member`) stay refused after `fn` accepts the rows, with the finding's E2077. `fn` still sees the document the patch leaves, a missing member at its zero value, so a validator of whole rows answers "name is required" at `/profile/name` for a patch as it does for a create.
- **It runs while rows are locked.** Keep it quick, and read what it needs from the database before the update: it must not use the resource's provider, whose pool may have no connection left for it, and on which its statement would wait for a lock this update holds. SQLite has one writer, so every other write waits for it.
- **It may be called again.** A provider that runs an update again after a serialization failure (`RetryPolicy`; CockroachDB's default isolation makes this ordinary) calls it with the rows the new attempt read, so it must do nothing a second call would repeat, such as sending an event. An update `fn` refused is never run again, whatever its error wraps. Inside `Provider.Transact` the application returns the error itself, under [Transact's rule](writes.md#transactions-run-again).
- **A batch is judged whole.** `UpdateBatch` reads every chunk's rows, calls `fn` once with all of them, and only then writes the first chunk, so there is nothing to undo when a row of the last chunk is refused.
- **The builds refuse it.** `BuildUpdate`, `BuildUpdateBatch`, `BuildReplace` and `BuildRestore` return statements for the caller to run, and nothing would call `fn`. A create takes no `UpdateOption`, so the merge of `MergeExisting` into an existing row is not judged.

The routes take both options for each request: `exchange.WithPatchOptions` the parse's and `exchange.WithUpdateOptions` the update's ([exchange configuration](../exchange/README.md#configuration)).

## Composed updates

`BuildPatchSQL` is two steps, and a store that is not a SQL database takes the first. `patch.ComposePatch(parsed, opts...)` decides what the update writes: each column's operations folded as [SQL compilation](#sql-compilation) describes, columns in the order the patch first touches them, the server's stamped and counted columns dropped from the patch, the stamp and counters, the [document-member preconditions](#document-members) the stored row decides, and the relation operations. It refuses every patch `BuildPatchSQL` refuses, with the same error. `ComposedPatch.SQL(dialect, opts...)` renders it for a dialect; `BuildPatchSQL(p, d, opts...)` is exactly the two. Each step takes its own options ([configuration](#configuration)) and refuses the other's.

`ComposedPatch.Apply(row)` applies the update to one row's stored values:

```go
update, err := patch.ComposePatch(parsed, patch.WithAutoTimestamp("updated_at"), patch.WithIncrement("version"))
if err != nil {
	return err // what BuildPatchSQL returns for the patch
}
write, err := update.Apply(func(column string) (any, bool) {
	v, ok := stored[column]
	return v, ok
})
if err != nil {
	return err // a member precondition's E2077, as Update reports it
}
if skipUnchanged && !write.Changed {
	return nil // neither written, stamped nor counted
}
for i, column := range update.Columns() {
	stored[column] = write.Values[i]
}
```

A row's values are in the form a row stores them, `core.StorageValue`'s: NULL for nil, a nil pointer or a nil array; a date and a timestamp as their canonical text; a document, a geo shape or an array as its JSON text; anything else as its `driver.Value`. A SQLite column holds the same, a document or an array [respelled in the one text of its value](../quarrysql/README.md#stored-documents-and-arrays); a store that compares documents as text, for a unique index say, keeps `quarrysql.Canonical(value, "document")` too. `Columns` names the columns the SET clause assigns, in its order, and `RowWrite.Values` what each becomes, as the database writes it:

| Column | Written |
|---|---|
| A value, or a clear | The value in that form for the type its path declares; NULL, or the path's empty value for a slice or map field |
| A merge patch | RFC 7396 over the stored document, a NULL or non-object one as `{}` |
| `array_append`, or an add at the array's end, with no earlier whole write | The elements after the stored array's, a NULL one as `[]` |
| Members of a document | Each add, replace and remove over the stored document, in patch order |
| The stamp | Its instant's canonical text (`core.FormatTimestamp`) |
| A counter | One more than it holds; NULL stays NULL |

A patch that assigns no column of its own writes nothing, stamp and counters included. A row whose memberships such a patch's relation operations move is written all the same ([membership writes](#membership-writes)): `ComposedPatch.Touch()` is that write, the patch's stamps and counters alone, which `Columns` and `Apply` give as they give a column write's, so a store that is not a SQL database stamps and counts it by the same rule. A row that fails a precondition writes nothing, and `Apply` returns the first failing operation's `Precondition.Err`, the E2077 `Update` returns. `Apply` also refuses what it cannot write as a database does: a stamp of a SQL expression (`WithAutoTimestampSQL`), which only a database evaluates; a counter at `math.MaxInt64`, which PostgreSQL refuses as out of range and SQLite turns into a REAL the row then cannot scan, so the update fails on both; and a stored document or array that is not JSON text, which both databases refuse too, or a counter that is not an integer.

`RowWrite.Changed` is `WithChangePredicate`'s verdict over the patch's columns, the stamp and counters left out, compared as each engine's SQL compares them ([skipping unchanged rows](#skipping-unchanged-rows)), but for a document number's scale and the sign of a float array's zero, which only PostgreSQL's and CockroachDB's columns keep:

| Column | `Apply` compares |
|---|---|
| Text, enum labels | Byte for byte |
| Integer, decimal | By value |
| Float | By value, `-0` apart from `0`; SQLite's REAL stores `-0.0` as `0.0`, so a SQLite row holds no `-0` |
| Timestamp | By instant |
| Date, time, interval, inet, cidr, macaddr, UUID | By canonical text |
| Document | As `jsonb`'s equality compares it: key order and spacing aside, a number by its value (`1.0` is `1`, `1e2` is `100`, `-0` is `0`), exactly and at a cost linear in its literal, however many digits its value takes (`1e100000` costs what its seven characters do). PostgreSQL's and CockroachDB's updates write `1.0` over `1`, since a read returns the scale. A stored document that is not JSON text is an error, as on both databases |
| Native array | Element by element, in order, each by its type's value, `-0` as `0` in a float array and an interval keeping its units. PostgreSQL's and CockroachDB's updates write `-0` over `0`, since a read returns the sign. A stored array that is not JSON text is an error |
| A scalar that holds no value of its column's type, which only SQLite stores | As stored, as SQLite compares it: it counts as changed |

A document and an array compare through one implementation, `internal/canonical`, which SQLite's `parse_canonical` runs, so `Apply` and SQLite reach one verdict on any stored text; PostgreSQL compares a document as `jsonb` text whatever its column's type, and every other type by the one output text it has per value. A test in each provider's corpus (`ComposedPatch_ApplyAgreesWithTheDatabase`) runs every patch the corpus's other patch cases use, and more, on SQLite and PostgreSQL and through `Apply` over the row's stored values, among them values another writer stored in other forms (a decimal's scale in a TEXT column, a UUID in upper case or braces, a timestamp's offset, the value types' other spellings, an interval in hours, a document's key order, spacing and number forms in a `jsonb`, `json` and `text` column, document numbers of more than a thousand digits in other exponents, notations and scales, an array's spacing and its elements' forms for every element type, a slice of decimals): the rows match in `filter.ColumnValue`'s terms, the verdicts match on every case but a document's number written at another scale alone and an array's float zero written with the other sign, which PostgreSQL's and CockroachDB's updates write, and the refusals match code, message, path and index. It also runs a `text` column's document that is not JSON, which every engine and `Apply` refuse; a document number outside `numeric`'s range, which SQLite and `Apply` compare and PostgreSQL refuses; and on SQLite the scalars that hold no value of their type, which SQLite and `Apply` count as changed.

## JSON documents

A `map[string]any` or `json.RawMessage` field is a JSON document (`jsonb` on PostgreSQL, JSON text on SQLite, [one text per value](../quarrysql/README.md#stored-documents-and-arrays)); a struct field is too, once given `filter_ops`. Filtering one, whole or by its declared members, is in [queries](queries.md#json-documents) and [JSON paths](queries.md#json-paths). Patching one:

- Updates: a merge patch merges recursively in SQL on every dialect and in `ApplyValidatedPatch` — siblings survive, nested `null` deletes. Into a struct document column that holds no document, such as NULL, it writes the merged object whole, as its type writes it ([typed document behavior](#typed-document-behavior)); a map, typed or not, merges into `{}`, as RFC 7396 does, which for a typed map is the object its type writes. A JSON Patch to `/attrs/color` is refused (E2076); with a `/attrs/*` path pattern it parses, and its `add`, `replace` and `remove` compile to SQL on both dialects, siblings kept, failing with E2077 where RFC 6902 does ([document members](#document-members)).
- Typed documents have additional canonicalization and merge limits; see [typed document behavior](#typed-document-behavior).
- Empty JSON Pointer tokens address empty object keys, including intermediate keys, when the path schema allows them.

## Typed document behavior

For a document with required integer members `w` and `h`:

| Input | Behavior |
|---|---|
| A whole write of `{"w":9}`: a create (`ParseCreate`, a batch, `ServerCreateMap`, an upsert), a replace, or a JSON Patch `add` or `replace` at the column | Canonical whole value `{"w":9,"h":0}`, the same on every path |
| `{"w":null}` in a whole write | No value, as if `w` were left out: `{"w":0,"h":0}`. A map entry, or a list element within the document, sent as such a null is its element's zero value |
| Merge patch `{"w":9}` into an existing document, nullable or not | Updates `w`; preserves `h` |
| JSON Patch `add` or `replace` of a member below the column (`/dims/w` under a `/dims/*` pattern) | Writes the member whole, as a whole write of the field writes it: `replace /dims/w null` stores `0`, and a part of an object member is filled with its members' zero values. An empty value of a member the type leaves out when empty is E2077, since no value writes that document ([document members](#document-members)) |
| Merge patch `{"w":9}` into a column that holds no document (SQL NULL, or JSON that is no object) | Writes the merged object whole, as its type writes it: `{"w":9,"h":0}`, the document a whole write of it stores; on every provider and in `ComposedPatch.Apply` |
| Unknown member | E2077 rather than silently losing a field on Go decode |
| Merge deletes required `h` with `null` | E2077 because Go serialization would recreate `h` |
| Partial merge into a nullable struct member, or a typed-map struct value, of a stored document | Must supply members required if the old value is absent; otherwise E2077. The column itself is no such value: where it holds no document the merge writes the object whole |
| Merge patch object, or a JSON Patch operation below the column, for a struct or map type that writes itself (`driver.Valuer`, or its pointer is) in a column not declared JSON | E2077 when the patch parses, `WithPatchFindings` included: the column holds whatever text `Value` writes, which need not be JSON. The message names `quarry.ColumnType(column, core.SQLJSONB)` and, for a column of text or json, `storage:"text"` and `storage:"json"`, under which the column holds the type's JSON and takes both. An operation after one that writes the column whole applies to the value written ([types that write themselves](schema-configuration.md#types-that-write-themselves)) |
| Merge patch into a map keyed by an integer or by a type with text methods (`map[int]T`, `map[netip.Addr]T`) | Each member names the key encoding/json decodes it to (`"01"` is key 1, `"0:0:0:0:0:0:0:1"` is `::1`) and is stored under the name encoding/json writes for it; a name no key decodes from, or two names of one key, is E2077 |

Object merges into types with custom JSON encoding (`core.CustomJSON`, either encoding/json version's methods) are rejected, and so is a merge of a Go value of such a type (`MergePatchMap`); a `json.RawMessage`, at the top level or as a member of a declared or undeclared document, merges as a generic document. A struct's embedded fields merge as the fields encoding/json promotes; a name it resolves by depth is refused. A merge that deletes keys of a map the type leaves out when it is empty (`omitempty`), at any depth, drops the map where it leaves it empty, in the same statement, on every provider, in `ComposedPatch.Apply` and in `ApplyValidatedPatch`: `{"profile":{"labels":{"a":null}}}` of the last label stores the profile without `labels`, and into a profile without labels stores none, where RFC 7396 alone would leave `{}`. A map the type writes as `{}` when empty keeps it. Each refusal names what makes the change on its own path: a merge deleting a member the type writes again is told the zero value to send, or, where that value is null, which a merge cannot send, the JSON Patch `replace` of null; an empty member the type leaves out is deleted with null; a member that may be absent is supplied; an object of a type that codes itself is set whole with a JSON Patch `add`. A JSON Patch is told the `remove` or the `replace` that works. Use whole-document replacement for shapes whose merge cannot be represented consistently.

For declared JSON columns, replacement validates a fresh typed Go JSON decode before writing. Custom-codec subtrees retain their supplied JSON representation; ordinary typed objects still fill required members and honor field omission and `,string`. Integer/text map keys use their canonical JSON names, in a replacement and a merge alike, and colliding key forms are rejected. The stored result is one fresh decode of the actual SQL-bound JSON; validation never stores a custom decoder's transformed value by encoding it again.

A non-SQL-NULL document that decodes to a nil map, slice, pointer or interface is rejected before assignment; use `json.RawMessage` when explicit JSON null must be preserved. Top-level typed nil values follow the same clear semantics as nil input. An undeclared typed document is decoded into its Go type with encoding/json's rules, whatever decoder read the request (`core.WithJSONDecoder`), and a member the type does not declare is E2077 rather than dropped.

Keep undeclared document codecs stable across round trips. Do not use top-level `omitempty` / `omitzero` as storage metadata; that enclosing-field omission metadata is not a complete storage schema.

A top-level schema field exists for every operation even when its current JSON encoding omits it through `omitempty` or `omitzero`: replace and remove write it as direct typed application does, and test, copy and move read the value it holds, written as the field's tag writes it without the omit option (`""`, `null`, `"0"` for a `,string` zero). Nested JSON Pointers keep strict existence rules. A nil pointer target is an application error.

`ApplyValidatedPatch` writes a copy of the value it is given, never the value or anything it points to. Before it writes a field promoted from an embedded pointer, the copy gets its own copy of that parent, allocated when the pointer is nil, as encoding/json allocates it; later writes through the same parent land in that copy. The caller's row, and any pointer it kept to an embedded parent, keep their values whether the patch succeeds or fails part-way.

A patch never writes a field promoted through an unexported embedded pointer: reflection can neither allocate that pointer while it is nil nor point it at a copy while it is shared, so the copy could only be written by writing the caller's parent. Such a path is refused where it is declared, never offered to a request:

- `quarry:"patch"` on such a field, and `quarry:"server"` in the server patch schema, fail schema generation (`GeneratePatchSchema`, `GenerateServerPatchSchema`, and so `New`), naming the field and the embedded type. A document column reached that way is refused the same way, and so is a patch field whose document type holds, at any depth, a member promoted through an unexported embedded pointer: every value decodes into that type, which encoding/json cannot decode the member into ([fields and embedding](schema-configuration.md#fields-and-embedding)). A row scan has the same limit, so `New` refuses such a column it reads too.
- A path a `CustomizeSchemas` function adds that reaches such a field (an exact key, a member pattern such as `/attrs/*` on a document column reached that way, or a wildcard such as `/*`) fails `New`.
- A schema completed by hand for a standalone `patch.Applier` is checked with `Applier.CheckSchema`. Unchecked, `Apply` refuses the write with an error that is not a `core.Error` — the server's composition fault, not the request's, so `exchange.Problem` leaves it to the caller's 500.

Export the embedded type, or embed it by value: reflection sets the exported fields an unexported struct embedded by value promotes, as encoding/json does.

Document fallback encodes only the top-level fields the operations name, each under its patch name, and decodes only those they changed. Untouched values retain their hidden/private state and invoke no custom encoder or decoder. Touched composite fields are reconstructed from their JSON, so custom nonserialized state in a modified document is not a storage contract.

JSON Patch `test` checks the supplied document shape; missing struct members are not filled in to make a test succeed. A parsed operation is not a guarantee of application success: tests, missing runtime paths, copy budgets, and destination validation can still reject it. Persist read/modify/write results under a transaction, row lock, or version predicate appropriate to your storage.

## Configuration

`PatchSQLOption`s for `BuildPatchSQL`. `ComposePatch` takes the ones that decide what the update writes (`WithAutoTimestamp`, `WithAutoTimestampAt`, `WithMonotonicTimestamp`, `WithAutoTimestampSQL`, `WithIncrement`, `WithSetTimestamp`, `WithSetNull`, `WithFindingsJudged`, `WithTimeFunc`, `WithCatalogColumns`) and `ComposedPatch.SQL` the ones that decide how its SQL reads (`WithStartParam`, `WithTable`, `WithChangePredicate`); each refuses the other's ([composed updates](#composed-updates)):

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithStartParam(n)` | int | `0` | Placeholder offset: the first is `n+1`, as with `filter.WithStartParam` |
| `WithTable(table)` | string | none | The table the SET clause writes: each value written whole binds through the dialect's `AssignedParam(table, column, param)`, which a dialect typed by its database's catalog (`filter.Dialect.WithCatalog`) casts where the database cannot type the parameter itself, as CockroachDB cannot a domain-typed or a `CITEXT[]` column's in some pgx execution modes ([CockroachDB's differences](../quarrycrdb/README.md#differences-from-postgresql)). Without it each value binds as the database types it, and `filter.CockroachDialect`, which must be told each written column's type, refuses the write with `quarry.ErrCatalogUnchecked`, as it does a table its catalog lacks (`quarrycrdb.ReadCatalog`). `Resource.BuildUpdate` and `Resource.Update` pass the resource's table |
| `WithCatalogColumns(columns)` | `map[string]core.CatalogColumn` | none | The written table's columns as the catalog declares them, by name: a list type that writes itself (`driver.Valuer`) binds its elements to a column the catalog has as a native array, and what it writes to any other. Without it, a native array of such a type must be declared (`quarry.ColumnType`). A resource passes what its catalog check read |
| `WithAutoTimestamp(col)` | string | none | Also set `col` to the current time (once, even if the patch sets it) |
| `WithAutoTimestampSQL(col, expr)` | string, string | none | `WithAutoTimestamp` with `col` set to the SQL expression `expr` (the database's clock, `NOW()`) instead of a bound time — for a repository whose other writes stamp the database's clock |
| `WithAutoTimestampAt(col, at)` | string, `time.Time` | none | `WithAutoTimestamp` with `col` set to `at` rather than the clock's time |
| `WithMonotonicTimestamp(col, at, step)` | string, `time.Time`, `time.Duration` | none | `WithAutoTimestampAt` with `col` set to the later of `at` and the stamp the row holds plus `step`, `at` for a NULL one, evaluated on the row the update writes: the dialect's `MonotonicStamp` (`GREATEST($n, col + INTERVAL 'n microseconds')`, SQLite's `quarry_stamp`), and `ComposedPatch.Apply` alike (`core.StampAfter`). `step` is a positive whole number of microseconds, else `ComposePatch` refuses it; a column coarser than that steps by its resolution. `quarry.UpdatedAt` stamps so ([update stamps](schema-configuration.md#update-stamps)) |
| `WithIncrement(col)` | string | none | Also set `col` to `col + 1` (once, even if the patch sets it); repeat for each counter. `col` must be an identifier and differ from the timestamp column |
| `WithSetTimestamp(col, at)` | string, `time.Time` | none | Also set `col` to `at` as a change the update makes itself: unlike a stamp, written only beside a column the patch assigns, it is a column the update assigns, so an update whose patch assigns none still writes, stamps and counts its rows, and `WithChangePredicate` compares it. A soft delete writes its deleted column so. Each column is named once among the sets, stamps and counters |
| `WithSetNull(col)` | string | none | `WithSetTimestamp` with `col` set to NULL: a restore clears its deleted column so |
| `WithFindingsJudged()` | — | off: `ErrUnjudged` | Compose a patch with [findings](#keeping-broken-constraints), which the caller has judged against the row it leaves, refusing a `Null` and a `Member` itself; `ComposePatch` and `BuildPatchSQL` alone |
| `WithTimeFunc(fn)` | `func() time.Time` | `time.Now().UTC` | Clock for `WithAutoTimestamp` |
| `WithChangePredicate()` | — | off | Also render `PatchSQLResult.ChangePredicate`: true for a row the patch's columns change, over the SET clause's own placeholders and without the timestamp or increments; [Skipping unchanged rows](#skipping-unchanged-rows) defines its comparisons, each the dialect's `ChangedCondition`, or `ChangedDocumentCondition` for a document whose members the patch writes |

Parsers take a `*core.ParserConfig` (`MaxDepth` — pointer segments, and merge-patch nesting; `MaxDocumentDepth` — the nesting of the document a value leaves at its field; `MaxInputSize`; the JSON decoder; see [schema/configuration](schema-configuration.md)); `PatchSchema.MaxOperations` (default `50`) bounds operations per patch, merge patches counted as above (E2066), and `PatchSchema.MaxRelationValues` (default `1000`) the keys of one relation operation (E2119).

## Policy

A policy restricts the paths a patch may write and the values it may write there. It holds for every request it is given to, so it is built once, at startup:

```go
pc, err := patch.NewPatchPolicyConstraints(
	patch.ForbidPaths("/tenant_id", "/internal/**"),
	patch.ConstrainValues("/status", patch.ValueConstraint{AllowedValues: []any{"active", "inactive"}}),
	patch.ValidateWith(noControlCharacters),
)
```

A check that depends on who is asking is the request's own: a `patch.PatchValidator` (`func(op *patch.PatchOperation) error`) that closes over the application's identity of the caller, given to the parse with `quarry.WithPatchValidators`. quarry defines no identity and reads none:

```go
maintainer := caller.IsMaintainer() // caller: the application's own identity of the request's caller
closer := func(op *patch.PatchOperation) error {
	closing := op.Path == "/state" && op.Value == "closed"
	if closing && !maintainer {
		return errors.New("only a maintainer closes an issue")
	}
	return nil
}
parsed, err := issues.ParseMergePatch(body, quarry.WithPatchConstraints(pc), quarry.WithPatchValidators(closer))
```

| Option | Effect |
|---|---|
| `ForbidPaths(patterns...)` | Forbid writing the paths the patterns match (E2084). A pattern is a JSON Pointer whose tokens are each a literal, `*` (exactly one token) or `**` (zero or more): `/tenant_id`, `/internal/**` |
| `ConstrainValues(pattern, constraint)` | Restrict the values written at the paths `pattern` matches to a `ValueConstraint` (E2085) |
| `ValidateWith(validators...)` | `PatchValidator`s each operation must pass, in order, after the policy's paths and values: checks that hold for every request |

`NewPatchPolicyConstraints` checks the policy when it is built, so a bad pattern is a startup error and never a request's: it refuses a path pattern whose token holds `*` among other characters, a value constraint given twice for one pattern, a `ValueConstraint.Pattern` that does not compile, and a nil validator. The policy is immutable. `patch.ApplyPolicy(parsed, pc, validators...)` enforces it, then the request's validators, operation by operation, and records the policy on the patch (`AuditInfo`); a nil `pc` holds the patch to the validators alone. `quarry.WithPatchConstraints(pc)` and `quarry.WithPatchValidators(validators...)` apply both inside a `Resource`'s `ParsePatch`, `ParseMergePatch`, `MergePatchMap`, `ValidateOperations`, `ApplyPatch` and create parsers ([creates](writes.md#reading-a-create-body)). A validator's error refuses the patch with E2077, naming the operation's path, the error its cause (`errors.Is`); a nil validator is the server's error, before any operation is judged. A merge patch and a create body reach a validator as one operation per member. A refusal, the policy's or a validator's, is framed as a parse failure is: a JSON Patch operation's names its index, a member of a merge patch, a create body or a replace body its path alone, and a batch create's row its index in the batch. `AllowedValues` and `DeniedValues` compare as the path's scalar type orders it (`core.CompareCanonical`): numbers by value, a decimal path's exactly, a UUID in any spelling, a timestamp at its instant, an array path's elements as its element type; a document path, or one no schema types, compares as JSON (`core.JSONEqual`). `DeniedValues` also refuses a timestamp in the same microsecond as a listed one, as PostgreSQL rounds both (`core.MicrosecondTimestamp`), since a `TIMESTAMPTZ` column would hold the write as the denied value: `…05.0000004Z` is denied by `…05Z`, and is allowed only by itself. `PatchPolicyFromWritableFields` builds a policy forbidding every path a writable-field set leaves out.

Policy judges what each operation writes, not its envelope. A whole value writes every path below its own, a merge object writes the members it names, a `remove` writes null whatever `value` it carries, a `move` writes its source as well as its destination, and a `test` writes nothing.

- **Forbidden paths (E2084).** An operation is refused when a pattern matches its path. One that writes or reads a path whole — `replace`, `add`, `remove`, `array_append`, a relation's membership, a `move`'s or `copy`'s destination and source, a `test`'s path, a merge member whose value is not an object — is also refused when a pattern can match a path below it, so `{"op":"replace","path":"/attrs","value":{}}` is refused under `/attrs/secret`. A merge object is refused when it names a member chain a pattern matches, null included: `{"attrs":{"secret":null}}`. A pattern forbids the paths it matches and nothing inside them: `/attrs/secret` leaves `/attrs/secret/x` writable, `/attrs/secret/**` does not.
- **Value constraints (E2085).** Each path an operation writes is judged by its constraint: the path's own key, else the most specific pattern that matches it. A constraint below the operation's path judges the member at that sub-path of the written value: for a whole-value write an absent member reads as null, for a merge an absent member is untouched. On an array path (a schema path whose `DataType` is `array`, at a field or inside a document) a constraint judges each element, whichever operation writes them: a whole array, an `array_append`, and an element added or replaced by its own path (`/tags/-`, `/tags/0`); an array cleared, left absent, or an element removed writes no element. A write it cannot judge as an element is refused: a `move` or `copy` into an element, and any write inside one (`/tags/0/name`). `AllowedValues` and `DeniedValues` compare values as a filter compares the path's type: a number by value, a UUID in any spelling, a timestamp at its instant, an interval by value as PostgreSQL compares it ([interval equality](schema-configuration.md#interval-equality)). A respelling evades no denial: denying `P1M` denies `P30D` and `PT720H`, the same value, and allowing `P1M` allows them. Null is judged by `AllowedValues` and `DeniedValues`; `Pattern` judges strings and `Min` / `Max` numbers, and each refuses any other value. A `move` or `copy` into a path that has a constraint, or a constraint below it, is refused, since its value is read only as the patch applies; so is a merge into a path with a constraint of its own.
- **Affected paths.** `ParsedPatch.AffectedPaths`, and `AuditInfo`'s `affected_paths`, list every path the operations write: a `move`'s source included, a `test`'s path not.

`copy` / `move` validate the resolved source against destination nullability, normalization, and validators after preceding operations run. Copy budgets count every serialized source, including overwrites. These checks complement authorization; the application still decides who may modify the resource.

[Error catalog](http-errors.md#error-codes) · [Relations](relations.md#change-membership) · [Pair tables](pair-tables.md#update-membership)
