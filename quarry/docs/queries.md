# Filters and list queries

[Package overview](../README.md)

## Choose an entry point

Use `Resource.ParseFilter` for a JSON filter or `ParseRequestFilter` for an HTTP request containing JSON and flat field parameters. Both return a parsed filter; pass its AST to `filter.ListFilterAST` to build a list without reparsing it. Use `filter.NewSQLBuilder` when you only need a WHERE clause.

## Filter grammar

JSON filters (`{"status":"active","price":{"$gte":10}}`) and flat query parameters (`status=active&price_gte=10`, via `filter.QueryParamParser`) compile to the same operator map and the same validation. Predicates follow SQL three-valued logic: a predicate on a NULL field is generally UNKNOWN, so ordinary `ne`, `nin`, and `$not` comparisons do not match NULL rows. Empty membership lists and explicit null tests have their own semantics below. Backend-specific differences are documented rather than hidden.

| Operator | JSON | Query parameter | Meaning |
|----------|------|-----------------|---------|
| `eq` / `ne` | `{"f": v}`, `{"f": {"$ne": v}}` | `f=v`, `f_ne=v` | Equality; on JSON fields a document comparison (key order and `1` vs `1.0` irrelevant) |
| `gt` `gte` `lt` `lte` | `{"$gt": 10}` | `f_gt=10` | Ordering; strings by code point (`COLLATE pg_c_utf8` on PostgreSQL 17+ or `"C"` with `CollationC`, `BINARY` on SQLite), as keyset sorts are |
| `in` / `nin` | `{"$in": ["a","b"]}` | `f_in=a,b` | Membership; `[]` matches nothing / everything; the set binds as one parameter ([sets](#sets)) |
| `like` / `ilike` | `{"$like": "a%"}` | `f_like=a%25` | `%` any run, `_` one character, `\` escapes; `ilike` compares characters lower-cased (ASCII letters only under PostgreSQL's `CollationC`) |
| `contains` | `{"$contains": x}` | `f_contains=x` | String: literal substring. JSON: jsonb `@>`. Array: holds every element |
| `some` / `none` | `{"$some": {"$gte": 5, "$lt": 10}}` | — | Array: one element meets the condition / none does ([array elements](#array-elements)). Relation: a related row matches / none does ([relations](relations.md)) |
| `null` / `not_null` / `exists` | `{"$null": true}`, `{"$not_null": true}` | `f_null=true`, `f_not_null=true` | IS NULL / IS NOT NULL; one capability — declaring any allows all three |
| `near` / `within` / `intersects` | `{"$near": {"lat": 1, "lon": 2, "distance": "5km"}}` | — | Geo, WGS 84: PostGIS, SQLite through `quarrysql`'s functions, and `filter.Evaluate` decide them alike on a JSONB point; native `geography` / `geometry` storage needs PostGIS |
| `$and` / `$or` / `$not` | `{"$or": [{…}, {…}]}` | — | Boolean composition |

A field's object value is an operator object when one of its keys is an operator or every key starts with `$`; any other object is a JSON document compared for equality. A misspelt operator (`{"meta":{"$contain":{…}}}`) is therefore E2072, never a document no row equals, and a document whose keys all start with `$` is written as the operand of `$eq` (`{"meta":{"$eq":{"$ref":"x"}}}`).

Both forms name the same fields (`ResourceSchema.RequestField`, enumerated by `RequestFields`, which the schema document lists): the request fields (`quarry:"filter"`) and the resource's key, with the operators its type takes of `eq`, `gt`, `gte`, `lt`, `lte` and `in` (the *As the key* column [below](#type-capabilities), `filter.KeyOperators`): a boolean, network or [database enum](schema-configuration.md#database-enums) key takes `eq` and `in` alone, as a field of its type takes no range. The tenant and soft-delete columns are system fields only a [server policy](#policy-fields) names, the tenant column of a key with other columns included (one that is the whole key is a request field, as any key is); a request reaches deleted rows through `include_deleted` alone, and a filter on either column is E2071 in both forms. Flat parameters ANDed together build one operator map per field, so two that set the same operator are E2072 naming both: `status=a&status=b` coalesces to `$in`, and `status_in=c` beside it would otherwise replace it. `status=a&status_in=c` keeps both predicates.

Values normalize before any SQL is built: integers exactly (range-checked against the Go kind, floats beyond ±2^53 rejected), decimals to their canonical exact text ([decimals](schema-configuration.md#decimals)), UUIDs to canonical form, timestamps to RFC 3339 UTC with relative tokens (`now-7d`) resolved against the parser clock, JSON documents to a canonical form (their numbers within int64, or decimals a float64 holds exactly — E2073 otherwise, since SQLite would round them). See the sections below and [relations](relations.md).

## Type capabilities

`filter_ops` (and `core.GeneratorOptions.DefaultFilterOps`) may name only the operators the field takes, `filter.FieldOperators(field)`: its type's (`OperatorsFor(type, relation)`), a [database enum](schema-configuration.md#database-enums)'s equality, sets and NULL tests alone, and the NULL tests alone for a document of a [type that writes itself](#types-that-write-themselves) in a column not declared JSON. Anything else fails schema generation:

<!-- BEGIN rendered operators: edit the code, then go test -tags=unit -run TestDocTables -update -->

| Type | Operators | Default when `filter_ops` is omitted | As the key |
|---|---|---|---|
| string | eq ne gt gte lt lte in nin like ilike contains null not_null exists | eq ne contains like ilike in nin | eq gt lt gte lte in |
| int | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte in nin | eq gt lt gte lte in |
| float | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte in nin | eq gt lt gte lte in |
| decimal | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte in nin | eq gt lt gte lte in |
| bool | eq ne in nin null not_null exists | eq ne | eq in |
| timestamp | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte | eq gt lt gte lte in |
| date | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte | eq gt lt gte lte in |
| time | eq ne gt gte lt lte in nin null not_null exists | eq ne gt gte lt lte | eq gt lt gte lte in |
| interval | eq ne in nin null not_null exists | eq ne in nin | eq in |
| inet | eq ne in nin null not_null exists | eq ne in nin | eq in |
| cidr | eq ne in nin null not_null exists | eq ne in nin | eq in |
| macaddr | eq ne in nin null not_null exists | eq ne in nin | eq in |
| uuid | eq ne gt gte lt lte in nin null not_null exists | eq ne in nin | eq gt lt gte lte in |
| json | eq ne contains has_key null not_null exists | eq ne contains has_key exists null | not a key |
| array | contains some none every null not_null exists | contains some none every null | not a key |
| object | eq ne contains has_key null not_null exists | none | not a key |
| any | null not_null exists | none | not a key |
| geo | near within intersects null not_null exists | near within | not a key |
| string, `storage:"enum"` | eq ne in nin null not_null exists | eq ne in nin | eq in |
| relation | the target ID type's operators, without contains | eq ne in nin null not_null | not a key |

<!-- END rendered operators -->

The operator contract is shared where supported, and the [capability matrix](capabilities.md#filters-by-type) links the corpus cases that run each type's filters on each provider. Backend differences and relation limits are explicit below:

- A predicate on a NULL field is NULL, so `ne`, `nin` and `$not` never match NULL rows, and `$every` counts a related row or element its filter is NULL on as failing it, where `{"$none":{"$not":…}}` would not count it ([relations](relations.md#filter-by-related-rows)); `$in: []` matches nothing, `$nin: []` everything. A NULL operand or set member (programmatic ASTs only; the parser refuses one), whether `nil`, a nil pointer or a `driver.Valuer` whose value is NULL such as `sql.NullString{}`, is read as the statement binds it (`core.StoredValue`): a comparison with it is Unknown, as `x <> NULL` is, and as a set member it makes a miss Unknown, as `x IN (…, NULL)` does, on PostgreSQL, SQLite and in `filter.Evaluate` alike.
- Strings compare case-sensitively and order by code point. LIKE patterns: `%` any run, `_` one character, `\` escapes; a trailing `\` is rejected. `$like` is case-sensitive (SQLite: GLOB). `$ilike` compares each character lower-cased, PostgreSQL's ILIKE under `pg_c_utf8`: `İ` matches `i`, while `ſ` is no `s`, `ς` no `σ` and `µ` (micro sign) no `μ`, which Unicode case folding would equate. CockroachDB matches the same: its own ILIKE folds case as Unicode does, so quarry lower-cases both sides as PostgreSQL does instead. SQLite matches the same through `quarry_fold`: its own LIKE lower-cases ASCII letters alone, so quarry compares `quarry_fold(<field>) LIKE ?` with the pattern lower-cased in Go by the same mapping (`core.FoldText`). PostgreSQL columns under `CollationC` lower-case ASCII letters only. `$contains` is a literal substring. `MatchLike` is the reference matcher. A `$like` or `$ilike` pattern and a `$contains` substring are at most `MaxPatternLength` characters (default 1,024; an escape's `\` counts), E2073 naming the field beyond, from a JSON filter, flat parameters or a list body alike, so every provider and `filter.Evaluate` take the same patterns: SQLite matches no LIKE or GLOB pattern longer than 50,000 bytes, and its GLOB writes `*`, `?` and `[` in 3 bytes each and lower-casing lengthens some letters (`Ⱥ`, 2 bytes, to `ⱥ`, 3), so an unbounded pattern of 17,000 characters fails there and nowhere else ([parser options](schema-configuration.md#parser-and-generator-options)). A request string holding U+0000 or invalid UTF-8 (a value, pattern, set member, document key or member, search term) is E2073, and a cursor key holding one E2082: PostgreSQL refuses both in text and jsonb, and SQLite stores them as sent and ends a pattern at U+0000 (`core.CheckText`). The query string carries either as written; a JSON body's decoder refuses invalid UTF-8 itself and reads `\u0000` as the character. An update's target key (`ByID`, `ByIDs`, `ByKey`, a batch row's) holding either is `ErrKeyInvalid`, the server's error; `ParseKey`'s texts holding either are `ErrNoSuchKey`, since they name no row. Stored values are read as they are.
- JSON documents: `$eq` / `$ne` compare by value (key order and `1` vs `1.0` irrelevant, array order significant); `$contains` is jsonb `@>`. `$has_key` is jsonb `?`: the document has the key at the top level (whatever its value, null included), a top-level array has it as a string element, or the document is that string. `core.JSONEqual` and `filter.JSONContains` / `JSONHasKey` are the reference semantics; SQLite compiles the needle into `json_each` predicates. A plain object on a JSON field is equality, not an operator object. A document declared `storage:"json"` or `"text"` is read as jsonb on PostgreSQL and CockroachDB, whose `JSON` is `JSONB`.
- Intervals compare by value on every provider, as PostgreSQL's own `=` does: a month is 30 days and a day 24 hours, so `{"retention":"P30D"}` matches a row storing `1 mon`, `30 days` or `720:00:00`, `$ne`, `$in` and `$nin` agree with it, and so do an interval array's `$contains`, `$some` and `$none`. The row reads back the fields it stores (`P1M` as `P1M`). CockroachDB compares the value as an exact `DECIMAL`, since its own `=` disagrees on mixed signs, and SQLite through `parse_interval_key`; each is served by an index on that expression ([interval equality](schema-configuration.md#interval-equality)).
- Arrays: `$contains` holds every listed element (order and multiplicity ignored; a lone value is a one-element list). `$some` / `$none` / `$every` test the elements one at a time ([array elements](#array-elements)).
- Geo (WGS 84): `$near` is the geodesic distance on the WGS 84 ellipsoid, as PostGIS's `ST_DWithin` measures geography (Karney's algorithm, to nanometres); a stored latitude beyond a pole reads as geography coerces it (100 is 80). `$within` and `$intersects` test a box or a polygon (one ring) planar in longitude and latitude, as `ST_CoveredBy` and `ST_Intersects` test geometry in SRID 4326: the boundary is included, so for a point the two agree. Boxes must not cross the antimeridian. A JSONB point's `lat` and `lon` members are numbers, or strings holding numbers, as `(doc->>'lat')::float8` reads them (hexadecimal, `NaN` and `Infinity` included; a point holding NaN or an infinity matches nothing), and a duplicated member reads its last value; a point that is not an object, or lacks a member or holds a null one, is NULL. SQLite decides every geo operator through `quarrysql`'s functions ([quarrysql](../quarrysql/README.md#functions)); it and `filter.Evaluate` refuse native `geography` / `geometry` storage (E2115). A member holding anything else (a boolean, text float8 rejects, a number beyond its range) makes PostgreSQL refuse the query, where SQLite and `filter.Evaluate` read the point as NULL.
- Relations compile to correlated `EXISTS` / `NOT EXISTS`: `$eq x` — some related row is x; `$ne x` — none is; `$null: true` — no related rows.

Values normalize at parse (the AST carries canonical values): exact `int64` / `uint64`, finite `float64`, canonical decimal text, canonical UUID strings, RFC 3339 UTC timestamps with relative tokens (`now-7d`, `now+1h`) resolved, canonical JSON documents bounded by `MaxDepth` / `MaxArraySize`. Every relative token of one request resolves against one reading of the parser clock (a resource's `quarry.WithClock`, or `ParserConfig.Clock` for a parser used on its own): its JSON filter, its flat parameters, the policy `BuildList` applies and each related table's policy, however often a relation names it, so `{"$gte":"now","$lte":"now"}` can hold and `now-1h … now` is an hour. A list request keeps the instant it was parsed at, and its includes resolve at it too. An update plan (`BuildUpdate`, `BuildUpdateBatch`) reads the clock once when it is built: its `Owner`, `Current` and relation statements resolve the scope's policies at that instant, so `Current` locks the rows `Owner` compares and a membership change names the related rows the policy admitted. A parse or builder handed no instant reads its clock once. A field tagged `json:",string"` — a filter field, the primary key, or a relation's target key under its shorthands — takes its comparison and set operands as JSON strings holding the value (`{"id":"9007199254740993"}`), as it reads in responses; a bare JSON number is E2073 ([quoted values](schema-configuration.md#quoted-values)).

`filtertest` holds the conformance fixture — an entity with a field of every type, its rows and the expected rows per filter; a backend passes with `filtertest.Run(t, backend)`: every case must return exactly its rows, and any error fails it.

### Sets

A `$in` / `$nin` set, an array's `$contains` list ([array elements](#array-elements)) and a lookup's `WhereIn` list ([policy constraints](#policy-constraints)) bind as one array parameter, so a statement's parameter count is independent of the set's size (PostgreSQL caps a statement at 65,535 parameters). `MaxArraySize` alone bounds a set, and a set costs one condition whatever its size: raise `MaxArraySize` and `MaxInputSize` for an endpoint that filters by large sets.

| Backend | Column | [Path](#json-paths) |
|---|---|---|
| PostgreSQL | `col = ANY($1)` / `col <> ALL($1)`: each member binds as `$eq` binds it, as its canonical text but a float as the shortest text of the float64 it is (a `float32` member's widened value, so `{"$in":[0.1]}` finds what `{"$eq":0.1}` does in a `double precision` column), and the parameter takes the column's array type, so the column's own equality applies whatever type holds the field (a date a text column holds, a timestamp at the microsecond PostgreSQL rounds its text to, as `$eq` reads it) and its index serves the set; intervals `= ANY($1::text[]::interval[])` | `expr IN (SELECT unnest($1::text[]) AS v)` / `NOT IN`, the members' canonical text unnested to the type the path renders (`unnest($1::text[])::numeric`, `::boolean`) |
| SQLite | `col IN (SELECT +value AS v FROM json_each(?1))` / `NOT IN`; each member is read as an expression of no affinity (`+value`), as a bound parameter is, so the column's affinity applies to it as to `$eq`'s parameter and a set selects what `$eq` selects for each member, an integer a TEXT column holds included; floats encode as REAL (`1.0`, never `1`), decimals compare by key, `parse_decimal_key(col) IN (SELECT parse_decimal_key(value) FROM json_each(?1))` ([decimals](schema-configuration.md#decimals)), and intervals by theirs, `parse_interval_key` ([interval equality](schema-configuration.md#interval-equality)) | the same |

A path's set joins its members as a relation, which PostgreSQL hashes in every plan. A column's `= ANY` is served by an index on the column; without one, under a generic plan (pgx caches prepared statements, and PostgreSQL may plan one generically after five executions) it probes the array member by member for each row it scans, so index a column that large sets filter. No provider stores an integer above int64 ([integer storage](providers.md#integer-storage)): a `uint64` member above it is E2073 on every provider, before any statement runs.

## JSON documents

A `map[string]any` or `json.RawMessage` field is a JSON document (`jsonb` on PostgreSQL, JSON text on SQLite); a struct field is too, once given `filter_ops`. The document's own operators compare, contain and test it as a whole; its members filter, sort and facet once declared as [JSON paths](#json-paths). A row's document holds its numbers as stored, a `json.Number` in an `any` ([numbers in a stored document](schema-configuration.md#numbers-in-a-stored-document)):

<!-- output of Example_jsonDocuments -->
```text
{"attrs":{"$contains":{"color":"red","dims":{"w":10}}}}
postgres WHERE "products"."attrs" @> $1::jsonb … [{"color":"red","dims":{"w":10}}]
sqlite   WHERE (CASE WHEN "products"."attrs" IS NULL THEN NULL ELSE (CASE WHEN json_type("products"."attrs") = 'object' THEN (EXISTS (SELECT 1 FROM json_each("products"."attrs") je1 WHERE je1.key = ?1 AND (je1.type = 'text' AND je1.atom = ?2)) AND EXISTS … [color red dims w 10]
{"tags":{"$contains":["sale"]}}
postgres WHERE "products"."tags" @> $1 … [{sale}]
…
{"attrs.color":"red"}
[E2071] field 'attrs.color' is not filterable
```

The first holds when `attrs` holds these members, at any depth; SQLite, which has no `jsonb`, tests each member through `json_each`. The second holds when the native array holds every listed element. The third names a member no path declares, which is E2071.

- `{"attrs":{"color":"red"}}` is **whole-document equality**, not a partial match; use `$contains` for that. A `$gt` inside a `$contains` operand is data, a literal `"$gt"` key.
- `$has_key` is the key-presence predicate: `{"attrs":{"$has_key":"color"}}` holds when the document has a top-level `color`, whatever its value. A member deeper down is tested through a declared path: `{"attrs.dims.w":{"$null":false}}` holds when it holds a value of the path's type.
- `$null` / `$exists` on the document test the column, not a key: a stored JSON `null` and `{}` are both "exists". `{"$contains":{"color":null}}` finds an explicit JSON null.
- A declared member filters, sorts and facets like a column of its type ([JSON paths](#json-paths)); the whole document is no sort key. A [computed column](#computed-columns), or a `filter.FieldSchema` with your own `Expr`, is for an expression a path cannot express, such as a value computed from several members: quarry treats its SQL as trusted application code and leaves its typing and dialect to you.
- Index: `@>` is served by a GIN index (`jsonb_path_ops` is smaller when containment is the only query).

### Types that write themselves

A column of a struct, map or list type that is a `driver.Valuer`, or whose pointer is, holds whatever text `Value` writes ([types that write themselves](schema-configuration.md#types-that-write-themselves)), which need not be JSON or an array, so the database reads nothing inside it but whether it is NULL. Unless the column is declared JSON (`quarry.ColumnType(column, core.SQLJSONB)`, or the field's storage tag written out, `storage:"text"` for a column of text, `storage:"json"` or `storage:"jsonb"`), or a list's column is a native array, a filter, a sort or a facet that would read inside it is refused before any statement, its message naming the declaration that offers it:

- A struct, a map or a list of documents takes the NULL tests alone: `$eq` and `$ne` compare it as a JSON document, `$contains` and `$has_key` read its members, and `$some`, `$none` and `$every` its elements. Its type's default operators are narrowed to the NULL tests, which the schema document lists alone, and a request naming another is E2072 when it parses. A `filter_ops` naming another, a `paths` tag or an `elements` tag fails schema generation, and `Resource.WithPaths` (or `ResourceSchema.WithPaths`) below the column returns an error.
- The paths its type's members imply by their own tags (`quarry:"filter"`, `quarry:"sort"`, `facet`), and the element paths of a list of structs, are withheld: the schema document lists none, and a filter naming one is E2071, a sort E2079 and a facet E2071 when the request parses.
- A list of scalars keeps its operators and its facet, and the schema document lists them, since the [catalog check](operations.md#the-catalog-check) may find its column a native array, which holds the elements (`lib/pq`'s `StringArray` over `text[]`). Where it finds none, and always on SQLite, which has no arrays, unless the column is declared one (`core.SQLTextArray`), a condition on the elements (`$contains`, `$some`, `$none`, `$every`) is E2072 and the facet E2071 when the list is compiled, before any statement. The message names `quarry.ColumnType(column, core.SQLTextArray)` for text. SQL built for a dialect without the table's catalog (`BuildList` before `Provider.Check`) refuses such a condition with `core.ErrCatalogUnchecked`.
- The NULL tests read the column whole, on every such column. A struct whose storage tag declares a scalar (`storage:"scalar:string"`) is that scalar, the text `Value` writes, and takes its operators.

[`Valuers_FiltersOnMembersOnlyAsJSON`](../internal/corpus/valuer_filters.go) holds each refusal, the declared columns that take the same requests, and the schema document of both, on every provider; [`Valuers_StorageTagsDeclareJSON`](../internal/corpus/valuer_storage.go) holds columns the storage tag declares JSON to the same.

## JSON paths

A document column's typed members are filterable as dotted fields — `{"attrs.color": "red"}`, `{"settings.window.from": {"$gt": "now-1h"}}` — once they are declared. Requests never add paths.

| Declaration | Where | Paths |
|---|---|---|
| Struct (object) column | members tagged `quarry:"filter"` / `quarry:"sort"`, with `facet` beside `filter` (nested structs too, each step tagged) | `<column>.<member>`, by the members' JSON names; `filter_ops`, `facet`, `indexed`, `label` and `enum` on a member apply to its path |
| Map, `any` or `json.RawMessage` column | `paths:"color:string:filter+sort+facet;size:int:filter+indexed;dims.w:float"` | each `member.path:type[:caps]`; caps `filter` (implied), `sort`, `facet` (terms) and `indexed` |
| Per request (tenant custom fields) | `resource.WithPaths(filter.PathDecl{Path: "custom.tier", Type: core.FieldTypeString, Sort: true, Facet: &filter.FacetSchema{Type: filter.FacetTerms}})` — or, below a resource, `schema.WithPaths` / `sorts.WithPaths(schema, …)` | a copy-on-write view that parses, lists and updates like the resource, with the relations it declared; the shared resource is unchanged, and the view keeps its own copy of each declaration's `Ops`, `Facet` and `Enum`. A view has its resource's relations and is no relation's owner or target: a model relates definitions. The schema routes serve each request its view's document, with its own revision, when the resource is registered with `quarry.RegisterResourceViews` and the function that picks the view ([schema discovery](schema-configuration.md#schema-discovery)) |

Members are identifiers of 1 to `filter.MaxPathMemberLen` (64) characters of `[A-Za-z0-9_-]`, at most `filter.MaxPathDepth` (8) deep, typed string, int, float, decimal, bool, timestamp or uuid, or an array of one of those (`tags:[]string`, or a struct member of slice type). Operators default to the type's column defaults plus the NULL tests.

A path's value is the member when it has the declared JSON kind:

| Type | Member | Compared as |
|---|---|---|
| string | a JSON string | text, code-point order |
| int, float | a number member: a JSON number of at most 1000 digits in plain notation (`core.MaxDecimalDigits`, the most a cursor or a request carries: `1e400` and `1e-999` are numbers, `1e-1000` is not) | exactly, by value: `numeric` on PostgreSQL, a decimal in memory (`filter.PathValue` reads the member as a `json.Number` of its canonical decimal text), so `0.10000000000000001` is not `0.1`; on SQLite the INTEGER or REAL `json_extract` reads, so members one float64 apart compare equal there and `1e400` is `Inf` |
| decimal | a number member, or a JSON string in plain notation (`"9.50"`, not `"1e3"`) of at most 1000 characters | exactly, by value: `numeric` on PostgreSQL; on SQLite the member's JSON literal as written (`doc -> '$.price'`) through `parse_decimal_key`; `core.CompareDecimals` in memory |
| bool | true or false | boolean |
| timestamp | a UTC RFC 3339 string (`Z`, up to nine fractional digits — what `encoding/json` writes for a UTC `time.Time`) | its canonical text (`core.TimestampLayout`), so instants order correctly |
| uuid | a string that is a UUID once ASCII-lower-cased | lower-cased text |
| array of a type above | a JSON array | its elements of that type, each read as a member of the type is; elements of another kind are no elements, and an array with none is absent ([array elements](#array-elements)) |

Anything else is **absent**: a missing key, JSON null, another kind, a JSON number beyond the digit bound, a timestamp with another offset, a non-object on the way, a NULL column. Absent is SQL NULL on every backend, so the NULL rules above apply: `$ne` / `$nin` / `$not` never match it and `$null: true` does. Every member is an object key: `tags.0` is the member named `0`, absent when `tags` is an array, and a member named `null` is one like any other.

| Backend | Rendering |
|---|---|
| PostgreSQL | `CASE WHEN jsonb_typeof(doc -> 'a' -> 'b') = '<kind>' THEN (doc -> 'a' ->> 'b')[::numeric \| ::boolean] END`, one object key per `->`, which is NULL on an array or a scalar; a number member's text (numeric output, plain notation) also has at most 1000 digits once its fraction's trailing zeros go. `json` and `text` storage read as jsonb. Containment where it is exact, below |
| SQLite | `CASE WHEN json_type(doc, '$."a"."b"') IN (…) THEN json_extract(doc, '$."a"."b"') END`; a number member's literal as written (`doc -> '$."a"."b"'`) also has at most 1000 characters and no exponent, or `parse_decimal` reads it ([`quarrysql`](../quarrysql/README.md#functions)) |
| Go (`filter.Evaluate`) | `filter.PathValue(doc, field)` — the reference rule the SQL renderings are tested against row by row, and how `filter.Evaluate` reads a path |

On PostgreSQL a string, bool, int or float path of a `jsonb` column compares `$eq` by containment, `doc @> '{"a":{"b":v}}'`, and `$in` with at most `PostgresDialect.ContainmentMaxValues` members as `doc @> ANY($1::jsonb[])`, which a GIN index on the document serves (`jsonb_path_ops` suffices). Containment compares numbers by value and keeps a member holding an array apart from its elements, as the typed expression does, but it is False where the typed comparison is Unknown, so it is used only where an even number of `$not` (usually none) enclose the condition within its statement or subquery (`$and` / `$or` are monotone, so the statement is monotone in the condition there, and `$some` / `$none` and relation predicates select their elements and rows): there a row is selected exactly when it is with every Unknown condition False. Under an odd number of `$not`, and for decimals (a decimal member may be a string), the typed expression stays. An array path of strings, bools or numbers takes `$contains` by containment on the same terms, `doc @> '{"tags":["a","b"]}'`, and `$some` of an element `$eq` or `$in` (ContainmentMaxValues at most) at any polarity, as `(doc IS NOT NULL AND doc @> '{"tags":["a"]}')`: an element condition is never Unknown, and containment holds exactly when the array has an equal element. `SQLResult.Where` is therefore a selection predicate for a WHERE, ON or FILTER clause, not a value to negate or project.

A facetable path counts like a column: terms over its values, ranges over its numbers (`facet:"range:0-5,5+"` on a struct member, `PathDecl.Facet` per request); an absent member is in no bucket. An array path counts terms only, each row once per distinct element.

A path sort key orders like a nullable column (an array path is no sort key): an absent member is NULL, greatest (`NULLS LAST` ascending, `NULLS FIRST` descending), text members by code point. A cursor reads the member from the document's row column with the same value rule, so keyset pages walk forwards and backwards over paths; an int or float path's cursor carries the member's canonical decimal text, exactly as its JSON number holds it (an int path may hold a decimal member, and a member may lie beyond float64 precision), and a decimal path's its canonical text; a JSON number beyond the digit bound is absent, a NULL key in the cursor as in the SQL, so a page that ends on it resumes. PostgreSQL orders a number member as `numeric`, exactly, and seeks from the text through `DecimalOrder`, as a decimal path does, so members one float64 apart (`0.1` and `0.10000000000000001`) page apart without a row repeated or skipped. SQLite orders the member as the INTEGER or REAL `json_extract` reads it as, so such members tie and break on the next key, and seeks from the text cast `AS NUMERIC`, the same value. A cursor an earlier release minted, carrying the member as an int64 or float64, still resumes, from the value it carries: a float64 is the member rounded to a double (`0.10000000000000001` travels as `0.1`), so on PostgreSQL the resume can repeat or skip the rows whose members lie between the two, as that release did. `filter.KeyValueOrder` is that rule for any key, compiled once per key: `Read` reads a row's value, `Value` the value a cursor carries, and `Compare` orders two, which a memory backend uses to order rows, exactly as PostgreSQL does.

The rendered expression is immutable, so an expression index on `filter.FieldExpr(dialect, field)` serves it. A decimal path compares and sorts through `dialect.DecimalOrder(filter.DecimalMember(field.Path))`, which is `FieldExpr` on PostgreSQL and `parse_decimal_key(doc -> '$.price')` on SQLite, so index that; an index on a SQLite function needs the functions on every connection that writes the table. Declare the path `indexed` to lower its cost. A document column's storage is its `storage` tag: `jsonb` (default), `json`, `text`, or `scalar:<type>` for a struct the database holds as a scalar, such as a decimal library type without the `core.Decimal` method set, which then filters and sorts as that scalar and has no paths. Run `filtertest.RunPaths(t, schema, backend)` to prove a backend's paths. A merge patch into a typed document member reads back through its path on every backend; a merge into a document that may be absent (a pointer struct) must supply every member.

### Array elements

`$some` holds when one element of an array meets its condition, `$none` when none does, and `$every` when none fails it: an element the condition is unknown on fails it, as one it is false on does, and an array with no element matches. None of them is ever Unknown: an array that is NULL, empty, or (in a document) not an array has no elements. `$every` takes no empty condition (E2086), which every element meets.

#### Arrays of scalars

An array column (`[]string`, `[]int64`, …) or an array path (`paths:"tags:[]string"`, a struct member of slice type) takes a condition on one element: the element type's operators but the NULL tests, combined by `$and` / `$or` / `$not`, every comparison holding for the same element. `{}` holds for any element of the type.

```text
{"scores":{"$some":{"$gte":5,"$lt":10}}}                 a score in [5, 10)
{"tags":{"$some":{"$or":[{"$like":"a%"},{"$eq":"b"}]}}}  a tag starting with a, or b
{"tags":{"$none":{"$in":["spam","test"]}}}               no tag is spam or test
{"scores":{"$every":{"$lt":100}}}                        every score below 100, or no score
{"doc.tags":{"$some":{}}}                                the member holds a string
```

An array path's value is its elements of the declared type, each read as a member of that type is: `9.5` and `"10.50"` are both decimals, `7.0` an int, `"7"` no int. Elements of another kind are no elements, and a member with none is absent, so `$null` holds for it and `$contains` on it is Unknown. An array column keeps SQL's rules: `$contains` is Unknown on a NULL column and False on an empty one, unless it lists nothing. A NULL element of an array column, which a PostgreSQL array holds whatever the Go type is, is no element: the SQL renderings skip it, and `filter.Evaluate` reads it as SQL does, so `$every` neither counts it nor fails on it.

<!-- output of Example_arraysOfScalars -->
```text
{"scores":{"$some":{"$gte":5,"$lt":10}}}
postgres WHERE EXISTS (SELECT 1 FROM unnest("orders"."scores") AS elem1__(v) WHERE elem1__.v IS NOT NULL AND (elem1__.v >= $1 AND elem1__.v < $2)) … [5 10]
sqlite   WHERE EXISTS (SELECT 1 FROM json_each(CASE WHEN json_type("orders"."scores") = 'array' THEN "orders"."scores" END) AS elem1__ WHERE (CASE WHEN elem1__.type IN ('integer', 'real') THEN elem1__.value END) IS NOT NULL AND … [5 10]
{"doc.tags":{"$some":{"$like":"a%"}}}
postgres WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof("orders"."doc" -> 'tags') = 'array' THEN "orders"."doc" -> 'tags' END) AS elem1__(v) WHERE (CASE WHEN jsonb_typeof(elem1__.v) = 'string' THEN (elem1__.v #>> '{}') END) IS NOT NULL AND … [a%]
sqlite   WHERE EXISTS (SELECT 1 FROM json_each(CASE WHEN json_type("orders"."doc", '$."tags"') = 'array' THEN "orders"."doc" END, '$."tags"') AS elem1__ WHERE (CASE WHEN elem1__.type = 'text' THEN elem1__.value END) IS NOT NULL AND … [a*]
```

PostgreSQL unnests an array column and reads a path's elements with `jsonb_array_elements`; a `jsonb` array path of strings, bools or numbers keeps containment where the condition is two-valued ([JSON paths](#json-paths)). SQLite reads both through `json_each` over the JSON text, each element by its JSON type, a decimal element's literal as written; an array path's number elements are number members, and an array column's are its numbers, as `filter.ColumnValue` reads them. A memory backend evaluates the Go slice or the decoded JSON array with `filter.Evaluate`, each path element as `filter.PathValue` reads it.

`$contains` binds its list as one [set](#sets) parameter and counts: `((SELECT count(DISTINCT <typed element>) FROM <elements> WHERE <typed element> IN (<set>)) = (SELECT count(DISTINCT v) FROM (<set>) AS elem1__set))`, the two uses of `<set>` reading the one parameter. The distinct elements equal to a listed value number as many as the distinct listed values exactly when each has an equal element, so repeats in either are irrelevant, and the statement's size and parameter count are independent of the list's: one EXISTS per value would pass SQLite's expression depth (1,000) and PostgreSQL's parameter limit. The set is hashed (PostgreSQL) or indexed (SQLite) once per statement; each row reads its own elements. On PostgreSQL an array column keeps `col @> $1`, and a `jsonb` array path of strings, bools or numbers keeps containment where the condition is two-valued ([JSON paths](#json-paths)).

An array path is no sort key, and its facets are terms only; schema generation refuses either.

#### Arrays of objects

A JSON array of objects filters by its elements: every predicate inside one `$some` holds for one element, `$none` holds when no element satisfies them, and `$every` when no element fails them. An element without a member the condition compares, an object lacking it or an element that is no object, is one the condition is unknown on, so it fails `$every` and is no element `$none` of the condition's `$not` counts. Element paths are declared like paths — the members tagged `quarry:"filter"` of a slice-of-struct document's element type, or an `elements:"by:string;priority:int"` tag on any JSON array — and named by their member path inside the element (`dims.w`).

<!-- output of Example_arraysOfObjects -->
```text
{"items":{"$some":{"sku":"a","qty":{"$gt":2}}}}
postgres WHERE EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof("orders"."items") = 'array' THEN "orders"."items" END) AS elem1__(v) WHERE ((CASE WHEN (jsonb_typeof(elem1__.v -> 'qty') = 'number' AND … <= 1000) THEN (elem1__.v ->> 'qty')::numeric END) > $1 AND elem1__.v @> $2::jsonb)) … [2 {"sku":"a"}]
sqlite   WHERE EXISTS (SELECT 1 FROM json_each(CASE WHEN json_type("orders"."items") = 'array' THEN "orders"."items" END) AS elem1__ WHERE ((CASE WHEN (json_type((CASE WHEN elem1__.type = 'object' THEN elem1__.value END), '$."qty"') IN ('integer', 'real') AND … IS NOT NULL)) THEN json_extract(…) END) > ?1 AND (CASE WHEN json_type(…, '$."sku"') = 'text' THEN json_extract(…) END) = ?2)) … [2 a]
```

PostgreSQL tests the element's `sku` by containment and reads `qty` as a number only where it is one; SQLite reads each member by its JSON type.

An element that is not an object has no members, so a mixed array (`["a", {"sku":"a"}]`) is tested on its objects, and a string element is a JSON string even when its text is an object's JSON. `filter.Evaluate` tests the condition on each element of the document as a `filter.ElementRow`, which reads element paths on the decoded element, or on a `filter.Document`'s element in place. A `$some` / `$none` with no condition (`{}`) has no child and holds for any element; `$every` takes none (E2086). `filter.ElementRow` takes decoded JSON or a `filter.Document`, and refuses an element of any other type, as `filter.Evaluate` refuses an array a `filter.Row` holds as anything but `[]any`, or a document held as anything but decoded JSON. `filter.PathValue` reads a column's document, decoding a string as JSON text, so it refuses an element path.

An element predicate, on either kind of array, costs 10 (1 when the array is tagged `indexed`) plus its condition. `filtertest.RunArrays(t, schema, backend)` proves a backend's scalar arrays.

## Evaluating outside SQL

A backend that holds rows in memory evaluates a parsed filter with `filter.Evaluate(ast.Root, row)`, the reference evaluator: it returns the row's `filter.Truth` (`True`, `False` or `Unknown`) under the rules the SQL dialects render, and the row is selected only on `True`. `filtertest` runs every conformance case on it beside SQLite and PostgreSQL.

```go
row := filter.ColumnRow(func(column filter.ColumnRef) (any, bool) {
	v, ok := columns[column.Column] // the Go values stored under each column of the table
	return v, ok && column.Table == table
})
truth, err := filter.Evaluate(parsed.AST().Root, row)
if err != nil {
	return err
}
selected := truth == filter.True
```

| Rule | Meaning |
|---|---|
| NULL | a comparison with a NULL value or an absent path member, or with a NULL operand (`nil`, a nil pointer, a NULL `driver.Valuer`), is `Unknown`; `$and`, `$or` and `$not` are three-valued, so `$ne`, `$nin` and `$not` never select it |
| Empty sets | `$in: []` is `False` and `$nin: []` `True`, NULL or not |
| Order | each type's one order, `core.CompareCanonical`, which keysets, key order and patch policies share: numbers and decimals by exact value, a stored float's or decimal's NaN greater than every number ([non-finite numbers](#non-finite-numbers)), a float32 field's values at float32 precision, as its column holds them, so a patch policy's `0.1` names the `0.1` a float32 path writes; strings by code point; UUIDs, timestamps and dates by canonical text, so a UUID's bytes (PostgreSQL's uuid order, and the lowercase text SQLite compares), a timestamp's instant and a date's day in any spelling; booleans false before true |
| Documents and arrays | jsonb's `=` and `@>` (`core.JSONEqual`, `JSONContains`, `JSONHasKey`); an array column `$contains` every listed element; `$some` / `$none` / `$every` over the elements, never Unknown |
| Patterns | `$like` / `$ilike` as `MatchLike`; `$contains` on a string is a case-sensitive substring |
| Geo | `$near` by the WGS 84 geodesic distance, `$within` / `$intersects` a box or polygon with its boundary, as PostGIS decides them on a JSONB point; a NULL point is `Unknown`; native `geography` / `geometry` storage is E2115 |
| Unknown | SQL's unknown (`filter.UnknownConstraint`) is `Unknown` |
| Not evaluable | a membership or raw-SQL predicate is `Unknown`, so it never admits a row its SQL would refuse; a relation predicate is `filter.ErrRelationUnresolvable`: only SQL evaluates memberships and relations |
| Refusals | a filter the SQL builders refuse is refused with their error, whatever the row: `Evaluate` compiles the filter first (`filter.CompileFilter`), so a refused condition under a sibling that decides the row is refused too, as the builder refuses the statement before it runs; so are an operand its field's type does not hold and a relation predicate |

A caller evaluating many rows compiles the filter once with `filter.CompileFilter` and calls `CompiledFilter.Evaluate` on each row, which reads no operand or set again.

A `filter.Row` returns each field's value in the canonical domain filter values normalize to (`filter.Row` documents it). `filter.ColumnRow` reads a row stored as Go values by column — the `filter.ColumnRef` a field reads (`FieldSchema.ColumnRef`): `Column` of `Table`, a path's document column, or `Expr` alone for a computed field, held as the field's own strings so a lookup builds no name per row (`ColumnRef.String` is the `table.column` name, for a row keyed by it) — converting each with `filter.ColumnValue` (drivers' `Valuer`s, decimals, times and UUIDs as SQL compares them; JSON text decoded) and each path with `filter.PathValue`; a column the row lacks is an error, never NULL. JSON text is read on every read, once for each condition on its paths; a store that evaluates many filters over the same rows reads each document once with `filter.DecodeDocument` (or `filter.DecodeDocumentString`, which shares the string it reads) and returns a pointer to the `filter.Document` for its column, which every reader of a document (`PathValue`, `ColumnValue`, `ColumnRow`, `KeyValueOrder`, `FacetKeys`, `Evaluate`) takes as it takes the text. A `Document` holds no pointer but its text and its fixed-size entries, so the collector scans neither, and a path's member is compared, sorted and faceted from its entry without allocating; a `Document` value rather than a pointer is copied to the heap on each read. `filter.RowFunc` adapts any other source. Run `filtertest.Run`, `filtertest.RunPaths`, `filtertest.RunGeo` and `filtertest.RunPolicy` (with `sql` false, which skips the cases only SQL evaluates) to prove a row adapter.

## Lists and keyset pagination

A list endpoint declares its resource once, on the application's provider — `quarry.New[T](provider, table, PrimaryKey, TenantColumn, DeletedColumn, PageSize, AcceptParams, ParserOptions)` — and serves each request in two calls, `ParseList` and `List`, which runs the next two steps on the provider:

1. `ParseList(url.Values)` reads every `filter.Param*` parameter into a `*ListRequest`: the JSON filter ANDed with the flat field parameters and bounded as one expression, sort, cursor, page size (missing: the default; above the maximum: clamped; malformed or not positive: E2067), `include_total` (`exact` or `estimated`, [totals](#totals); anything else is E2067, `true` included, and so is `exact` on a resource that answers estimated totals alone), `include_deleted` (a boolean; anything else is E2067, as is `true` on a resource that keeps no deleted rows, which its schema document's `list.deleted_rows` states), search (`search`, or the parameter the resource advertises with `core.WithSearchParam`, [given once](http-errors.md#search-parameter); E2067 on a resource without search fields), facets (unknown or not facetable: E2071), includes (unknown: E2071; not an includable relation: E2083), expansions and their masks `fields[relation]` ([expand related rows](relations.md#expand-related-rows): unknown, a second hop or a mask name that is no field of the target: E2071; not an expandable relation, or more than `filter.MaxIncludes` relations included and expanded: E2083; a mask of a relation not expanded, or a page too large for the expansions' share of `MaxExpandRows`: E2067) and the [field mask](#field-mask) (a name that is no field of the response: E2071). A parameter that is none of these, not a filterable field and not accepted with `AcceptParams` is E2071, so a misspelt filter cannot return an unfiltered list. Off HTTP — an RPC, a message, a saved view — build a `ListInput` (the JSON filter, `FieldFilters` keyed `field` or `field_<op>`, sort, cursor, page size, flags and name lists) and call `ParseListInput`: `ParseList` is that call behind a query-string adapter, with the same limits and codes; a `ListInput` page size of zero is the default and a negative one E2067. An endpoint with page sizes of its own gives them where it reads the request, in every form of it: `ParseList(query, quarry.PageBounds(25, 100))`, and the same option to `ParseListInput`, `ParseListBody`, `ParseListRequest` and `ParseListPost`; `exchange.WithListOptions(quarry.PageBounds(25, 100))` gives it to every list a resource's routes serve. In `PageBounds(def, max)`, `def` is the page of a request that names no size. It replaces the default of the resource's `PageSize`, smaller or larger, since a client may ask for any page up to the maximum anyway. `max` only lowers the resource's maximum, a size above the lower of the two is clamped to it, and `def` is held to it too. Of several `PageBounds` the least `def` and the least `max` hold, in any order. Lists the server reads for itself keep the resource's sizes, and so does the schema document, which describes the resource rather than one endpoint. Bounds that are no bounds (a default that is not positive, or above the maximum) fail the parse with a plain error, the server's.
2. `List(ctx, req, quarry.Scope{Tenant, Governance, Policy, IncludeDeleted})` compiles it under the server's decisions (`BuildList(req, scope)`, which returns the plan without running it), in the provider's dialect. It compiles only a request the same resource parsed: a `ListRequest` holds its fields behind methods (`Filter()`, `Sort()`, `PageSize()`, `Fields()` and the rest) and the schema that parsed it, and another resource's request, a `WithPaths` view's or its base's included, is `quarry.ErrForeign`. It applies the tenant floor (or governance in its place), soft-delete masking unless `IncludeDeleted`, and the policy, ANDed with the request; the key as the final keyset column; the count, the estimate and the facets when asked; [computed columns](#computed-columns) as the provider's dialect's expressions. A tenant-scoped resource without `Scope.Tenant` or `Scope.Governance` is `ErrTenantRequired`; a governed list holds each row's relations to the row's own tenant instead ([Governed lists](relations.md#governed-lists)). `Scope.Tenant` is the tenant key's text, normalized once and bound as one value at every tenant column the resource reaches, its relations' at any depth included ([Tenant key](relations.md#tenant-key)): a string, a UUID's canonical text, or an integer from its decimal digits with an optional minus sign (`"44"`), range-checked against every integer column's Go kind. Text one of those columns cannot hold is `ErrTenantInvalid`, the server's mistake rather than the request's. The `*ListPlan` holds `Page` (the full `SELECT` of the resource's `Columns`), `Fragment` (its `WHERE … ORDER BY … LIMIT` alone, for a caller's own projection, bound with `Page`'s `Args`; a value the table holds in no column is usually better declared with `quarry.ReadExpr`, which `Page` then selects), `Count`, `Estimate` and `EstimateThreshold` ([totals](#totals)), `Facets`, `Include` and `Keyset`.
3. `List` then runs `Page`, `Count` and `Facets` together, builds the page from the rows (`Page(rows, plan)`), and runs the include statements for the page's keys (`IncludeQueries(plan, keys)`), tenant-scoped as the list was, each read with its `Scan` into `Page.Relations` (and `Page.Truncated` for owners cut at the cap). An expansion reads its relation's include and then the target's rows those keys name, into `Page.Expanded` ([expand related rows](relations.md#expand-related-rows)); `BuildList` refuses a request that expands, since its plan holds no statement for the rows. On a SQL provider each of those statements reads the database as it finds it; `List(ctx, req, scope, quarry.OneSnapshot())` reads them all from one snapshot, so the total, facets and includes describe the state the page was read from ([Providers](integrations.md#providers)). A list composed into the application's own SQL builds its page with `Page` (or `PagePointers`) the same way.

### Totals

`include_total` asks for the size of the population the list matches: its filter, policy, search and tenant, without its cursor, which `page_info.total_count` carries.

- **`exact`** counts it: `SELECT COUNT(*)` over the same `WHERE`, which on a large table reads every matching row.
- **`estimated`** asks PostgreSQL's planner instead: `EXPLAIN (FORMAT JSON) SELECT 1 FROM <table> WHERE <the count's WHERE>` with the count's bound values, read from the top plan node's `Plan Rows` (`filter.ScanEstimate`). It plans the rows behind the count rather than the count, whose top node is its aggregate, estimated at one row. An estimate at or above the resource's threshold is the total, and the page says so with `page_info.total_count_estimated: true`. Below it the provider counts, in the next round trip, and the member is left out: a small population is where the planner errs most against the truth and where a count costs least. Every other provider counts an estimated total exactly and leaves the member out: SQLite's plan holds no row estimate, and CockroachDB's `EXPLAIN` has no JSON form and its text carries no format promise.

The threshold is `quarry.EstimateThreshold(n)` on the resource, `quarry.DefaultEstimateThreshold` (10,000) by default; 0 answers every estimated total with the estimate, and a negative one is refused by `New`. `List(ctx, req, scope, quarry.ExactBelow(n))` overrides it for one list, a choice the server makes and no request can. An estimate is only as good as the table's statistics: [estimated totals](../quarrypgx/README.md#estimated-totals) covers `ANALYZE` and what a stale estimate looks like. Under `OneSnapshot` the estimate and the count below the threshold run in the list's snapshot, as the count does. The stage observer reports the estimate as `StageEstimate` (`estimate`), and `ListPlan.Describe` describes it, and the count after it, whether the count runs or not. Facets are always counted.

Two resource options govern the totals a request may ask for. `quarry.TotalsUpTo(n)` bounds the count behind every total at n rows, n at least 1: an exact total, and the count an estimated total runs in the estimate's place, below the threshold on PostgreSQL and always on SQLite and CockroachDB, which do not estimate. The count is `SELECT COUNT(*) FROM (SELECT 1 FROM <table> WHERE … LIMIT n) AS bounded`, so a population of n rows or more counts n, and the page flags that total `page_info.total_count_at_least`: the list matches n rows or more. A population of exactly n counts n flagged too, since the bounded read cannot tell it from a larger one. An estimate at or above the threshold is the planner's and unbounded, and never flagged. `quarry.EstimatedTotalsOnly()` refuses `include_total=exact` with E2067 on `include_total`, from a query string, a list body and a `ListInput` alike, and answers `estimated` as without it. On SQLite and CockroachDB an estimated total is a count, so it costs what an exact one does unless `TotalsUpTo` bounds it too. Both hold every request the resource's parsers read: a list, a list for its total alone (`page_size=0`), `Count` of a parsed request, and `Query.Count`, which `EstimatedTotalsOnly` refuses. `Count` of a nil request counts every row, and `Count`'s `UpTo` replaces the bound for one count: those are the server's own counts, which no request asks for. The schema document's `list` section states both: `totals`, the `include_total` values a request may give, and `totals_up_to`, the bound, absent when a count reads every row. The OpenAPI document's `include_total` enum is `totals`, and its description states the bound ([quarryopenapi](../quarryopenapi/README.md)). Without either option every total a request asks for is answered and counts every matching row.

**What totals and facets cost.** `MaxCost` ([query costs](operations.md#query-costs-and-limits)) prices a filter's conditions alone. Neither a total nor a facet counts against it, and a list for no rows (`page_size=0`) asks for them without reading a page. An exact total reads every row the filter, policy, search and tenant match, unless `TotalsUpTo` bounds it. A facets request reads the same population once, into the facet statement's `quarry__base`, and then aggregates every row of it once per facet: a terms facet groups the rows' values and orders the groups by count, a list facet groups each row's elements, a range facet buckets each row's number, and a relation facet joins each row to its junction pairs. A terms facet's limit (`terms:20`) bounds the buckets it returns, not the rows it reads. A request naming k facets, at most the resource's facetable fields since repeats are dropped, over a population of N rows reads N rows and aggregates N rows k times, more for list and relation facets, and no option bounds N. Serve facets (`quarry.OperationFacets`) on a resource whose filtered population the database can afford to read, and index the filters that narrow it.

### Field mask

`fields` (`ListRequest.Fields()`) names the members each item of the page returns, by name under the field-name tag (`json` by default). `ParseList`, `ParseListInput` and `ParseListBody` refuse a name that is no field of the response with E2071 and `{"field": name}` in the details, as they refuse an unknown facet, so `?fields=nmae` fails instead of returning items without the member the client expects. A field of the response is a field whose column the resource reads, a [computed column](#computed-columns) included, or a field with no column (`db:"-"`, a relation field), which the service fills itself. A field the field-name tag hides (`json:"-"`) is no field of the response, and neither is a field whose column `ReadColumns` leaves out, query-only columns included: it is zero in every item. The error for either reads as it does for a name the type lacks, so it does not tell a client which fields the server withholds. A mask names top-level members; a path into a document is no field. An expanded relation's rows take a mask of their own, `fields[<relation>]`, naming the target resource's response fields, which the list's `fields` does not narrow; its rows read only those columns and the target's key, under `List` and `ListPartial` alike ([expand related rows](relations.md#expand-related-rows)).

`ListPartial(ctx, req, scope)` reads the page under the mask. Its `SELECT` reads the columns of the fields the mask names and the ones the page needs whatever the mask names: the key, which the includes are read for, and the sort's columns, which the cursors are minted from (a computed column through its expression, as `Columns` reads it, and a document whose member the sort orders by whole). A field with no column adds none. It returns `*filter.Page[quarry.Partial[T]]`, whose cursors, total, includes, expanded rows and facets are the ones `List` returns for the request. Each item's `Item` is the row as its selected columns hold it, and the item carries the fields the mask names: `Has(field)` reports one, `Fields()` lists them, and it encodes (`MarshalJSONTo`, and `MarshalJSON` for an encoder that calls only that) as `Item` does under `encoding/json`, narrowed to the members those fields encode as. A field the mask leaves out is absent rather than a zero value the row does not hold: its column is not read, so `Item` holds its zero value, which the item does not carry. `Item` holds the key and the sort's columns too, read for the page; they are carried only when the mask names them. Without a mask every column is read and every field carried. The list route (`exchange.Routes`) lists a request with a mask this way, and the binding writes the partial page as it encodes; quarry's tests hold its bytes to the `List` page of the same request with each item narrowed to the mask. A wide row read under a narrow mask is several times cheaper, and an unmasked `ListPartial` costs what `List` does, since each item encodes straight into the page's encoder ([cost](operations.md#index-and-query-design)).

`List` reads every column the resource reads whatever the mask names, and the plan's `Page` statement selects them all: `Page(rows, plan)` returns whole items, and the service applies the mask, dropping the members it leaves out when it writes the response. An empty mask returns every field. A service that answers a `List` page under the request's mask keeps, of each item, the members `encoding/json` writes for the masked fields, as its encoder wrote them, and the cursors, total, includes, expanded rows and facets of the unmasked page, which is what `ListPartial`'s page encodes as. `ListRequest.FieldMembers` names those members: the mask itself under the default `json` field-name tag, and under another tag the `json` names of the same struct fields, without a field `encoding/json` does not write. A service that encodes its response another way narrows its items by `Fields()` or `Partial.Has` itself.

The schema document lists the names a mask may hold (`mask.fields`), sorted, so a client checks a mask before it sends it; the TypeScript client's `validateBeforeSend` refuses any other with E2071, as the server does.

### Policy fields

A server policy (`Scope.Policy`, `Scope.Governance`, `Scope.Related`, `ListPolicy`) can name fields a request cannot. A constraint's `Field` that names a system field, the key, tenant or soft-delete column the resource declares, resolves to it. Any other name must designate exactly one of:

- a request field (`quarry:"filter"`), by its name;
- a field without the filter capability, by its external name;
- any field with a column, by that column, hidden fields (`json:"-"`) and request fields included.

A relation field has no column, and neither has a field whose column tag is `-`. Requests still reach only request fields, and the schema document advertises nothing more. A policy's operator must apply to the field's type, but need not be one of its request operators.

A name that designates more than one field is refused with `filter.ErrAmbiguousPolicyField` whichever field is declared first, and the error names each field and column. Such a name is one field's name and another field's column (a visible `region` stored in `region_code` beside a hidden field stored in `region`), the name of two fields, or a column two fields hold that is neither's name. Each of those fields stays reachable by its other name (`region_code` above), if it has one. A field whose type a filter field could not take (a `storage` tag on an array, a malformed `geo` tag) does not stop the resource from building; a policy that names it returns that field's error. A name no field has is E2071. `ResourceSchema.PolicyField(name)` resolves a name as a policy does, so a server can check its policies' fields at startup, and `NewModel` refuses a relation name a policy already resolves.

### Policy constraints

A `filter.PolicyConstraints` is a group: its `Constraints` and `And` groups are ANDed, its `Or` groups are ORed and ANDed with them, and `Not` negates the whole group. A group with nothing in it constrains nothing and is dropped. A negated group is never empty (`IsEmpty`), so one with nothing to negate is refused with E2072 wherever it stands, alone, merged (`Merge`) or composed (`ComposeConstraints`), instead of admitting every row. One constraint is one of:

| Constraint | Compiles to |
|---|---|
| `Field`, `Operator`, `Value` | The comparison the filter grammar writes, the value normalized as a request value is, after a Go value (the operand, each member of a set, each position of a `Fields` key) is read as the database holds it (`core.StoredValue`): a `driver.Valuer` stands for the value it writes, so a codec that stores `"AB"` for `"ab"` compares as `"AB"`, negated or not. `OpNull` and `OpNotNull` take no value or a boolean, which means what it means in `$null` and `$not_null` (`OpNull` with `false` is `IS NOT NULL`); `OpExists` takes a boolean; any other value is E2073 |
| … with `UnknownIfInvalid` | The same, except that a value the field's type or the operator cannot take is SQL's unknown instead of an error |
| `filter.UnknownConstraint()` | SQL's unknown (`filter.OpUnknown`, `NULL`): no row satisfies it, nor its negation. `BuildBaseConstraints` writes it for a tenant floor without a tenant |
| `Member` | `Field` among the values a `Lookup` projects, a subquery in SQL (`Unknown` to [`filter.Evaluate`](#evaluating-outside-sql)); every constraint sharing one lookup tests its own field. A `WhereIn` list binds as one [set](#sets) of its values' Go type (`core.TypeOf`): one scalar type per list, anything else `ErrPolicyInvalid`. A value in `WhereEq` or `WhereIn` compares its column as a field of the value's type does: a decimal by value, `1.5` selecting a stored `1.50` through `parse_decimal_key` on SQLite (a `NUMERIC` column on PostgreSQL), a timestamp at its instant whether stored as a time or as its text, a UUID in either case, a date by its day. A condition with `Types` compares its column (or a `WhereKeyMember` condition's columns) as those types compare, whatever Go types hold the values. The lookup a constraint tests projects one column (`Project`); `ProjectKey` projects a key of several columns, which only a `WhereKeyMember` condition tests |
| `RawSQL`, `RawArgs` | The fragment in parentheses, so `a OR b` stays one operand of the floor, the cursor, a search or a relation's correlation; its `$N` placeholders are renumbered. Only SQL evaluates it: the memory evaluator reads it as Unknown, and a target read under an alias (a relation back to its own table, a policy-scoped relation's include or facet) refuses it |

`Negate` negates one constraint.

Underneath, `NewListQuery(filterSchema, sortSchema, dialect)` returns a `*ListQuery` (or the [key](#configuration) error), whose `Build(opts...)` returns a `*ListResult`:

| Field | Content |
|---|---|
| `Fragment` | `WHERE … ORDER BY … LIMIT n` to append to `SELECT … FROM <table>`, the schema's `Name`. On CockroachDB a sort no index orders as the walk does (a nullable, float or decimal key) also selects the rows whose key is among the first page of each segment an index does order ([sort indexes](../quarrycrdb/README.md#differences-from-postgresql)), so the page reads a page of rows per segment rather than every row the filter selects |
| `Where`, `OrderBy`, `Args` | The parts, for custom composition: the page's predicate and order alone, on every dialect, so on CockroachDB a statement composed from them sorts every row `Where` selects where `Fragment` reads segments. `Args` bind both |
| `FetchLimit` / `Limit` | Rows to fetch (limit + 1) / the requested page size |
| `Cursor` | The keyset plan `NewPage` needs |
| `CountSQL`, `CountArgs` | `SELECT COUNT(*)` with the same WHERE (`ListWithTotal`); under `ListCountUpTo(n)`, `SELECT COUNT(*) FROM (SELECT 1 … LIMIT n) AS bounded` |
| `EstimateSQL`, `EstimateArgs` | `EXPLAIN (FORMAT JSON) SELECT 1` with the same WHERE and arguments, for `ListWithTotal(TotalEstimated)` on a dialect that estimates (`Dialect.EstimateRows`: PostgreSQL); scan with `ScanEstimate` |
| `Facets` | One `WITH quarry__base AS … UNION ALL` facet query (`ListFacets`); scan with `ScanFacetUnion` |
| `Sort` | The parsed sort |

`NewPage(rows, res.Limit, res.Cursor, value)` truncates the fetched rows, restores presentation order after a backward seek, sets `has_next_page` / `has_prev_page`, and mints `start_cursor` / `end_cursor` (only toward pages that exist): a flag is set exactly when its cursor is. An empty page, whether the query returned nil rows or none, has `items` `[]`, never `null`, and sets neither flag, even after a seek: a cursor replayed after the rows on its side were deleted, or under another filter, has no row to mint a cursor from, so the client starts again from the first page. A limit below 1 is an error, whatever the rows. `value(row, column)` resolves a key column; `CursorValueByTag(row, "db", column)` does it by struct tag. A key of a scalar type reads the value as its column's stored value (`core.StoredScalar`), whatever Go value the driver scanned: a DATE that pgx scans into a `time.Time` mints its date, a numeric's text its number, SQLite's 0 or 1 a boolean, so the next request accepts every cursor a page mints. Keys are the sort fields plus the primary key declared on the resource; NULL sorts greatest (`NULLS LAST` ascending, `NULLS FIRST` descending) and seeks are NULL-aware. A sort key is nullable when its field's type holds NULL (`core.IsNullableType`): a pointer, slice, map or interface, or a type whose zero value scans NULL and writes it back, such as `sql.NullInt64`, `sql.NullTime`, `sql.Null[T]`, `uuid.NullUUID` or `decimal.NullDecimal`. A UUID or decimal type is not, though it is an `sql.Scanner`: it scans NULL as a value it writes (the nil UUID) or refuses it, so its keyset carries no NULL branches. Cursors carry a generation and are capped at 4 KiB; a token from another sort or generation fails with E2082.

A release reads cursors of its own generation only. A token of another generation is E2082 with the message `unsupported cursor version`, whatever it holds; a malformed one, including a token of this generation with a member the format does not define, is E2082 `invalid cursor data`. Any change to a token's members comes with a new generation, so during a rolling deploy across two generations each replica answers the other release's cursors with `unsupported cursor version`, and the client starts again from the first page. A value of a member an older release refuses changes no member and keeps the generation: that release answers such a token with E2082, and the client starts again just as it would, while every other cursor still resumes. A NaN or infinite float key ([non-finite floats](#non-finite-numbers)), which a release that predates carrying them refuses to decode, is `invalid cursor data`; an int or float path key's decimal text ([JSON paths](#json-paths)), which a release that predates it refuses for the key, is `invalid cursor value for field`.

A statement the list builder does not write, such as a search ordered by a computed rank, pages the same way from its own keys. Each `filter.CursorKey` names the key, what it orders by (`Column` of `Table`, which the dialect quotes, a computed `Expr`, or a document member's `Path`), the result column a token reads it from (`Column`), its type and direction, and whether it can be NULL. `filter.OrderByKeys(dialect, keys, reverse)` renders the `ORDER BY`; `filter.SeekPredicate(dialect, keys, token, bind)` checks the token against the keys (`ValidateCursor`, E2082 for a token minted under other keys), normalizes its values and renders the rows strictly after it, binding every value through `bind`; `CursorPlan{Keys: keys}.Token` mints the next token from a page's last row; `filter.EncodeCursor` turns a token into the opaque cursor a client sends back, and `filter.DecodeCursor` reads that cursor into the token `SeekPredicate` takes. Keys may mix directions; NULL placement and seeks follow the rules above.

Facets name facetable fields; any other name is E2071, like an unknown filter field. `New` and `WithPaths` refuse a facet, as they refuse a sort key, over a column `quarry.ReadColumns` leaves out: its buckets would carry the withheld values. A filter, search or relation correlation over such a column is refused too (by `NewModel` for a relation a model declares), since which rows match discloses the values, unless `quarry.QueryOnlyColumns` names the column. A relation facet counts distinct owners per target, and `BuildIncludeQuery` returns distinct `(owner, target)` pairs, at most `WithMaxIncludePerRelation` per owner, so two junction rows pairing the same rows (typed edges) count once. Search covers string fields; schema generation refuses `search` on any other type unless a `ColumnMapper` supplies the expression. On PostgreSQL an array argument binds as its elements' canonical text (`[]string`), which the column's array type reads, so pgx sends it in every query mode, including `QueryExecModeExec` and the simple protocol.

### Non-finite numbers

A float or decimal column may hold values no request carries: PostgreSQL's `float8` stores `NaN`, `Infinity` and `-Infinity`, and so does its `numeric` from PostgreSQL 14; SQLite stores a float's infinities, turns a NaN it is given into NULL, and has no decimal NaN or infinity at all. They order as the database orders them, ascending: `-Infinity`, the finite values, `Infinity`, then on PostgreSQL `NaN`, every NaN equal, before NULL, and on CockroachDB likewise, though it orders NaN first itself: quarry orders by `(x = 'NaN', x)` there, and ranges and seeks hold NaN above every number ([differences](../quarrycrdb/README.md#differences-from-postgresql)); on SQLite a float's NaN row is a NULL row. A page may end on any of them: the cursor carries a float as it is and a decimal as the text `numeric` writes it (`NaN`, `Infinity`, `-Infinity`), and the next page, forwards or backwards, seeks from it in that order. On SQLite a float's NaN boundary, which only a database that stores NaN mints, seeks as a NULL one, and so does a decimal's NaN or infinity: a decimal column there holds a number literal, `parse_decimal` reads that text, which only a table written outside quarry holds, as NULL, and the rows page as the NULL rows the statement orders them as. Filters compare them alike: `score > 5` holds for `Infinity` on both databases and for `NaN` on PostgreSQL, and `filter.Evaluate` reads a row's NaN and infinities as PostgreSQL compares them (`core.NormalizeStored`, `core.CompareCanonical`) — so over a SQLite decimal column holding that text it answers as PostgreSQL would, where SQLite reads NULL. A terms facet keys none of them (`core.NonFinite`), and a filter value, set member, patch value or key holding one is still refused.

### Computed columns

A row often carries a value no column of its table holds: a count of related rows, a many-to-many's keys as an array, a nullable column read as text. Declare it with `quarry.ReadExpr(column, expr)`, where `expr` is a `quarry.ColumnExpr` — `func(filter.Dialect) (string, error)` — returning the column's trusted SQL for one dialect, or an error for a dialect it cannot serve. `quarry.SQL(sql)` is the expression every dialect reads alike. A resource is declared once, before any dialect is known, and serves each dialect through that dialect's expression:

```go
var accounts = quarry.MustNew[Account](provider, "accounts",
	quarry.TenantColumn("tenant_id"),
	quarry.ReadExpr("member_count", quarry.SQL("SELECT count(*) FROM memberships m WHERE m.account_id = accounts.id")),
	quarry.ReadExpr("group_ids", func(d filter.Dialect) (string, error) {
		switch d.(type) {
		case filter.PostgresDialect:
			return "array(SELECT g.group_id FROM account_groups g WHERE g.account_id = accounts.id ORDER BY g.group_id)", nil
		case filter.SQLiteDialect:
			return "SELECT json_group_array(group_id) FROM (SELECT g.group_id FROM account_groups g WHERE g.account_id = accounts.id ORDER BY g.group_id)", nil
		}
		return "", filter.ErrUnsupportedDialect
	}),
)
```

- `Columns()` selects the column as `(sql) AS column`, composed with a declared `ColumnType` read cast, so `plan.Page`, an update's `RETURNING` and `QueryStatement` scan it into the column's field by name.
- The column's `filter`, `sort`, `facet` and `search` tags compile against the expression in `BuildList`, `BuildUpdate` and `BuildUpdateBatch`, and so does a server policy that names the column ([policy fields](#policy-fields)), on the resource's own statements and as a relation's target (`Scope.Related`), a hidden or unfilterable column included; a cursor reads a computed sort key's value from the column's field. Every other part of the statement, such as a sort's collation, follows the provider's dialect.
- An update that changes relations runs `Owner` before the relation statements, so a computed column over a relation's pairs reads them as they were; `Update` reads the rows again once the statements have run.
- `New` refuses a provider whose dialect an expression refuses, or answers with empty SQL, so no statement of the resource can fail on it later. The error names the table, the column and the dialect, and wraps the expression's own error, as the example after this list shows.
- `New` refuses, whatever the dialect, a computed column that is not a column of T or not read (`ReadColumns`), that is the key, tenant or deleted column, that a patch path writes, or that declares document paths or element members, and a `relation` tag correlating on one; `NewModel` refuses a relation correlating on one, `Resource.WithPaths` a request's path into one, and `BuildUpdate` and `BuildUpdateBatch` a `Stamp`, `StampSQL` or `Increment` of one.
- A relation to the resource filters by its computed columns too: the owner's build compiles the relation's filter, at any depth, the target's policy (`Scope.Related`) and the relation's facets, includes and membership changes against each target's expressions; a model binds the target on the owner's provider, so its expressions are that provider's dialect's, and one the dialect refuses fails `Model.Bind`. Where the statement reads the target under an alias of its own — a relation back to a table already in the statement, as in a cycle, and a policy-scoped relation's includes, facets and membership changes — an expression naming the table cannot follow, and the build fails instead of reading a column the table lacks.
- `FilterSchema`, `SortSchema`, `SearchSchema`, the schema document and discovery name the column. The filter schema carries the expressions resolved for the provider's dialect (`filter.ResourceSchema.Computed`), which every statement reads, `ListQuery`'s included. `CustomizeSchemas` cannot declare one; `ReadExpr` does.

An expression that serves PostgreSQL only, `group_ids` above without its SQLite case, selects as `(sql) AS column` on a PostgreSQL provider, and `New` refuses it on a SQLite one:

<!-- output of ExampleReadExpr -->
```text
"accounts"."id", "accounts"."tenant_id", (array(SELECT g.group_id FROM account_groups g WHERE g.account_id = accounts.id ORDER BY g.group_id)) AS "group_ids"
quarry: accounts: computed column "group_ids" for dialect sqlite: unsupported SQL dialect
```

`New` calls `expr` once, with its provider's dialect, and the resource keeps the SQL it returns, so a build reads each expression without calling application code and concurrent builds share the resolved schemas without a lock. One declaration serves whichever provider the configuration opens: the same `ReadExpr` option on a resource built on a SQLite provider and on one built on a PostgreSQL provider resolves for each. Declare relations before serving.

## Gets

A get reads rows by key in exactly the scope a list reads them in, and runs on the list executor: the list of a filter on the keys under the floor a list in the same scope takes, its page the number of keys. It serves an item endpoint in two calls, `ParseGet` and `Get`.

1. `ParseGet(url.Values)` reads `fields`, `include`, `expand` and each expanded relation's `fields[relation]` as `ParseList` reads them, with the same codes: an unknown field is E2071, a relation that is not includable or expandable E2083, a mask of a relation not expanded E2067. A get reads one row by its key, so any other parameter, a list's (`filter`, `sort`, `cursor`, `page_size`, `include_total`, `include_deleted`, `search`, `facets`) or a flat field filter, is E2067 naming it, as is a get parameter given twice. The parameters `AcceptParams` names are the endpoint's own and are skipped. Off HTTP, build a `GetInput` and call `ParseGetInput`. A nil `*GetRequest` reads the row alone, every field and no relations.
2. `Get(ctx, req, key, scope)` reads the row whose key is `key` (one value per key column, in key order) under the scope a list takes: the tenant, or the governance in its place; live rows unless `Scope.IncludeDeleted`; the policy. A key the scope reaches no row for is `quarry.ErrNotFound`, whether no row has it or the scope hides it, and the error does not tell the two apart, so a caller outside the scope learns nothing of the row. A key its columns cannot hold is `ErrKeyInvalid`, the server's mistake; an item route's key text that no key column can hold is `ErrNoSuchKey` from `ParseKey`, which the item routes read each key with, before any read. Answer `ErrNotFound` and `ErrNoSuchKey` as the row not found (404).
3. The row comes back as a `quarry.Row[T]`: `Item`, and what the request includes and expands of it, as a page carries them of its items. `Relations` holds each included or expanded relation's related keys, `Truncated` names the relations cut at their cap (`filter.WithMaxIncludePerRelation`, `ExpandLimit`), and `Expanded` holds each expanded relation's rows by the related key's text, which `quarry.ExpandedRowsOf[U](row.Expanded, relation)` decodes as `Partial[U]` rows. A row encodes as `Item` alone when it carries none of them, and otherwise as `Item`'s JSON object, its members as `Item`'s encoding wrote them, followed by `_relations`, `_truncated` and `_expanded`, each only when not empty: `GET /devices/d1?include=tags` answers `{"id":"d1","name":"core","_relations":{"tags":["t1","t2"]}}`. `Define` refuses a type with a field that encodes under one of those three members, so a row never holds a member twice, and an `Item` that does not encode as a JSON object cannot carry them.
4. `Get` reads every column whatever the mask names, as `List` does, and the service applies the mask when it writes the response. `GetPartial(ctx, req, key, scope)` reads the row under the mask, as `ListPartial` reads a page: the columns of the fields the mask names and the key's, the item a `Partial[T]` carrying the mask's fields alone (`Row[Partial[T]]`).
5. `GetMany(ctx, req, keys, scope)` reads several rows in one list. `GetResult.Found` holds the rows the scope reaches, in the order their keys were first named, each once; `Missing` holds the keys, as given and each once, that name no row the scope reaches. Two keys the database holds equal, a timestamp's at its precision among them, are one row's. `Relations`, `Truncated` and `Expanded` are the page's, by relation and then the owner's key text. A get of more distinct keys than the resource's maximum page size (`PageSize`), or, for a request that expands, of more owners than the expansions' share of `MaxExpandRows` holds one related row each for, is `ErrTooManyRows` before anything is read. No keys read nothing.

A get takes `quarry.OneSnapshot()` as a list does, so its row, includes and expansions describe one state of the database ([Providers](integrations.md#providers)). On a provider opened with a reader, a get and a list outside a transaction read there, which on a replica may not hold the caller's last write yet; `quarry.Primary()` reads them on the writer ([reader handles](providers.md#reader-handles)). In a transaction (`Resource.In`) it reads the transaction's own writes. An observer sees the list's stages (`page`, `include <relation>`, `expand <relation>`) under `OperationGet` ([observing stages](operations.md#observing-stages)).

### Building a get's statements

`BuildGet(req, keys, scope, opts...)` composes a get or a get of many keys as `Get` and `GetMany` compose it and returns the `*quarry.GetPlan` they run, for an application that runs the statements itself:

1. `Rows` selects the rows of `Keys` the scope reaches, each at most once, under the floor a list in the scope reads, as the resource's `Columns`; scan them with the resource's `RowScanner`. `Keys` are the distinct keys as the database holds them, in the order first named, so a key whose row `Rows` does not return is one the scope reaches no row of (`ErrNotFound`, `GetResult.Missing`). A get of no keys has no `Rows` and reads nothing.
2. `IncludeQueries(plan, keys)`, for the keys (`Key`) of the rows `Rows` returned, reads the related keys of each relation in `Include`, the request's includes and `IncludeKeys'`, tenant-scoped as the get was. `IncludeQueries` takes a list's plan or a get's (`quarry.ReadPlan`).

`Rows` reads every column whatever the request's mask names, as `Get` does. Under `quarry.ForUpdate()` it carries the dialect's row lock (`FOR UPDATE` on PostgreSQL and CockroachDB, none on SQLite, whose writer transaction holds other writers off), which holds the rows until the transaction the application runs it in ends. A request that expands relations is refused, as `BuildList` refuses one: `Get` reads an expansion's rows itself. The other refusals are `Get`'s, before anything is compiled: `ErrTooManyRows`, `ErrKeyInvalid`, `ErrTenantRequired`, `ErrForeign`. `BuildExists(key, scope)` compiles `Exists` the same way: a `GetPlan` whose `Rows` selects the key's columns alone and which includes nothing, described under `OperationExists`.

`Describe` lists the stages in that order, `page` and then an `include` for each relation, under `OperationGet`. On CockroachDB the builders refuse a resource no catalog read has found yet (`ErrCatalogUnchecked`, [the catalog check](operations.md#the-catalog-check)).

## Counts and existence

A caller that needs a number or a yes reads no row for it.

- **`Count(ctx, req, scope)`** is the number of rows a list of `req` under `scope` matches: its filter and search, the tenant or governance, live rows unless `Scope.IncludeDeleted`, the policy. It is the list's total alone and runs the same way: the statement a list's total is (`ListPlan.Count`), and none at all for a request of no filter or search, whose count is the table's size. It ignores the request's cursor, sort, page size, facets, field mask, includes and expansions, so `Count` of a page's request equals that page's `total_count`; a nil request counts every row the scope reaches. It returns a `quarry.RowCount`: `N`; `Estimated`, set when a request for `include_total=estimated` is answered with PostgreSQL's estimate as a list's total is ([totals](#totals)); and `AtLeast`, set when the count stopped at its bound, as the page's `total_count_at_least` is; `quarry.ExactBelow(n)` sets that threshold for one count as for one list, and any other request is counted exactly. A parsed request's count reads at most the resource's `TotalsUpTo` rows; a nil request's counts every row.
- **`quarry.UpTo(n)`** bounds a count: `Count(ctx, req, scope, quarry.UpTo(n))` reads at most n of the matching rows and returns `min(population, n)`, with `AtLeast` set when it reads n, so a capacity check (does the scope hold n rows yet) costs at most n rows however many it holds and reads `AtLeast`. The count is `SELECT COUNT(*) FROM (SELECT 1 FROM <table> WHERE … LIMIT n) AS bounded`. A bounded count is counted, never estimated, whatever total the request asks for, and an n below 1 is an error before anything runs. `UpTo` replaces the resource's `TotalsUpTo` for this count.
- **`Exists(ctx, key, scope)`** reports whether `Get` would find the row: false exactly where `Get` is `ErrNotFound`, whether no row has the key or the scope hides it, and `ErrKeyInvalid` and `ErrTenantRequired` as `Get` returns them. It selects the key's columns alone (`SELECT <key columns> FROM <table> WHERE <floor> AND <key>`) and decodes no row. It takes no lock: a guard that must hold the row until its transaction commits reads it with `Get` and `quarry.ForUpdate()`.

Both run where a list and a get run: on the provider's reader outside a transaction, unless `quarry.Primary()` asks for the writer, and in the caller's transaction through `Resource.In`, where they see its own writes. `BuildCount` compiles a count, bounded or not, into the `ListPlan` it runs: a plan for no rows whose `Count` (and `Estimate`) are its statements. An observer sees a count's `count` stage (and `estimate`) under `OperationCount`, and an existence check's `page` stage of at most one row under `OperationExists` ([observing stages](operations.md#observing-stages)). The list route answers `page_size=0` with a total alone through `Count` ([exchange](../exchange/README.md)).

## Search and facets

`filter.ListSearch` adds a predicate without changing sort order. Tag string fields with `quarry:"search"`; search never orders the page. A custom expression must produce text for the chosen dialect.

By default a resource searches by substring (`quarry.SearchSubstring`), alike on every provider: a row matches when one of its searched fields holds the query as one string, both sides lowercased by Unicode's simple mapping. `%`, `_` and `\` in the query match themselves, a NULL field matches nothing, and an empty query searches nothing. A query longer than `MaxPatternLength` characters (default 1,024) is E2073 naming the search parameter, refused by `ParseList` and `ListQuery.Compose` (`filter.CheckSearchQuery`): PostgreSQL and CockroachDB lower-case the whole `ILIKE` pattern for every row they scan. For a row named "cordless drill":

| Query | Substring (default) | `SearchLanguage("english")` |
|---|---|---|
| `cordless drill` | match | match |
| `CORDLESS` | match | match |
| `drill cordless` | no match | match |
| `drills` | no match | match (stem) |
| `dril`, `rill` | match | no match |

and `éclair` finds "Éclair" on every provider. SQLite matches through `quarry_fold` (`instr(quarry_fold(<field>), ?) > 0`, the query folded in Go); PostgreSQL and CockroachDB run `<field> ILIKE '%<query>%' ESCAPE '\'`, the database folding both sides. Outside Latin-1 the providers fold some letters differently: [search folds](capabilities.md#search-folds) lists each case. SQLite scans the rows the filter leaves, O(rows) per search; PostgreSQL and CockroachDB can serve the `ILIKE` from a trigram index ([quarrypgx](../quarrypgx/README.md), [quarrycrdb](../quarrycrdb/README.md)).

`quarry.SearchLanguage(lang)` searches by stemmed full text instead: `to_tsvector('<lang>', …) @@ plainto_tsquery('<lang>', …)`, every query word required in any order, on PostgreSQL and CockroachDB. `New` refuses it on SQLite (`ErrUnsupported`) rather than search by substring there. The schema document's search section states the mode (`"mode": "substring"`, or `"language"` with `"language"`), and the clients read it. Relevance ranking is not offered: search filters and never orders.

`filter.ListFacets` builds aggregations for fields tagged `quarry:"filter,facet"` (`facet` goes beside `filter`, and `Define` refuses it alone); a list type that writes itself counts its elements only where its column holds them ([types that write themselves](#types-that-write-themselves)). Use `facet:"terms:20"` for the top terms or `facet:"range:0-50,50-100,100+"` for ranges. A terms facet takes a type every backend keys alike (CockroachDB keys no `float32` value as the others do, so a resource declaring one is refused on it: facet a `float64` field), a range facet a number field, and its ranges are half-open and disjoint, so a value counts in at most one bucket ([the facet tag](schema-configuration.md)). `ListWithCount` and facets share the filter, policy, and search population, excluding the page cursor. Execute the returned statements separately and scan the facet union with `filter.ScanFacetUnion`. The base page does not automatically execute counts, facets, or includes.

`Resource.Facets(ctx, req, scope, opts...)` counts a facets request (`ParseFacets`) without a page, through the statement `BuildFacets` compiles. It takes a list's options (`quarry.ListOption`) and reads where that list would: on the provider's reader outside a transaction, unless `quarry.Primary()` asks for the writer, so counts that must include the caller's own last write include it ([reader handles](providers.md#reader-handles)), and in the caller's transaction through `Resource.In`. Its counts are one statement, which reads one snapshot without `quarry.OneSnapshot`, and hold no total for `quarry.ExactBelow` to count.

## Configuration

A `quarry.Resource` declares its primary key once with `quarry.PrimaryKey` (default `id`): one column or several, unique together ([keys](schema-configuration.md#keys)). Every list, including `Resource.ListQuery`, appends the key columns the sort does not name, in key order and in the sort's primary direction (`filter.Keyset(sort, keys...)`), so a uniform-direction walk keeps the row-value seek. A hand-built filter schema declares `ResourceSchema.PrimaryKey` before constructing a `ListQuery`, naming typed columns of the sort schema, its `Fields` or its `SystemFields`; `NewListQuery` returns an error for a schema without one, for a key column that is listed twice, is no field, declares no type or is computed, and for a nil schema, since a keyset that does not end on unique typed columns skips or repeats rows. A cursor minted under another key fails `ValidateCursor` (E2082). `GenerateFilterSchema` declares no key: the resource does. The key is schema metadata, never a request option.

`ListOption`s for `ListQuery.Build`:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `ListFilter(json)` | string | none | JSON filter, parsed with the query's config |
| `ListFilterAST(ast)` | `*FilterAST` | none | A parsed filter (e.g. from `QueryParamParser`) |
| `ListSort(param)` | string | schema default | `-price,name` |
| `ListSortResult(sr)` | `*SortResult` | none | A parsed sort |
| `ListCursor(c)` | string | none | Resume after a cursor |
| `ListLimit(n)` | int | `50` (`DefaultListLimit`) | Page size |
| `ListMaxLimit(n)` | int | `1000` (`MaxListLimit`) | Upper bound on `ListLimit` |
| `ListWithTotal(t)` | `Total` | `TotalNone` | `TotalExact` builds `CountSQL`; `TotalEstimated` builds `EstimateSQL` beside it where the dialect estimates. Another value is an error from `Build` |
| `ListCountUpTo(n)` | `int64` | 0, every row | `CountSQL` reads at most n of the matched rows (`ComposedList.CountUpTo`), so a population of n or more counts n, which `ComposedList.CountAtLeast` reports and `PageInfo.TotalCountAtLeast` carries. It needs a total: under `TotalEstimated` it bounds `CountSQL` alone, and `EstimateSQL` plans the whole population. An n below 1, or no total, is an error from `Compose` |
| `ListFacets(fields...)` | `...string` | none | Build the facet query |
| `ListSearch(q)` | string | none | Search predicate in the schema's mode: substring, or stemmed full text when `SearchSchema.Language` is set (WHERE only, order unchanged); a query `CheckSearchQuery` refuses under the `ListQuery`'s filter config is the composition's error |
| `ListPolicy(pc)` | `*PolicyConstraints` | none | Server-side constraints ANDed with the filter; each names a [policy field](#policy-fields) |
| `ListNow(t)` | `time.Time` | one reading of the config's clock | The instant the `ListFilter` JSON, the policy and the related policies resolve relative tokens against: the request's |
| `ListRelationScope(s)` | `RelationScope` | none | How the filter, count and facets reach related rows ([relation scope](#relation-scope)) |
| `ListStartParam(n)` | int | `0` | Offset the main fragment after `n` earlier arguments; standalone count/facet statements keep independent numbering. Negative is an error from `Build` |

### Relation scope

Every statement that reaches related rows takes one `filter.RelationScope` through its builder's one option (`WithRelationScope`, `ListRelationScope`, `WithFacetRelationScope`, `WithIncludeRelationScope`), so a page, its count, facets and includes reach the same rows:

| Builder | Option |
|---|---|
| `NewSQLBuilder` | `WithRelationScope(s)` |
| `ListQuery.Build` | `ListRelationScope(s)` |
| `BuildFacetQuery` | `WithFacetRelationScope(s)` |
| `BuildIncludeQuery` | `WithIncludeRelationScope(s)` |

`Resource.BuildList` builds it from `quarry.Scope`: `Tenant` from `Scope.Tenant`, `RowTenant` from the resource's tenant column under `Scope.Governance`, `Related` from `Scope.Related`.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `Tenant` | any | nil | The tenant every tenant-scoped relation is bound to, in its tenant column's type; nil or an empty string of any string type binds none, as `BuildBaseConstraints` reads them, so a missing header that reads as `""` fails closed (`ErrRelationTenantRequired`) instead of matching rows stored under the empty tenant |
| `RowTenant` | string | "" | Hold each tenant-scoped related row to the tenant of the owner row it hangs from, this column of the owner's table, for rows of several tenants ([governed lists](relations.md#governed-lists)); excludes `Tenant` and `Unscoped` |
| `Unscoped` | bool | false | Reach tenant-scoped relations without a tenant predicate — platform tooling only |
| `Related` | `map[string]*PolicyConstraints` | nil | The server's policy for each policy-scoped relation's target table, by table; a predicate on one without it is `ErrRelatedPolicyRequired` |
| `Now` | `time.Time` | zero | The instant `Related`'s relative tokens resolve against, the request's (`Resource.BuildList` sets it); zero is the list's own instant in `ListQuery.Build`, one wall-clock reading per statement in the other builders |

The zero value scopes no tenant, nor does an empty `Tenant`: a relation declaring a tenant column fails closed.

`SQLBuilderOption`s for `NewSQLBuilder`:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithStartParam(n)` | int | `0` | First placeholder is `n+1` (e.g. after an UPDATE's SET arguments); negative is an error from `Build` |
| `WithRelationScope(s)` | `RelationScope` | none | How the filter reaches related rows ([relation scope](#relation-scope)) |

Facet, include, and flat-query options:

| Option | Type | Default | Description |
|---|---|---|---|
| `WithFacetRelationScope(s)` | `RelationScope` | none | How relation facets reach related rows; a `RowTenant` is projected beside the owner's keys. Each relation facet joins its junction on its own relation's owner key (`RelationSchema.OwnerKey`), each distinct key projected once |
| `WithFacetFrom(from)` | string | the schema's table | The facets' base rows: an aliased table or a join whose columns the filter and the fields name. A relation facet still reads the owner's key as `Name.<pk>` |
| `WithIncludeRelationScope(s)` | `RelationScope` | none | How the include reads related rows; a `RowTenant` joins the owner's table, which `WithIncludeOwner` names |
| `WithIncludeOwner(owner)` | `*ResourceSchema` | none | The owner's schema, whose table a `RowTenant` reads |
| `WithMaxIncludePerRelation(n)` | int | `100` | Targets per owner, distinct keys capped in SQL. The cap must leave room for the truncation sentinel |
| `QueryParamAccept(names...)` | `...string` | none | Parameters the endpoint reads itself; left alone like the list parameters. `NewQueryParamParser` refuses a name that is a list parameter or a flat filter on a request field, suffix forms included (`filter.CheckAcceptedParam`): the parser would skip that filter |
| `QueryParamFieldsOnly()` | — | off | Read every parameter as a field filter, for values that hold nothing else: the list parameters (`Param*`) are not skipped, so a field named like one is filtered on, and any other name that is no filterable field is E2071 |
| `QueryParamConfig(cfg)` | `*core.ParserConfig` | `core.DefaultConfig()` | Limits and value configuration for flat filters |
| `ListQuery.WithFilterConfig(cfg)` | `*core.ParserConfig` | default parser config | Configure JSON filter parsing before using the builder |
| `ListQuery.WithSearchSchema(schema)` | `*SearchSchema` | nil | Supply searchable fields for `ListSearch`; `Resource.ListQuery` does this automatically |

A relation that declares a `tenant_col` fails the build unless a tenant is bound or an unscoped option is given — junction rows of other tenants never match.

A flat parameter that is neither a list parameter (`filter.Param*`), an accepted name nor a filterable field is E2071 on every entry point — `Resource.ParseList` (`AcceptParams`), `Resource.ParseRequestFilter` and `filter.NewQueryParamParser` (`QueryParamAccept`) — so a misspelt filter cannot return every row.

The dialects are `filter.PostgresDialect`, `filter.CockroachDialect` and `filter.SQLiteDialect`, and the set is sealed: `filter.Dialect` has unexported methods, so no type outside the module implements it of its own. A resource compiles for its provider's dialect, which the provider package sets (`quarrypgx`'s from its `Collation` and `ContainmentMaxValues` options); the filter builders take one directly. A type that embeds one of the three to override a method is not a dialect quarry supports, whatever it compiles to: the built-in methods call their own receiver's, so a statement quotes identifiers and binds values as the embedded dialect does whatever the outer type declares. Every dialect-specific choice is a method of the dialect, never a test of which dialect it is: `filter.Dialect`'s for filters, lists, facets and includes and `StoresAsText` for what a row scan decodes; the SQL a write renders is a method of each dialect that `patch.BuildPatchSQL`, the relation renderers and the providers' inserts reach through the `filter.Dialect` they are given, an internal contract (`internal/sqlwrite`) rather than a part of `filter.Dialect`, and a dialect that does not implement it renders no write. A new SQL provider is one type in `filter` implementing `filter.Dialect` and that write contract, over a type of `internal/dialect` that gives its name, placeholders, identifier quoting and parameter limit, and a provider package that sends the statements the SQL executor (`internal/sqlexec`) compiles and holds its transactions. Application code can still type-switch on the dialect types, as the computed-column example above does.

PostgreSQL dialect:

| Field | Type | Default | Description |
|---|---|---|---|
| `PostgresDialect.Collation` (a resource's: `quarrypgx.Collation`) | `filter.PostgresCollation` | `CollationPgCUTF8` | Code-point collation for string sorts, keyset seeks and string ranges: `CollationPgCUTF8` (`pg_c_utf8`, PostgreSQL 17+) or `CollationC` (`"C"`, PostgreSQL 14–16). Both order by code point; index the sorted columns with the same collation |
| `PostgresDialect.ContainmentMaxValues` (a resource's: `quarrypgx.ContainmentMaxValues`) | int | `0` (`DefaultContainmentMaxValues`, 256) | Largest `$in` set a jsonb path compares by containment, one GIN probe per member; a larger set joins its members unnested. Negative compares no set by containment (`$eq` still does) |

## Request-to-SQL examples

The examples compile against this resource ([source](../example_guides_test.go)). Each block below is an example's output, which `go test` checks; `…` stands for text left out, long UUIDs and repeated predicates.

```go
type Product struct {
	ID          uuid.UUID      `json:"id"          db:"id"          quarry:"filter,sort"`
	Name        string         `json:"name"        db:"name"        quarry:"filter,sort,patch,search"`
	Category    string         `json:"category"    db:"category"    quarry:"filter,facet,patch" facet:"terms:10" enum:"tools,books,garden" indexed:"true"`
	Price       float64        `json:"price"       db:"price"       quarry:"filter,sort,facet,patch" facet:"range:0-50,50-100,100+"`
	Stock       *int64         `json:"stock"       db:"stock"       quarry:"filter,patch" filter_ops:"eq,gt,lt,null"`
	Tags        []string       `json:"tags"        db:"tags"        quarry:"filter,patch" indexed:"true"`
	Attrs       map[string]any `json:"attrs"       db:"attrs"       quarry:"filter,patch" indexed:"true"`
	SupplierID  uuid.UUID      `json:"supplier_id" db:"supplier_id" quarry:"filter" indexed:"true"`
	CreatedAt   time.Time      `json:"created_at"  db:"created_at"  quarry:"filter,sort" sort_default:"desc"`
	Collections []uuid.UUID    `json:"collections" db:"-" quarry:"filter,patch,include" relation:"product_collections,product_id,collection_id" indexed:"true"`
	Reviews     []uuid.UUID    `json:"reviews"     db:"-" quarry:"filter,include" relation:"reviews,product_id,id" indexed:"true"`
}
```

**Operators.** Membership, ranges, NULL tests, boolean composition, case-folded patterns, and a relative time resolved against the parser clock (fixed at 2026-10-14T12:00Z):

<!-- output of Example_filterOperators -->
```text
{"category":"tools","name":{"$in":["saw","drill"]}}
postgres WHERE ("products"."category" = $1 AND "products"."name" = ANY($2)) ORDER BY "products"."created_at" DESC, "products"."id" DESC [tools {saw,drill}]
sqlite   WHERE ("products"."category" = ?1 AND "products"."name" IN (SELECT +value AS v FROM json_each(?2))) … [tools ["saw","drill"]]
{"price":{"$gte":10,"$lt":100},"stock":{"$null":false}}
postgres WHERE (("products"."price" >= $1 AND "products"."price" < $2) AND "products"."stock" IS NOT NULL) … [10 100]
…
{"$or":[{"category":"books"},{"$not":{"price":{"$gt":50}}}]}
postgres WHERE ("products"."category" = $1 OR NOT ("products"."price" > $2)) … [books 50]
…
{"name":{"$ilike":"%pro%"},"created_at":{"$gte":"now-7d"}}
postgres WHERE ("products"."created_at" >= $1 AND "products"."name" ILIKE $2 ESCAPE '\') … [2026-10-07T12:00:00.000000000Z %pro%]
sqlite   WHERE ("products"."created_at" >= ?1 AND quarry_fold("products"."name") LIKE ?2 ESCAPE '\') … [2026-10-07T12:00:00.000000000Z %pro%]
```

**Flat query parameters** parse to the same filter (`filter.NewQueryParamParser`):

<!-- output of Example_flatQueryParameters -->
```text
?category=tools&price_gte=10&stock_lt=5
postgres WHERE ("products"."category" = $1 AND "products"."price" >= $2 AND "products"."stock" < $3) ORDER BY "products"."created_at" DESC, "products"."id" DESC [tools 10 5]
sqlite   WHERE ("products"."category" = ?1 AND "products"."price" >= ?2 AND "products"."stock" < ?3) ORDER BY "products"."created_at" DESC, "products"."id" DESC [tools 10 5]
```

**Keyset pages.** The first page of `sort=-price&page_size=2` fetches `limit + 1` rows so the page knows another exists; the next page, from its end cursor, seeks past the last row's key instead of an `OFFSET`:

<!-- output of Example_keysetPages -->
```text
first: WHERE 1=1 ORDER BY "products"."price" DESC, "products"."id" DESC LIMIT 3 []
items: 2 has_next_page: true
postgres WHERE (1=1 AND ("products"."price", "products"."id") < ($1, $2)) ORDER BY "products"."price" DESC, "products"."id" DESC [80 0190f3c2-…-000000000012]
sqlite   WHERE (1=1 AND ("products"."price", "products"."id") < (?1, ?2)) ORDER BY "products"."price" DESC, "products"."id" DESC [80 0190f3c2-…-000000000012]
```

**Count, facets and search** share the request's filter; the count and facets ignore the cursor. For the filter `{"price":{"$lt":200}}`, the search `cordless drill`, `include_total` and the facet `category`:

<!-- output of Example_countFacetsSearch -->
```text
where: ("products"."price" < $1 AND ("products"."name" ILIKE $2 ESCAPE '\')) [200 %cordless drill%]
count: SELECT COUNT(*) FROM "products" WHERE (…) [200 %cordless drill%]
facets: WITH quarry__base AS MATERIALIZED (SELECT "products"."category" AS facet__0 FROM "products" WHERE (…)) SELECT facet_field, facet_key, facet_count FROM (SELECT 'category' AS facet_field, k AS facet_key, c AS facet_count, 0 AS facet_ord, ROW_NUMBER() OVER (ORDER BY c DESC, k COLLATE pg_c_utf8) AS facet_rank FROM (SELECT facet__0 AS k, COUNT(*) AS c FROM quarry__base WHERE facet__0 IS NOT NULL GROUP BY facet__0 ORDER BY c DESC, facet__0 COLLATE pg_c_utf8 LIMIT 10) s0) facets__ ORDER BY facet_ord, facet_rank [200 %cordless drill%]
```

Facet rows come back in a fixed order: facets as requested, a terms facet's buckets by count with ties in the field's type order, numbers by value (a decimal exactly, a relation's target key of one numeric column too) and other keys in code-point order — the same order decides which buckets a terms limit keeps — and a range facet's buckets as declared. A terms facet on a list column (`[]string`, `[]int64`, …) counts each distinct element once per row: `["a","a"]` is one row for `a`. A list page carries the facets as `facets`, keyed by field (`filter.FacetMap`); a backend that counts in Go orders them with `filter.FacetBuckets`, given the field.

A bucket's key is the value's canonical text, the same on every backend: a string as itself, a boolean as `true` / `false`, a date as `YYYY-MM-DD`, a UUID lower-cased, a timestamp as its canonical text (`core.FormatTimestamp`), one bucket per instant whatever offset each row was written in ([timestamps](schema-configuration.md#timestamps)). A number is its canonical decimal text (`core.DecimalText`: plain notation, no trailing fractional zeros, `0` for zero), so `7`, `7.0` and `7e0` are one bucket, `7`. A path member's number is its value exactly as written (`numeric` on PostgreSQL, `parse_decimal` of the member's literal on SQLite); a float column's is its shortest form at the field's precision, a `float32` field's as a float32. PostgreSQL's float text is that form while `extra_float_digits` is positive, its default; SQLite keys a float column through `parse_decimal` / `parse_decimal_float32` ([`quarrysql`](../quarrysql/README.md#functions)). A float's or a decimal's NaN or infinity has no bucket, nor has an infinite PostgreSQL timestamp. Ties on a count order by the values the keys name (`core.CompareCanonicalTexts`): numbers by value, other types by code point, which their canonical texts order as. `filter.FacetKeys(value, field)` gives a value's keys, each distinct element of a list once, for a backend that counts in Go.

SQLite finds the same rows with `instr(quarry_fold("products"."name"), ?2) > 0`, binding the query folded in Go.

**Patches** compile to one `SET` expression per column. A merge-patch object merges into the stored document; `null` deletes a key or clears a nullable column. A one-to-many takes no patch, so the last is refused:

<!-- output of Example_patches -->
```text
{"name":"Cordless drill","stock":null,"attrs":{"color":"blue","legacy":null}}
postgres SET "attrs" = (COALESCE(jsonb_path_query_first("attrs"::jsonb, 'strict $ ? (@.type() == "object")'), '{}'::jsonb) - $1::text[] || $2::jsonb), "name" = $3, "stock" = NULL [{legacy} {"color":"blue"} Cordless drill]
sqlite   SET "attrs" = parse_canonical(json_patch(COALESCE("attrs", '{}'), ?1), 'document'), "name" = ?2, "stock" = NULL [{"color":"blue","legacy":null} Cordless drill]
[{"op":"array_append","path":"/tags","value":"clearance"},{"op":"replace","path":"/price","value":19.99}]
postgres SET "tags" = array_append(COALESCE("tags", '{}'), $1), "price" = $2 [clearance 19.99]
[{"op":"add","path":"/reviews","value":["0190f3c2-…-000000000002"]}]
[E2076] path '/reviews' at index 0: path not allowed
```

## Cursor validation

Schema-backed cursor keys validate type, numeric range, and nullability before SQL construction (E2082). Manually constructed schemas need `CursorKey.NumberKind` / `SortFieldSchema.NumberKind` for numeric bounds. A `ListQuery`'s key is always typed; a keyset composed by hand (`Keyset`, `ValidateCursor`) with a key that declares no type validates canonical non-null scalars only. A decimal key carries its canonical text and orders by value on every backend ([decimals](schema-configuration.md#decimals)). Other pointer-receiver `driver.Valuer` / text-marshaler scalar keys can supply canonical values, but the package cannot infer a custom database scalar's ordering from its Go encoding: declare such a column with the scalar it holds (`storage:"scalar:decimal"`), or choose keys with a known consistent SQL/Go representation. Cursors carry sort metadata, not authorization: reapply server policy on every page.

[HTTP parameters](http-errors.md) · [Patching JSON documents](patches.md#json-documents) · [Relations](relations.md)
