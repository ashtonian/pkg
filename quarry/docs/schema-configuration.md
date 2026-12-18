# Schema and configuration

[Package overview](../README.md)

Declare each resource once (`quarry.Define`, [definitions and writes](#definitions-and-writes)) and bind one `quarry.Resource[T]` on the provider at startup (`Definition.Bind`, or `quarry.New` for both). Schema generation validates tags before requests arrive; explicit tags expose only the operations the endpoint supports. Customize schemas before serving requests, then treat them as immutable.

## Struct tags

| Tag | Example | Used by | Meaning |
|-----|---------|---------|---------|
| `quarry` | `"filter,sort,patch,facet,search,include"` | all | Subsystems the field joins; `"-"` excludes it. `patch` makes a client write the field in a create, replace and update, `create` in a create alone, and `server` the server alone (`ParseServerMergePatch`): one of the three at most ([who writes a field](#who-writes-a-field)). The writes that must name a field are its `required` tag's; `required` here fails schema generation, naming the `required` tag that says the same (`required:"create,replace"` for a `patch` field, `required:"create"` for a `create` field). `facet` and `include` go beside `filter`, since a field is faceted and included through its filter schema; `sort` and `search` stand alone. Any other value fails schema generation |
| `json` | `"name"` | all | External field name, as Go 1.27's encoding/json reads it: the tag's name, else the Go name; `"-"` hides the field from requests; `"-,"` names it `-` (`core.WithFieldNameTag` picks another tag) |
| `db` | `"name"` | all | SQL column; must be an identifier; options after `,` are ignored; `"-"` is not a column. Default: snake_case of the external name, or of the Go name for a field `json:"-"` hides (`core.WithColumnTag` picks another tag) |
| `filter_ops` | `"eq,ne,in"` | filter | Allowed operators; each must apply to the field (`filter.FieldOperators`: its type's, `filter.OperatorsFor`, and a [database enum](#database-enums)'s equality, sets and NULL tests alone) |
| `patch_ops` | `"replace,remove"` | patch | Allowed operations; `remove` requires a type that holds NULL (`core.IsNullableType`: a pointer, slice, map, interface or a type such as `sql.NullInt64`), and not a slice `minitems` keeps non-empty. A create or a replace writes a field whole, so only where they allow `replace`: a replace holds any other, a create refuses it (E2091), and a field required on create or replace without `replace` fails definition |
| `enum` | `"active,offline"`, `"'net 30, eom',' padded'"` | filter, patch | Allowed values of a string field, or of each element of an array of strings, a struct member's path included, and of a typed document's member on every write ([document member rules](#document-member-rules)). Plain values are comma-separated and trimmed; a value in single quotes keeps its commas and edge spaces, a doubled quote inside it is one quote (`'it''s'`), and `''` is the empty string. An empty plain value, an unterminated quote, or an enum on any other type fails generation. Beside `storage:"enum"` it lists a [database enum](#database-enums)'s labels in the order its type declares them |
| `minlen`, `maxlen` | `"3"` | patch | Fewest and most characters of a string, inclusive (per element on array fields). Characters are Unicode code points, as a `CHAR(n)` / `VARCHAR(n)` column and `char_length` count them. A non-negative integer; `minlen` above `maxlen`, or either on a field that is not a string or an array of strings, fails schema generation |
| `min`, `max` | `"0.01"`, `"1e6"` | patch | Least and greatest number, inclusive (per element on array fields). A decimal literal compared exactly with an int or decimal value, and at the field's precision with a float (`max:"0.1"` admits a `float32` field's 0.1). `min` above `max`, or either on a field that is not a number or an array of numbers, fails schema generation |
| `minitems`, `maxitems` | `"1"`, `"8"` | patch | Fewest and most elements of a list, inclusive, as PostgreSQL's `cardinality` counts them: an array column's, or a list of any other element a document column holds as a JSON array (`[]Line` of structs, maps, lists or decimals). Checked on a list every write sets whole: a create, a replace, an upsert, a merge patch, a JSON Patch `replace` or `add` of the field, and a Go value's (E2077). An element added, appended or removed is left to the store; on a document column SQL writes none (E2070). The schema document publishes both. A slice field with `minitems` above zero is not nullable: null and `remove` would empty it, so the schema drops `remove` and refuses null (E2077), while a pointer to a slice still clears to NULL. A non-negative integer; `minitems` above `maxitems`, either on a field that is no list (a map, `[]byte`, a type that writes its own JSON), or on a relation, fails schema generation |
| `default` | `"draft"`, `"10"`, `"[]"` | patch | A typed document member's default, on the operations `default_on` lists: a string member's text as written, any other's JSON ([document member rules](#document-member-rules)). A row's field takes none: a column's default is `quarry.Default` or `quarry.GeneratedDefault` ([defaults](#defaults)), and schema generation refuses the tag there, naming them |
| `default_on` | `"create,replace"` | patch | The operations a member's `default` applies on, from `create`, `replace` and `patch`; all three without it. A row's field takes none: `quarry.DefaultOn` scopes a column's default |
| `required` | `"create,replace"` | patch | The operations whose writes must give a typed document member ([document member rules](#document-member-rules)) or a row's field ([required fields](#required-fields)) a value, from `create`, `replace` and `patch` |
| `indexed` | `"true"` | filter | Cost hint: the field is indexed. `"true"` or `"false"`; any other value fails schema generation |
| `sort_default` | `"desc"` | sort | The default sort field and direction, `asc` or `desc`; on one sortable field at most. Any other value, a second field, or a field without `sort` fails generation |
| `relation` | `"device_tags,device_id,tag_id[,pk[,tenant_col]]"`, `"stock_tags,warehouse_id+sku,tag_id,warehouse_id+sku"`, `"stock_tags,tag_id,warehouse_id+sku"` | filter, patch, facet, include | A virtual relation field: the table holding the pairs, its owner and target columns (see Relations); every part must be an identifier. A key of several columns joins them with `+`: an owner key in the owner and `pk` parts, paired by position, a target key in the target part, whose columns the struct the field's slice holds types ([pair tables](pair-tables.md)) |
| `relation_name` | `"tag_ids"` | hidden relation fields | Explicit external name when a virtual relation is hidden by the field-name tag (for example `json:"-"`); preserves acronym spellings. Ordinary visible field names are unchanged |
| `facet` | `"terms:20"`, `"range:0-50,50-100,100+"` | facet | Facet aggregation, on a field (or struct member) with the `facet` capability. `terms[:<limit>]` counts values of a type every backend keys alike: string, bool, int, float, decimal, date, timestamp, time, uuid, macaddr, or an array of one; the limit is at least 1 and has no cap, as a tag is not request input (a request's own limit is). `range:<lo>-<hi>,…,<lo>+` buckets a scalar int, float or decimal field: each range holds values from its minimum, inclusive, to its maximum, exclusive; bounds are finite, each minimum below its maximum, and no two ranges overlap. Anything else fails generation, and `BuildFacetQuery` refuses the same on a hand-built schema |
| `elements` | `"by:string;priority:int"` | filter | Typed members of each element of a JSON array, filtered together with `$some` / `$none` / `$every` ([array elements](queries.md#array-elements)); a slice-of-struct document derives them from its element type's members tagged `quarry:"filter"` |
| `paths` | `"color:string:filter+sort+facet;size:int:filter+indexed;dims.w:float;tags:[]string"` | filter, sort, facet | Typed members of a map / `any` document, filterable (with `sort` sortable, with `facet` a terms facet) as `<field>.<member>` ([JSON paths](queries.md#json-paths)); `[]<type>` declares an array of that type, filtered by `$contains` and its elements by `$some` / `$none` ([array elements](queries.md#array-elements)), never sorted, faceted by terms only; struct documents derive theirs from members tagged `quarry:"filter"` / `quarry:"sort"`, with `facet` beside `filter` |
| `storage` | `"jsonb"` (default), `"json"`, `"text"`, `"scalar:decimal"`, `"enum"` | filter, sort, patch | `enum` declares a string field's column a [database enum](#database-enums), its labels in the `enum` tag. Otherwise, how a document column holds its JSON ([json and text columns](#documents-in-json-and-text-columns); a document a unique index covers takes `jsonb`: [unique constraints](#unique-constraints)). Written out on a struct, map or list type that writes itself (`driver.Valuer`), `jsonb`, `json` and `text` declare that the column holds the value's JSON, as `quarry.ColumnType` to a JSON type does ([types that write themselves](#types-that-write-themselves)); a column `ColumnType` declares JSON takes no other of them. `scalar:<type>` marks a struct the database holds as that scalar — `string`, `int`, `float`, `decimal`, `bool`, `timestamp` or `uuid` — which filters and sorts as one (no paths). A struct sort key (a `driver.Valuer` or `encoding.TextMarshaler`) must declare it, or generation fails naming the field and this tag: undeclared, the database would order the column by its own rules, PostgreSQL a text column by its collation, while a cursor compares the value by code point |
| `geo` | `"jsonb"`, `"geography"`, `"geometry"` | filter | Geo field storage |
| `geo_srid` | `"3857"` | filter | SRID of a native `geometry` column (jsonb / geography are 4326) |
| `geo_lat`, `geo_lon` | `"$.latitude"` | filter | Members of a JSONB point |
| `label`, `description` | `"Name"` | schema response | The field's documentation, as JSON Schema's `title` and `description`: the schema document's `label` and `description` |
| `json:",string"` | `json:"id,string"` | filter, patch | A bool, integer or float column travels as a JSON string holding its value, as encoding/json writes it ([quoted values](#quoted-values)) |

Schema generation refuses a key on a walked field, hidden fields included, that quarry does not read but that misspells one of the keys above: one equal to it ignoring case, `-` and `_` (`filterOps`, `minItems`), or one inserted, deleted, replaced or swapped character from it (`filter_op`, `ptach_ops`). Quarry would otherwise ignore it without a word, and a dropped `patch_ops` or `maxlen` widens what requests may do. The error names the field, the key written and the key meant. It refuses the keys it no longer reads too, naming what replaced each: `immutable`, replaced by a field's `writable` in the schema document and `quarry:"create"` for a field only a create sets; and the layout hints `group` and `order`, which nothing in quarry read, replaced by a key the application that lays out its fields reads itself. The field-name and column tags are not compared, as other libraries' keys sit one character from them (`bson` beside `json`). A key another library reads that is near one of quarry's, such as a router's `path` beside `paths`, is left alone once named with `core.WithForeignTagKeys`.

### Fields and embedding

Every schema, the resource's columns, its cursors and its patch paths come from one walk of the type (`core.StructFields`), so they always agree. The walk sees the fields encoding/json writes. A struct embedded without a field-name tag has its fields promoted, through any depth, through pointers and through unexported struct types, so a server type can embed its wire type and keep every filter, sort and patch field. Fields `json:"-"` hides stay in the walk for columns and server-only paths, at any depth: having no name, a hidden field is never shadowed.

A name two fields claim goes to the field encoding/json writes: the shallower one, and at one depth the one whose tag names it. So a server type can shadow a field of the wire type it embeds, with another column or a narrower type, and requests reach the outer field.

Schema generation refuses the shapes encoding/json resolves silently:

- two promoted fields with one name at the same depth, both tagged or both untagged (encoding/json drops both);
- an embedded struct hidden whole by `json:"-"` (hide its fields one by one);
- an unexported embedded struct named by the field-name tag;
- two fields with one column, hidden fields included, at one depth or two.

A field promoted through an unexported embedded pointer is promoted for names, filters and sorts, but nothing fills it: a row scan fills a fresh row, where the pointer is nil, a patch writes a copy, where the caller's row shares it, and reflection can neither allocate that pointer nor point it at a copy. So `New` refuses a column it reads whose field is promoted that way, a computed column (`ReadExpr`) included, naming the column, the field and the embedded type, and schema generation refuses `quarry:"patch"` or `quarry:"server"` on such a field ([typed document behavior](patches.md#typed-document-behavior)). Export the embedded type, or embed it by value: reflection sets the fields an unexported struct embedded by value promotes, as encoding/json does. A column left out of `ReadColumns` is never scanned, so a resource can keep such a field as long as it neither reads nor patches it.

A stored document's members are named as encoding/json names them, by the `json` tag alone (`core.JSONFieldsOf`): the document type's other tags name nothing, and of them quarry reads only its [member rules](#document-member-rules), a struct it embeds with `json:"-"` holds nothing, a struct embedded inside itself contributes its fields once, an unexported embedded struct its tag names is a member unless its type, or a pointer to it, has a method encoding/json calls (`MarshalJSON`, `UnmarshalJSON`, `MarshalJSONTo`, `UnmarshalJSONFrom`, `AppendText`, `MarshalText`, `UnmarshalText`, or `IsZero` under `omitzero`), which it cannot call through an unexported field and so leaves the member out, a struct embedding two types with their own JSON methods, which collide, holds those types' fields as encoding/json writes them, and a name two of its fields claim at one depth belongs to neither. A document type with a tag reflect cannot read whole is refused, as a row type is. Reading a row checks each JSON column's member names against its Go type in one pass, each name as decoding reads it, invalid UTF-8 replaced by U+FFFD: a struct member spelled in another case, which decoding writes to a field it names (the error names that field: of the fields whose names differ from the member only in case, the shallowest, then the first declared; a `case:strict` field is matched only exactly, so its other spellings are unknown members, which decoding drops), a map key that does not read back as written (`"01"` for an integer key, `"0:0:0:0:0:0:0:1"` for a `netip.Addr`) and a member given twice are refused. Merge patches name a document's members the same way, so a document type held in a map, a pointer, a slice or an array works wherever it sits. A document column's own struct type and element type are also walked with the rules above when the resource is built, for the member capabilities their `quarry` tags grant. A document type holding, at any depth (through pointers, slices, arrays and map values), a member promoted through an unexported embedded pointer is refused when the resource reads its column or a patch path writes it: encoding/json writes that member while the pointer is set, and cannot decode it into the zero value a scan decodes into or the fresh value a patch does. The error names the column or field, the document type, the member's field and the embedded type. A type with its own JSON methods, or one that decodes itself from a JSON string through `UnmarshalText`, is not looked into, and the column of an `sql.Scanner`, which decodes the driver's value itself, is refused only when `ScanJSON` names it (`RowScanner`).

A field's data type comes from its Go type (`core.TypeOf`): string / int / float / decimal / bool / timestamp / date / uuid scalars, the [time, interval and network value types](#time-interval-and-network-values), a UUID being any named 16-byte array whose zero value marshals to the nil UUID's text (the standard library's `uuid.UUID`, `github.com/google/uuid`, `github.com/gofrs/uuid`), while a named 16-byte array that marshals to other text, such as a ULID or a hexadecimal hash, is a string compared, sorted and paged by that text, stored as text, and a bare `[16]byte` is binary and a decimal any named type with the `core.Decimal` method set ([decimals](#decimals)); slices of those other than decimals are native `array`s (PostgreSQL arrays, JSON text on SQLite); maps, `any`, `json.RawMessage` and other slices are `json` documents (`jsonb`); structs are `object` documents. A nullable wrapper — a struct of a value and a `Valid bool` whose zero value is NULL (`core.NullWrapperOf`: `sql.NullInt64`, `sql.NullTime`, `sql.Null[T]`, `uuid.NullUUID`, `decimal.NullDecimal`, pgx's `pgtype.Int8`, `pgtype.Text`) — is its value's type, NULL while `Valid` is false: an `sql.NullInt64` field filters, sorts and patches as a nullable int, and may be a key or tenant column as a pointer may. The rule takes exactly those two fields, so `pgtype.Timestamptz`, which adds `InfinityModifier`, stays an `object`, and it types the value field as itself, so `pgtype.UUID`'s bare `[16]byte` is binary, not a `uuid`. Inside a document (an `object` member, a `json` slice's element) a wrapper is the struct encoding/json writes (`core.MemberTypeOf`).

Declare physical storage with `quarry.ColumnType(column, core.SQLJSON)` / `core.SQLJSONB`, or `core.WithColumnTypes(map[string]core.SQLType{...})` for a lower-level parser. Column names follow the configured column tag/mapper, including hidden and unread fields. Declared JSON strings, bytes and scalar slices use document operators and JSON binding; typed objects retain their member schemas. JSON columns cannot be sorted or searched. `core.SQLTextArray`, `core.SQLInt32Array` and `core.SQLUUIDArray` retain native array semantics, and over a list type that writes itself they keep the column the list's elements ([list types that write themselves](#types-that-write-themselves)). Each schema generator owns a copy of its declarations, so resources over the same Go type can use different storage profiles.

#### Types that write themselves

A struct, map or list type that is a `driver.Valuer`, or whose pointer is, writes its own column value, JSON or not, and a read hands what the column holds to its `Scan`. Every write that sets such a column whole stores what `Value` writes of the whole value: a create, a batch, `ServerCreate`, `ServerCreateMap`, both halves of an upsert, a replace, `ServerReplace`, and a JSON Patch `add` or `replace` of the column. A body's object or array is decoded into the type first, so a member it leaves out takes its zero value: a create of `{"point":{"x":5}}`, for a struct writing `x:y`, stores `5:0`. Inside a document such a type is what encoding/json writes of it, and merges and takes operations below it as any member does. Two kinds of column hold the value's JSON or a list's elements instead, and neither its `Value` nor its `Scan` is called for them:

- **A column declared JSON** holds the value as JSON, a typed document like any other. Declare it with `quarry.ColumnType(column, core.SQLJSONB)` (or `core.SQLJSON`), or with the field's storage tag, written out: `storage:"jsonb"`, `storage:"json"`, or `storage:"text"` for a column of text, which holds the JSON's text ([json and text columns](#documents-in-json-and-text-columns)). The tag declares the column `core.SQLJSONB` or, for `json` and `text`, `core.SQLJSON` (`Resource.ColumnSQLType`). A tag that declares a scalar (`storage:"scalar:string"`) declares no JSON: the column holds the scalar `Value` writes.
- **A native array** holds the elements as an array, on PostgreSQL and CockroachDB. The column is one when it is declared so (`core.SQLTextArray`), when its elements' type makes it one (a list of `core.Interval`), or when the [catalog check](operations.md#the-catalog-check) reads that it is. So `lib/pq`'s `StringArray` needs no declaration over a `text[]` column, in any pgx execution mode. SQL built before the check, or for a dialect given no catalog, takes an undeclared column for one that holds the type's own text: call `Provider.Check` first, or declare the column. On SQLite, which has no arrays, a column declared one holds the elements as JSON text.

A list of decimals, structs or lists is a `json` document to quarry, not an `array`, so an array column of one, `numeric[]` say, keeps to the type's own `Value` and `Scan`: `Value` writes the array literal, and `Scan` is handed the array's text in pgx's `exec` and `simple_protocol` modes and its binary form in the others.

The request and response JSON is the value's JSON in every case, a list's elements or a struct's or map's members, and limits, validators and policies read it.

Any other column holds whatever text `Value` writes, which need not be JSON, so the database cannot reach inside it, and no write or read that would is sent to it:

- **A merge patch's object** for a struct or map column is E2077 when the patch parses, under `WithPatchFindings` too, whose message says the column holds whatever text `Value` writes and names `quarry.ColumnType(column, core.SQLJSONB)` and, for a column of text or json, `storage:"text"` and `storage:"json"`. Any other value a merge patch gives the column, a list's array or a Go value of the type (`ServerMergePatchMap`), writes it whole. An upsert writes each member it names whole ([resolving conflicts](writes.md#resolving-conflicts)), so it never merges into one.
- **A JSON Patch operation below the column** of a struct, a map or a list of documents, on a path the resource declares below it (`/point/*` from `quarry.CustomizeSchemas`), is E2077 the same way, its source included for a `move` or a `copy`, unless an earlier operation of the patch writes the column whole: the operations after that one apply in Go to the value it wrote, which is then written whole through `Value`.
- **An append to a list of scalars** (`array_append`, or an `add` at `/tags/-`) is E2077 when the update is composed, before any statement, where the catalog says whether the column is a native array, unless an earlier operation writes the list whole. Its message names a native array (`quarry.ColumnType(column, core.SQLTextArray)` for text): a list declared JSON is a document, whose elements no update reaches either (E2070). Any other write of an element is E2070, as for a native array ([appending to an array](patches.md#appending-to-an-array)).
- **A filter, a sort or a facet that reads inside the column** is refused the same way ([types that write themselves](queries.md#types-that-write-themselves)). A struct, a map or a list of documents takes the NULL tests alone, which the schema document lists alone: another operator is E2072 when the filter parses, and a path its type's member tags imply, which the document does not list, is E2071 to filter or facet by and E2079 to sort by. A `filter_ops` naming another operator, a `paths` tag or an `elements` tag fails schema generation, naming the same declarations. A condition on a list of scalars' elements (`$contains`, `$some`, `$none`, `$every`) is E2072, and its facet E2071, when the list is compiled, where the catalog says whether its column is a native array, naming `quarry.ColumnType(column, core.SQLTextArray)` for text.

Declare the column JSON, or store a list as a native array, to merge into it, operate on its members or elements, or filter, sort or facet by them. A type with a `Value` and no `Scan` is read by the driver, which reads no list from text: give it a `Scan`, or declare the column ([`Valuers_ListsStoreTheirOwnText`, `Valuers_ListsLeaveElementsToTheColumn`, `Valuers_ElementsAreTheColumnsText`, `Valuers_WriteArrayLiterals`](../internal/corpus/list_valuers.go), [`Valuers_WholeWritesStoreWhatValueWrites`, `Valuers_MembersOnlyAsJSON`](../internal/corpus/valuer_columns.go), [`Valuers_FiltersOnMembersOnlyAsJSON`](../internal/corpus/valuer_filters.go), [`Valuers_StorageTagsDeclareJSON`](../internal/corpus/valuer_storage.go)).

### Quoted values

A bool, integer or float field tagged with encoding/json's `string` option, `json:"id,string"`, reads in responses as a JSON string holding its value: `"9007199254740993"`, not `9007199254740993`. A 64-bit integer then survives a client whose numbers are doubles, as JavaScript's are. Requests give the field in the same form:

- filter operands of `$eq`, `$ne`, `$gt`, `$gte`, `$lt`, `$lte`, `$in` and `$nin` are JSON strings: `{"id":"9007199254740993"}`, `{"id":{"$in":["1","2"]}}`. A flat query parameter's text is that string already (`?id=9007199254740993`). This holds for the primary key and tenant columns even when they are not tagged `quarry:"filter"`, and a relation's shorthands (`{"author":"7"}`) compare the target's key in its form;
- merge-patch members and JSON Patch values are JSON strings: `{"id":"9007199254740993"}`, `{"op":"replace","path":"/id","value":"42"}`. So are the keys of a writable relation whose target's key is quoted, in a merge patch and in `replace`, `add` and `remove` alike: `{"tags":["5","9007199254740993"]}`. A relation declared with the `relation:"…"` tag has no target resource, so its keys take the owner field's JSON form, where encoding/json ignores the option on a slice;
- the string holds the value's JSON text in JSON's own syntax — stricter than encoding/json's quoted decoding, so no `"+1"`, `"01"`, `" 1"` or `"NaN"` — and true or false for a bool. An integer may be any integral spelling (`"1.0"`, `"1e3"`), as quarry reads integers anywhere, where encoding/json refuses one. The number then normalizes as any of the field's numbers do: exactly, range-checked against its Go kind and its `min` / `max` bounds;
- a bare JSON number is refused with E2073 (filters) or E2077 (patches), naming the expected form, as encoding/json refuses to decode one into the field. A bool field also takes a bare JSON boolean, which is the same value;
- a JSON Patch `test` compares canonical text, so `"5.0"` tests equal to a stored 5, and its value meets the field's bounds as a replace's does. A `copy` or `move` between a quoted and an unquoted field is refused: the value would not decode into the other.

Code passes Go values: `ParseFilterMap`, `MergePatchMap`, `ServerMergePatchMap` and `ValidateOperations` take the field's Go number (`int64(5)`) as well as its quoted text, while a `json.Number` there is a decoded bare JSON number and is refused. Policy constraints and resolved memberships take Go values too. SQL binds the number and `filter.Evaluate` compares it, so the SQL dialects and the Go evaluator select the same rows (`filtertest.RunQuoted`). The schema document marks each such field and patch path `"wire": "string"`, a relation path's for each key; `quarry/client` sends them as `client.Quoted[T]` (a relation's as `client.Relation[client.Quoted[K]]`) and the TypeScript SDK validates them as strings, checking a patch value's integer kind and bounds exactly.

encoding/json ignores the option on a type that marshals itself (`json.Marshaler`, encoding/json/v2's `MarshalerTo`, `encoding.TextMarshaler`, on the value or, for the addressable values a page encodes, its pointer), and so does quarry. On a string field, which encoding/json quotes a second time, the option changes nothing quarry reads. Inside a JSON document a quoted member is stored as text that a number or bool path cannot compare, so a path onto one is refused: one derived from struct tags, one declared in the `paths` or `elements` tag, a sort path, and one `Resource.WithPaths` adds. Drop the option, or declare the member a string. `filter.ResourceSchema.WithPaths`, which has no Go types, cannot tell.

### Document member rules

A typed document's members take the rules a column takes: a default, the operations they are required on, and the constraint tags. Each is a tag beside the member's `json` tag:

```go
type Profile struct {
	Name   string `json:"name" required:"create,replace"`            // sent on a create and a replace
	Status string `json:"status" default:"draft" default_on:"create"` // "draft" on a create; a replace that leaves it out stores ""
	Limit  int    `json:"limit,omitempty" default:"10"`               // 10 on every operation
	Mode   string `json:"mode" enum:"auto,manual" default:"auto"`
	Owner  string `json:"owner" required:"create" default:"system" default_on:"replace,patch"`
}
```

The operations are the writes that set a document, or an object within one, whole:

- `create`: a create body, a batch, `ServerCreateMap` and an upsert's insert;
- `replace`: a replace body, `ServerReplace` and an upsert's update. An upsert's body is a create's too, so it is held to the create's rules first;
- `patch`: a JSON Patch `add` or `replace` of the column, of an object below it or of an element, and a merge patch where the column holds no document, which writes the merged object whole ([typed document behavior](patches.md#typed-document-behavior)).

A member a whole write leaves out, or sends as a `null` its type holds none of, takes its default for the write's operation; else, where the operation requires it, the write is refused with E2077 naming the member (`Finding.Member` under `WithPatchFindings`); else it takes its zero value. A struct held by value that the write leaves out is written as an object that names no member, so its own members' defaults fill it and its required members are refused, unless its zero value is one its tags leave out (`omitzero`). So are a map's value and a list's element sent as `null`. A `null` a member holds, a pointer's, is its value. A patch never fills, nor requires, the members of a stored object it does not write whole: a merge into a stored document writes the members it names and keeps the rest. On a patch, a member it requires can neither be removed nor set to `null`, a `null` it holds included: a JSON Patch `remove`, a `replace` or `add` of `null`, a `move` from it, and a merge's `null` are E2077.

`ServerCreate` and `ServerReplace` take a Go value, which carries every member, so no default applies to it and a required member's zero value is stored.

`default` is the member's value as its document holds it: a member whose kind is string, behind any pointers (`core.Date` and other named strings included), takes the tag's text as written, and any other member reads it as JSON (`default:"10"`, `default:"true"`, `default:"{\"k\":\"v\"}"`). A member whose type writes no zero value, such as `core.Date`, which encodes no empty date, needs a value: a whole write that leaves it out with no default is refused as a required one is (`member "due" needs a value`), not with the encoder's error. Give it a default, or make it a pointer.

The constraint tags (`enum`, `minlen`, `maxlen`, `min`, `max`, `minitems`, `maxitems`) hold a member on every write that sets it, at any depth, in a list's elements and a map's values: a whole write, `ServerCreate`, `ServerReplace` and `ServerMergePatchMap` of a Go value included, a merge patch's members, and a JSON Patch value below the document, whose element of a list is held to the list's `enum` and bounds. A member a write leaves out, and one its type leaves out when empty, is not held; a `null` passes every constraint but a `minitems` above zero on a slice. A refusal is the E2077 a column's constraint gives, its path the member's (`/profile/mode`) and its cause a `*patch.ConstraintError`; under `WithPatchFindings` a patch keeps it as a finding of the constraint ([keeping broken constraints](patches.md#keeping-broken-constraints)). An element added to a list below a document is held to its elements' constraints, but the list's element counts are left to the store.

The schema document publishes the members' rules in the section of each write ([schema discovery](#schema-discovery)), and a `quarryopenapi` create or replace body states its own.

`Define` refuses, naming the document type and the member:

- a `default` that does not decode into its member, that breaks the member's constraints, or that leaves out a member its own type requires, on any operation it applies on;
- a member required and defaulted on one operation;
- an operation that is none of `create`, `replace` and `patch`, an empty or repeated one, and `default_on` without `default`;
- a non-string member's `default` that is not JSON, and a constraint tag it cannot read or the member's type cannot hold: `enum` on what is no string or array of strings, and the bounds as a field's, `minitems` and `maxitems` on a list of any element, structs, maps or lists included, and no map.

A default the application may change later belongs where it is read: keep the member a pointer with `omitempty`, and resolve its default when reading. A `default` tag, by contrast, stores its value in each row.

## Keys

A resource's key is the columns `quarry.PrimaryKey` names, in key order: `"id"` alone unless it names others. The columns must be unique together among the table's rows, and the schema must hold them so ([a key the schema holds unique](#a-key-the-schema-holds-unique)): columns two rows share page one of them out of every list and let an update by key change both. A key of several columns, such as a stock table's `("warehouse_id", "sku")`, serves wherever a one-column key does:

| Where | One column | Several columns |
|---|---|---|
| Lists | The keyset ends on the key column, unless the sort names it | The keyset ends on each key column the sort does not name, in key order and in the sort's direction, so pages are stable under every sort; a cursor minted under another key is refused (E2082) |
| Requests | The key column is a request field, tagged or not, the `TenantColumn` of a table with one row per tenant included, taking `eq`, the ranges and `in` as its type does (`filter.KeyOperators`: no range on a boolean, network or [database enum](#database-enums) key) | Every key column is a request field, each taking its own type's, but the `TenantColumn`: the scope names the tenant, so a filter on it is refused (E2071) unless its field is tagged `quarry:"filter"` |
| A row's key | `Resource.Key(item)` is a `quarry.Key` of one value | A `quarry.Key` of a value per column, in key order |
| Updates | `ByID(id)`, `ByIDs(ids...)`, or `ByKey` / `ByKeys` with one-value keys | `ByKey(k)`, `ByKeys(ks...)`; a key of another length than the key is `ErrKeyInvalid`, naming both lengths. One key compiles to the AND of its columns' equalities, a set of keys to the row value of the columns `IN` the set, bound as one parameter whatever its size |
| Update batches | `RowUpdate.Key`: one-value keys | `RowUpdate.Key`: a value per column; rows lock in key order, column by column |
| Relations | Each correlation is one column | Each correlation pairs a column with each key column, by position ([keys of several columns](relations.md#keys-of-several-columns)); a request names a related row by its key without the tenant column ([keys that hold the tenant](relations.md#keys-that-hold-the-tenant)) |
| Schema document | `"key": ["id"]` | `"key": ["warehouse_id", "sku"]` |

A key column is of any scalar type (`core.IsKeyType`) but an interval: a string, UUID, integer, float, decimal, boolean, date, time of day, timestamp or network value. A document, array, geometry or opaque column has no equality to identify a row by, and `New` refuses it as a key column, naming it. An interval names no row alike on every backend: a filter compares intervals by value ([interval equality](#interval-equality)), but a key names its row by what the row stores, and `1 mon` and `30 days` are stored as two values. A PostgreSQL primary key, which compares by value, holds one of them; CockroachDB's index on the bare column holds both, and a lookup of `30 days` finds one row through the index and both by a scan; and the canonical text Go tells keys apart by holds both (`P1M`, `P30D`). `New` and `filter.NewListQuery` refuse an interval key column (`core.ErrIntervalKey`); key such a table by another column. Wherever a key is compared it compares as a filter compares its type, one rule for every statement and for Go:

| Where | How a key compares |
|---|---|
| Updates by key, key sets (`ByKeys`, a relation's `$in`), relation joins, include and facet owner sets, membership lookups | Each column through the operand a filter's equality on its type uses: a decimal by value (`parse_decimal_key` on SQLite, `numeric` on PostgreSQL), so a stored `"1.50"` is the key `1.5` and two 20-digit keys one apart stay apart; a date by its day; a timestamp at its instant. A set binds as one parameter |
| Include and facet keys | The key's canonical text (`core.KeyTextOf`), which the statement writes per row: `1.5` for a stored `1.50`, a timestamp as its fixed-width UTC text, a key of several columns as the JSON array of its columns' texts |
| Go identity (an update batch's duplicate check and the check that each part read its own targets, include grouping) | `core.KeyTextOf` of the normalized key: equal exactly when the database holds the keys equal; `-0` is `0`, NaN and the infinities are no key |
| Update batch lock order | `filter.KeyOrder`, which `core.CompareCanonical` mirrors in Go: decimals and numbers by value, timestamps by instant, strings by code point; a network value, which no sort orders, in PostgreSQL's network order ([network keys](#network-keys)); a database enum's label by its position ([database enums](#database-enums)) |

### A key the schema holds unique

`Provider.Check`, or the resource's first request, refuses a key the table's own constraints do not hold unique ([the catalog check](operations.md#the-catalog-check)). A key is held when it has every column, in any order and perhaps with others, of one of these:

- the table's primary key;
- a unique constraint or unique index over every row, all of whose columns are `NOT NULL`.

| The table has | The key it holds |
|---|---|
| `PRIMARY KEY (id)` | `"id"`, the default; also `"tenant_id", "id"`, or any key with `id` in it |
| `PRIMARY KEY (tenant_id, id)` | `"tenant_id", "id"`; `"id"` alone is refused, a `TenantColumn` declared or not: two tenants may hold one id |
| `PRIMARY KEY (id, at)`, as a table partitioned by `at` must have | `"id", "at"`; `"id"` alone is refused: two partitions may hold one id |
| `UNIQUE (sku)`, `sku` `NOT NULL` | `"sku"` |
| `UNIQUE (sku)`, `sku` nullable | None: two rows may hold `NULL` |
| A partial unique index, or one over an expression such as `lower(sku)` | None: it says nothing of the other rows, or of the column's own values |
| None, or a view | None |

What each database vouches for is read from its catalog. PostgreSQL's index must be valid (one a failed `CREATE INDEX CONCURRENTLY` left, or `ON ONLY` a partitioned table whose partitions lack it, is not), and a `NOT NULL` added `NOT VALID` counts once it is validated. CockroachDB's own columns in a hash-sharded or `REGIONAL BY ROW` index do not count, as it holds the declared ones unique alone. SQLite's `INTEGER PRIMARY KEY` is the table's rowid, a key with no index; any other `PRIMARY KEY` column of an ordinary SQLite table may hold `NULL` unless it is declared `NOT NULL`. The check takes such a key all the same, since `id TEXT PRIMARY KEY` is how SQLite tables are commonly declared; declare it `NOT NULL` too, as a row without a key is refused when a write reads it. A key column of a PostgreSQL domain is nullable here unless the column itself is `NOT NULL`.

The refusal is a `*quarry.DeclarationError` that names the key and every unique index found:

```text
quarry: events: declares PrimaryKey("id") (the default), which table events does not hold: no primary key or unique constraint of its holds (id) unique; it holds events_pkey (id, at), the key; declare a key it holds unique, or UnverifiedKey for a resource that only reads
```

Declare the columns of a constraint it lists (`quarry.PrimaryKey("id", "at")`), or add the constraint in a migration.

`quarry.UnverifiedKey()` declares that the schema holds no such key, as of a view or a materialized view, whose columns no database declares `NOT NULL`. The key is then not judged, and the resource only reads. It serves `list`, its counts, `facets` and `get`; `Define` refuses [`Operations`](#served-operations) naming a write, and every write and write builder called from Go is `quarry.ErrKeyUnverified` before any statement. The option makes the key no more unique than the rows are, so where two rows share one, paging can skip rows: a list whose page ends between them continues after the key and never returns the second. A get of that key, alone or among others (`GetMany`), is `quarry.ErrKeyRepeated`, naming the resource and the key, and never one of the rows; `Exists` is true. No relation to the resource can be `Expandable`, since an expansion names each related row by its key, and `NewModel` refuses one. A provider opened with `SkipCatalogCheck` judges no key either, and writes by the key as declared.

### Network keys

A key column of inet or cidr values pages in PostgreSQL's order of them, on every provider but CockroachDB, which refuses it: by family (IPv4 first; an IPv4-mapped IPv6 address such as `::ffff:10.0.0.1` is IPv6), then the network address, then the prefix length, then the address. So `9.255.0.0/16` comes before `10.0.0.0/7`, whose network starts at `10.0.0.0`, `10.0.0.0/8` before `10.0.0.0/16`, and `10.0.0.128/24` before the host `10.0.0.1`. One encoding of that order, `core.NetworkKey` (bytes that compare as the values do), is the order everywhere quarry holds it:

| Provider | A network key's order |
|---|---|
| PostgreSQL | The column's own (`ORDER BY key`), so the primary key's index serves each page, forwards and backwards, with no sort |
| SQLite | `parse_network_key(key)`, the key's `core.NetworkKey`, which [`quarrysql`](../quarrysql/README.md#functions) registers; an expression index on it serves the pages ([index design](operations.md#index-and-query-design)) |
| CockroachDB | Refused: CockroachDB orders an `INET` by its prefix length before its address (`10.0.0.0/8` before `9.255.0.0/16`, every /31 before every host), and has no `network()` to order by. `New` and `filter.NewListQuery` with the dialect fail with `filter.ErrUnsupportedDialect` (under `quarry.ErrUnsupported` from `New`) naming the column; key such a table by another column |

A key normalizes by one rule wherever it binds, `core.NormalizeKey`: a value per key column, each read as the database holds it (`core.StoredValue`: a `driver.Valuer` stands for the value it writes) and normalized as its column's type. An update's targets (`ByKey`, `ByKeys`, `RowUpdate.Key`), `ParseKey`, the owner keys relation statements and includes bind, a relation's members, and key sets all go through it, and a policy's key constraint (`filter.PolicyConstraint.Fields`) reads each position the same way, so a key whose Go value is a codec names the row the driver stored, in each, and a negated key constraint excludes it.

PostgreSQL holds a timestamp at microseconds and rounds a finer one, half to even, as it reads it; an update batch's keys are held at that precision (`Dialect.StoredKeyValue`), so a key a few nanoseconds off names the row there, and SQLite, which holds the canonical text as written, names no row by it. The tenant column may be a key column, as `("tenant_id", "sku")`; the soft-delete column may not.

<!-- output of ExamplePrimaryKey -->
```text
SELECT "stock"."warehouse_id", "stock"."sku", "stock"."qty" FROM "stock" WHERE "stock"."qty" > $1 ORDER BY "stock"."qty" DESC, "stock"."warehouse_id" COLLATE pg_c_utf8 DESC, "stock"."sku" COLLATE pg_c_utf8 DESC LIMIT 3
[0]
UPDATE "stock" SET "qty" = $1 WHERE ("stock"."warehouse_id" = $2 AND "stock"."sku" = $3) RETURNING "stock"."warehouse_id", "stock"."sku", "stock"."qty"
[7 w1 a]
UPDATE "stock" SET "qty" = $1 WHERE ("stock"."warehouse_id", "stock"."sku") IN (SELECT "k"."warehouse_id", "k"."sku" FROM unnest(COALESCE($2, ARRAY[(NULL::"stock")."warehouse_id"]), COALESCE($3, ARRAY[(NULL::"stock")."sku"])) AS "k"("warehouse_id", "sku")) AND ("stock"."warehouse_id", "stock"."sku") IN (SELECT "k"."warehouse_id", "k"."sku" FROM unnest(COALESCE($4, ARRAY[(NULL::"stock")."warehouse_id"]), COALESCE($5, ARRAY[(NULL::"stock")."sku"])) AS "k"("warehouse_id", "sku")) RETURNING "stock"."warehouse_id", "stock"."sku", "stock"."qty"
[7 {w1,w2} {a,a} {w1,w2} {a,a}]
```

The list sorts by `qty` and ends its keyset on both key columns; the first update reaches one row by its whole key, the second a set of keys bound as a parameter per key column, however many keys it holds, and, as `plan.Owner` renders it for the rows its `Lock` locked, those rows' keys as a second set ([locked targets](patches.md#locked-targets)). PostgreSQL reads the set as rows of the key columns alone (`unnest`), each array typed as its column (`ARRAY[(NULL::"stock")."sku"]`) and each key bound as its canonical text, which the column reads whatever its type: a key of a uuid, citext or domain column compares as that column, a date key a text column holds binds as that text, and no other column of the table is read. SQLite reads the set as one JSON parameter with `json_each`, each column by position (`json_extract(value, '$[0]')`).

## Definitions and writes

### Define and Bind

`quarry.Define[T](table, opts...)` declares a resource without a provider and returns a `*quarry.Definition[T]`. It runs every check `New` runs that needs no database: the table and every column option are SQL identifiers and the columns are T's, T's struct tags and the schemas they generate, each option against the others, and the read set ([`ReadColumns`](../README.md#configuration)). A definition can therefore live in the resource's own package as a package-level `quarry.MustDefine` (which panics with `Define`'s error), fail the program at start, and serve its schema document (`Definition.Schema()`) to a tool that opens no database, such as a client generator. `Definition.Table()` is its table.

A definition takes facts about the schema (`ResourceOption`) and holds no dependency, so a package-level one makes nothing else package-level. Where a declaration needs something with effects, it says so, and `Bind` is given it:

| The definition declares | `Bind` is given (`BindOption`) |
|---|---|
| `quarry.GeneratedKeys()`: the server makes each created row's key | `quarry.WithKeyGenerator(g)`, a `quarry.KeyGenerator` |
| `quarry.GeneratedDefault(column)`: the server computes the column's default per row | `quarry.WithDefaultFunc(column, fn)`, a `quarry.DefaultFunc` |
| nothing: every resource has a clock | `quarry.WithClock(fn)`, optional: the wall clock in UTC by default ([lifecycle columns](#lifecycle-columns)) |

`Definition.Bind(provider, opts...)` builds the `*quarry.Resource[T]` on a provider with those dependencies. It refuses a dependency the definition needs and is not given (`quarry.ErrBindOptionMissing`: `quarry: devices: the definition needs a bind option it was not given: GeneratedKeys needs WithKeyGenerator`), one it does not declare (`quarry.ErrBindOptionUndeclared`), and one given nil or twice. `Define` refuses parser options that set the clock (a hand-built `core.Option` setting `ParserConfig.Clock`), naming `WithClock`. `Bind` then runs the checks that need a provider: a computed column's expression the dialect refuses (`ReadExpr`), a key or facet the dialect cannot compare, a column type it stores as text no row scan decodes, and a declaration that needs a capability the provider lacks, refused with `quarry.ErrUnsupported` ([capability matrix](capabilities.md)): stemmed search (`SearchLanguage`) on SQLite. `quarry.New(provider, table, opts...)` is `Define` then `Bind`, and takes both kinds of option (`quarry.Option`).

#### Options given once

An option that sets one value is given once. `Define` refuses a second, whether its value differs or not, and names both as their calls are written:

```text
quarry: devices: TenantColumn("tenant_id") and TenantColumn("org_id") both set the tenant column, which is declared once
```

So options assembled from several places, such as generated ones and an application's own, never replace one another: a tenant column is not switched, and a row bound not lifted, by an option further down the list. Change the value where it is declared.

| Options | Given more than once |
|---|---|
| `PrimaryKey`, `UnverifiedKey`, `TenantColumn`, `Global`, `DeletedColumn`, `PageSize`, `MaxExpandRows`, `EstimateThreshold`, `EstimatedTotalsOnly`, `TotalsUpTo`, `CreatedAt`, `UpdatedAt`, `VersionColumn`, `WriteLimits`, `Operations` | Refused |
| `ClientKeys`, `GeneratedKeys`, `ClientOrGeneratedKeys`, `DatabaseKeys` | Refused: one key source between them |
| `SearchSubstring`, `SearchLanguage` | Refused: one search mode between them |
| `ReadColumns`, `QueryOnlyColumns`, `ColumnType`, `ReadExpr`, `AcceptParams`, `ParserOptions`, `CustomizeSchemas`, `Unique`, `LiveUnique`, `Default`, `GeneratedDefault`, `DatabaseDefault` | Each adds to the ones before it; a column or constraint declared twice is refused |
| A relation's options (`OnDelete`, `ExpandLimit`, `Includable` and the rest) | Refused by `NewModel`, naming the relation |

A definition is immutable and safe for concurrent use. Each resource bound from it holds schemas and dependencies of its own, so two bindings of one definition, such as two tests', create rows with their own generators and stamp them with their own clocks, the relations a model declares on it reach neither the definition nor a resource bound from it outside that model, and a patch one resource parsed is `quarry.ErrForeign` to another: its paths were checked against that resource's relations. `Definition.Schema()` is the document `RegisterResource` serves for a resource bound from the definition alone, revision included, and `Definition.FilterSchema()` a copy of the filter schema it parses requests by; a model's document of it (`Model.Schema`) carries the relations the model declares. A definition with relations is bound through its model ([declare relations](relations.md#declare-relations)): `Model.Bind(provider, opts...)` gives every member the `BindOption`s among `opts`, and `quarry.For(def, opts...)` gives one member its own, such as the key generator only it declares.

```go
// package device: no dependency here
var Devices = quarry.MustDefine[Device]("devices",
	quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"),
	quarry.CreatedAt("created_at"), quarry.UpdatedAt("updated_at"),
	quarry.GeneratedKeys(), quarry.GeneratedDefault("region"),
	quarry.Default("state", "active"), quarry.Unique("devices_serial_key", "tenant_id", "serial"),
)

// main, once the provider is open
devices, err := device.Devices.Bind(provider,
	quarry.WithKeyGenerator(keys),                  // the application's KeyGenerator
	quarry.WithDefaultFunc("region", regionOf),     // func(ctx) (any, error)
	quarry.WithClock(clock.Now),
)
```

### Who writes a field

A field is written one way, named by one word of its `quarry` tag, and the schema document lists the verbs that take it from a client in the field's `writable` ([schema document](http-errors.md#schema-routes)):

| Tag word | Written by | `writable` |
|---|---|---|
| `patch` | A client's create, replace and update (`ParseMergePatch`, `ParsePatch`) | `["create", "replace", "update"]` |
| `create` | A client's create alone: the value a row is created with, never changed by a request after | `["create"]` |
| `server` | The server alone (`ParseServerMergePatch`, `ServerMergePatchMap`), never a request | none |
| none | No write: the database's, or quarry's (below) | none |

Two writability words on one field fail schema generation.

Quarry writes some columns itself, and `Define` refuses a writability word on any of them, naming the column and what writes it: a key column (its key source, below), the tenant column (`Scope.Tenant`), the soft-delete column (`Delete` and `Restore`, [deletes](writes.md#deletes)) and the lifecycle columns. A patch path `CustomizeSchemas` adds over one of them is refused the same way.

### Required fields

A field's `required` tag lists the writes that must give it a value, from `create`, `replace` and `patch`, as a [document member's](#document-member-rules) does:

```go
type Ticket struct {
	ID     string  `json:"id"     db:"id"`
	Title  string  `json:"title"  db:"title"  quarry:"patch" required:"create,replace"` // named by every create and replace body
	Kind   string  `json:"kind"   db:"kind"   quarry:"create" required:"create"`        // named by every create body
	Ref    *string `json:"ref"    db:"ref"    quarry:"patch" required:"patch"`          // never cleared by a patch
	Note   *string `json:"note"   db:"note"   quarry:"patch"`
}
```

- `create`: a create body, a batch's row, `ServerCreateMap` and an upsert's body must name the member, or are refused with E2090 naming it. A `null` names it, and writes NULL to a nullable field.
- `replace`: a replace body must name it (E2090). A replace body must also name a member it could not reset, required or not: one a response carries that holds no NULL, or allows no `remove`, and declares no default on replace.
- `patch`: a patch never needs to name it, but may neither remove it nor set it to `null`, by any spelling: a JSON Patch `remove`, a `replace` or an `add` of `null`, a `move` from it, a merge's `null`, and `ServerMergePatchMap`'s nil. Each is E2064, the field's operations offering no such clear on a patch. A create and a replace may still leave it out or write it `null`.

`ServerCreate` and `ServerReplace` take a Go value, which carries every member, so a required member's zero value is written. A field names only the writes whose bodies carry it: every one for a `patch` field and `create` for a `create` field; a write that does not write the field, a `server` or a read-only one, fails schema generation naming it. So does a write the field's operations cannot write whole, a field required on `create` or `replace` whose `patch_ops` allow no `replace`. The schema document's `create` and `replace` sections mark each member they require `required`, and its `patch` section marks a path required on patch `required`, leaving `remove` out of a column's `allowed_ops`, so a client that offers only the operations a path takes offers no clear of it; a relation's `remove` names memberships to end, and stays.

### Tenancy

A resource declares whose rows it holds, and so what a scope's tenant (`Scope.Tenant`) does to them. The schema document names the declaration as `tenancy` (`quarry.Tenancy`):

| Declaration | `tenancy` | A scope naming a tenant | A scope naming none |
|---|---|---|---|
| `quarry.TenantColumn(c)` | `tenant` (`quarry.TenancyTenant`) | Reaches the tenant's rows alone, and a create stamps the tenant | `ErrTenantRequired`, unless `Scope.Governance` (a list's) replaces the floor |
| `quarry.Global()` | `global` (`quarry.TenancyGlobal`) | Reaches every row; the tenant binds where the resource's relations reach tenant columns ([Tenant key](relations.md#tenant-key)) | Reaches every row |
| neither | `none` (`quarry.TenancyNone`) | `quarry.ErrTenantUnbound`, unless `Scope.Governance` (a list's) holds the rows | Reaches every row |

`ErrTenantUnbound` refuses every verb and builder before any statement is built: a resource that leaves out `TenantColumn` would otherwise drop the tenant and reach every tenant's rows. It is the server's mistake, coded 500 E2122 with the catalog message alone ([HTTP and errors](http-errors.md#error-codes)). A single-tenant application passes no tenant and declares neither; a shared table in a multi-tenant one, such as a catalog every tenant reads, declares `Global()`, and its relations to tenant-scoped resources are held to the request's tenant. `Define` refuses `Global()` with `TenantColumn`.

```go
products := quarry.MustDefine[Product]("products", quarry.Global())
stock := quarry.MustDefine[Stock]("stock", quarry.TenantColumn("tenant_id"))
model := quarry.MustModel(quarry.Related(products, "stock", quarry.HasMany(stock, "product_id", quarry.Indexed())))
// Under Scope{Tenant: "a"}, products lists every product, and {"stock":{"$some":{…}}} reads tenant a's stock alone.
```

A multi-tenant application makes the declaration mandatory by opening its provider with `RequireTenancy()` (`quarrysql`, `quarrypgx` and `quarrycrdb` each have it). `Definition.Bind`, `Model.Bind` and `New` then refuse a resource that declares neither, with `quarry.ErrTenancyUndeclared` naming its table, so a resource that leaves out `TenantColumn` fails startup rather than its first scoped request. Without the option a resource may declare neither, as a single-tenant application's do, and a scope naming a tenant on one still meets `ErrTenantUnbound`. The option is the code's, not a `Config` key: whether the application holds several tenants' rows is the application's to declare, not a deployment's to turn off.

```go
p, err := quarrypgx.Open(ctx, cfg, quarrypgx.RequireTenancy())
// quarry.New[Note](p, "notes") is refused: quarry: notes: declares neither TenantColumn nor Global, and the provider requires tenancy.
```

### Keys of created rows

One option says where a created row's key comes from, served as the document's `key_source`:

| Option | `key_source` | The create body |
|---|---|---|
| `quarry.ClientKeys()` (the default) | `client` (`quarry.KeySourceClient`) | Carries every key column but the tenant column, which the scope fills, each a required member: `writable` `["create"]` |
| `quarry.GeneratedKeys()` | `generated` (`quarry.KeySourceGenerated`) | Names no key column; quarry asks the `quarry.KeyGenerator` `Bind` is given (`WithKeyGenerator(g)`) for each row's `quarry.Key`, `g.NewKey(ctx)`, in key order without the tenant column. The application implements it with the clock and entropy it injects, such as a UUIDv7 from an injected clock, so tests get deterministic keys; quarry ships none. `Bind` refuses the definition without a generator, and a nil one |
| `quarry.ClientOrGeneratedKeys()` | `client_or_generated` (`quarry.KeySourceClientOrGenerated`) | Carries every key column but the tenant column, or none of them: each an optional member, `writable` `["create"]`, and a body naming part of the key is E2090. A key the body names is the row's, as under `ClientKeys`; a row whose body names none takes the generator's, as under `GeneratedKeys`, so `Bind` needs one (`WithKeyGenerator(g)`). One batch may mix both ([a key the client names or the server makes](writes.md#a-key-the-client-names-or-the-server-makes)) |
| `quarry.DatabaseKeys()` | `database` (`quarry.KeySourceDatabase`) | Names no key column; the key columns' database defaults (an identity column, `gen_random_uuid()`, SQLite's `INTEGER PRIMARY KEY`) fill the key, read back with the row. The catalog check refuses a key column but the tenant's that the database does not fill, as it refuses a `DatabaseDefault` column (below) |

### Lifecycle columns

Quarry writes the lifecycle columns a resource declares, and no request or write option does:

| Option | Field type | Create | Update |
|---|---|---|---|
| `quarry.CreatedAt(column)` | timestamp | The resource clock's time | Never changed |
| `quarry.UpdatedAt(column)` | timestamp | The resource clock's time | Stamped on every row an update, batch row, replace, soft delete or restore writes, its columns or its memberships ([membership writes](patches.md#membership-writes)), at the later of the resource clock's time, read once for the whole write, and one step past the stamp the row holds ([update stamps](#update-stamps)); a call's `Stamp` or `StampSQL` of the column stamps that call's rows instead (`StampSQL("updated_at", "now()")`: the database's clock) |
| `quarry.VersionColumn(column)` | integer, never NULL | 1 | One more on every row an update, batch row or replace writes, its columns or its memberships ([membership writes](patches.md#membership-writes)); once for a write that does both ([version columns](writes.md#version-columns)) |

A timestamp field is a `time.Time`, or a pointer to or nullable wrapper of one; a version field is an integer type that holds no NULL (`int64`, not `*int64`). The resource clock is `Bind`'s `quarry.WithClock(fn)`, `time.Now().UTC` by default, so each binding of a definition can have its own. An update batch writes them as an update does, and a row a `SkipUnchanged` update leaves unchanged keeps its stamp, which says it did not change. `Define` refuses a lifecycle column that is not a column of T, that is the key, tenant, soft-delete or a computed column, that two lifecycle options name, whose field has the wrong type, or whose field a writability word writes. A call's `Stamp`, `StampSQL` or `Increment` of a lifecycle column other than `UpdatedAt`'s stamp, or of the soft-delete column, is refused before anything runs, as one of the key or tenant is ([resource updates](patches.md#resource-updates)): `quarry: gadgets: increment: writes the UpdatedAt column "updated_at", which quarry writes`. A counter column the application keeps without `VersionColumn` is an ordinary column: it moves only when a call increments it (`quarry.Increment("hits")`).

#### Update stamps

A row's `UpdatedAt` stamp strictly increases with each write of it, whatever order the writers read their clocks in, so a validator built from it (an ETag over the key and the stamp, `If-Unmodified-Since`) never repeats for two states of the row, and a reader that syncs by `updated_at > last seen` never loses a write stamped below its cursor. Each write of a row stamps `max(now, stored + step)`, `now` for a row that holds no stamp:

- `now` is the resource clock's reading (`quarry.WithClock`), bound as a parameter, so one injected clock still stamps and filters and tests stay deterministic. The order comes from the stored stamp under the row's lock, not from whose clock is read.
- `step` is a microsecond on every provider, so the four store the same rows, and the column's resolution where it is coarser: the catalog check (`Provider.Check`, or a resource's first request) reads a `TIMESTAMPTZ(3)` column's, through any domain over it, and that column steps by a millisecond, since the database rounds a microsecond step back to the stamp the row holds. A statement built before the check has read the catalog steps by a microsecond.
- Each database evaluates it on the row the write holds: PostgreSQL and CockroachDB as `GREATEST($n, "updated_at" + INTERVAL '1 microseconds')`, which an `UPDATE` that waited for the row's lock evaluates on the version it then locks; SQLite through `quarry_stamp($n, "updated_at", 1)`, which `quarrysql` registers, under its write lock. `Resource.BuildUpdate`'s statement shows the expression.
- A batch steps each row from its own stored stamp. A create stamps the clock's reading; it has no stored stamp.
- A write that moves a row's memberships and none of its columns stamps it by the same expression, in the update's `touch` statement ([membership writes](patches.md#membership-writes)); one that moves none leaves the stamp.
- The row a write returns carries the stamp written, as `RETURNING` reads it back.
- A call's `Stamp` or `StampSQL` of the column replaces the rule for its call, an earlier stamp than the stored one included, for an import that keeps its source's stamps.

With the clock frozen at `t`, a create stamps `t` and three updates `t+1µs`, `t+2µs` and `t+3µs`; with the clock behind the stored stamp, the next write stamps the stored stamp plus a microsecond; with the clock ahead, the clock's reading. A stored stamp the SQLite provider cannot read as RFC 3339 text, such as a row another program wrote as `2026-12-01 12:00:00`, fails the write (`quarry_stamp: stored stamp: invalid timestamp, expected RFC 3339`) rather than stamp it out of order.

### Role columns

A definition and every resource bound from it name the column each scoping and lifecycle role is declared on, as its option named it, and `""` for a role the declaration leaves out; a declared column is a SQL identifier, never empty. A layer built on a resource, such as one that derives an ETag from the update stamp, reads a row's version, or decides whether deleted rows exist, reads them there rather than being configured with them again, so the two cannot disagree:

| Option | `Definition[T]` and `Resource[T]` method |
|---|---|
| `quarry.TenantColumn(column)` | `Definition.TenantColumnName` |
| `quarry.DeletedColumn(column)` | `Definition.DeletedColumnName` |
| `quarry.CreatedAt(column)` | `Definition.CreatedAtColumnName` |
| `quarry.UpdatedAt(column)` | `Definition.UpdatedAtColumnName` |
| `quarry.VersionColumn(column)` | `Definition.VersionColumnName` |

Each returns a string `Define` fixed and allocates nothing, so a request path may call it freely. The table is `Definition.Table`, and a resource's key columns are `Resource.PrimaryKeyColumns`, a copy.

```go
updated := devices.UpdatedAtColumnName() // "updated_at"
version := devices.VersionColumnName()   // "": Devices declares no VersionColumn
```

### Defaults

A default fills a member a create body leaves out, and a replace resets an absent optional member to it:

| Option | Value | In the schema document |
|---|---|---|
| `quarry.Default(column, value, opts...)` | `value`, held when `Define` runs to what a server's create of the column takes: type, `enum`, bounds and document schema. A create and a replace's reset write it whole, so a default given as a map is stored as the document's type writes it | The member's `default`, in the `create` and `replace` sections of the writes it applies on |
| `quarry.GeneratedDefault(column, opts...)` | `fn(ctx)` of the `quarry.DefaultFunc` `Bind` is given (`WithDefaultFunc(column, fn)`), for each row a create fills or a replace resets, such as a value derived from the request's context, the write's instant (`quarry.WriteTime`) or a dependency; checked when the write runs | No `default` |
| `quarry.DatabaseDefault(column)` | The database's default on create, read back with the row | No member: the resource never writes the column |

`quarry.DefaultOn(ops...)` scopes a `Default` or a `GeneratedDefault` to the writes it lists, as a document member's `default_on` tag scopes its default: `core.WriteCreate` fills the column where a create leaves its member out (a create body, a batch's row, `ServerCreateMap` and an upsert's insert), and `core.WriteReplace` resets the column to it where a replace body leaves its member out. Without `DefaultOn` a default applies on both. A replace that leaves out a member whose default applies on create alone resets it to NULL, or, where its field holds no NULL, refuses it (E2090) and its section marks it `required`:

```go
quarry.Default("status", "open", quarry.DefaultOn(core.WriteCreate)) // a replace restates it
quarry.GeneratedDefault("batch", quarry.DefaultOn(core.WriteReplace))  // a create leaves it NULL
```

A patch writes no row whole, so it leaves no column out for a default to fill: a patch that clears a defaulted column stores NULL, and `Define` refuses `core.WritePatch`. It refuses too a `DefaultOn` that lists no write, and a second one on a default.

For a column declared `core.SQLJSON` or `core.SQLJSONB`, `Define` checks a constant default with the same member spelling rules as the row scanner. For example, a `map[int]string` accepts `{"1":"one"}` and refuses `{"01":"one"}`. The schema publishes the literal document, so its keys must already be canonical.

`quarry.WriteTime(ctx)` is the instant the write `ctx` belongs to read the resource clock at, and true; false for a context no write gave, such as a `DefaultFunc` an application calls itself. A write reads the clock once and gives every `DefaultFunc` and `KeyGenerator` call it makes that instant, unrounded: a create's rows, a batch's every row and an upsert's inserted rows are stamped `CreatedAt` and `UpdatedAt` with it (unless the call stamps `UpdatedAt` itself), and a replace stamps `UpdatedAt` with it, or a step past the row's stamp where that is later ([update stamps](#update-stamps)). A default that stamps "now" reads it rather than a clock of its own, so a created row's `submitted_at` and `created_at` agree on every provider, at whatever precision the columns store:

```go
submitted := func(ctx context.Context) (any, error) {
	at, ok := quarry.WriteTime(ctx)
	if !ok {
		return nil, errors.New("submitted_at: no write's instant in the context")
	}
	return at, nil
}
samples, err := quarry.MustDefine[Sample]("samples", quarry.CreatedAt("created_at"), quarry.GeneratedDefault("submitted_at")).
	Bind(provider, quarry.WithClock(clock.Now), quarry.WithDefaultFunc("submitted_at", submitted))
```

`Default` and `GeneratedDefault` take a field a writability word writes that is not required on a write the default applies on: a field `required:"create"` takes a default on replace alone (`DefaultOn(core.WriteReplace)`), and its create bodies always name it. `DatabaseDefault` takes a column the resource never writes: a field with no writability word that is not the key (see `DatabaseKeys`), tenant, soft-delete, a lifecycle or a computed column. A database default on a column the resource writes is never consulted, since quarry always sends that column, so every provider stores the same row. A column has one default; a second is refused, naming both options.

The column of a `DatabaseDefault` needs a default in the schema: `Provider.Check`, or the resource's first request, refuses one the database does not fill, with a `*quarry.DeclarationError` naming the table and the column ([the catalog check](operations.md#the-catalog-check)), since an insert would store NULL in it or fail on its `NOT NULL`. A default of the column or of a domain it is, an identity and a generated column count, on every provider:

```
quarry: drafts: declares DatabaseDefault("state"), which table drafts does not hold: column state has no default, identity or generation expression
```

Add the column's `DEFAULT` in a migration.

### Unique constraints

`quarry.Unique(name, columns...)` declares a unique constraint the table holds, which the application's migrations create: quarry creates no constraint. Name it as the migration names its index, since a write that violates it is named by the declaration, and the catalog check holds the two to agreement. `Define` refuses a name that is no SQL identifier or that two declarations share, a declaration of no column, a column named twice, a column that is not one of T's or is computed (`ReadExpr`), a column of no scalar value (an array, a document), whose values the providers compare differently, the key's columns, which the key holds unique already, and two declarations of the same columns in any order.

An index the migrations put over a document or array column refuses what its database finds equal, as one over an interval does, and the databases differ on two kinds of value:

- **A document**: declare the column `jsonb`, which PostgreSQL and CockroachDB compare by value, as SQLite compares the [one text quarry stores](../quarrysql/README.md#stored-documents-and-arrays) ([`UniqueDocuments_RefuseEqualValues`](../internal/corpus/document_unique.go)). PostgreSQL puts no unique index over `json`. Both compare a `text` column by its text, and one document has several there: a value written whole is stored as `encoding/json` writes it (`{"a":2,"b":1}`), what a merge or member write leaves as `jsonb` writes it (`{"a": 2, "b": 1}`), and either keeps a number's scale (`1.0` beside `1`). A `UNIQUE` `text` column can therefore hold one document twice.
- **An interval**, alone or in an array: `P1M` and `P30D` are equal to every filter ([interval equality](#interval-equality)) and to PostgreSQL's unique index, which refuses the second. SQLite's and CockroachDB's indexes compare the units stored, and take both ([`UniqueIntervals_CompareAsStored`](../internal/corpus/document_unique.go)).

`quarry.LiveUnique(name, columns...)` declares a unique constraint that holds among the live rows alone, the usual shape on a soft-deleting table: a deleted row's values are free for another row to take. The table holds it as a unique index partial on the deleted column being NULL, such as `CREATE UNIQUE INDEX devices_serial_key ON devices (tenant_id, serial) WHERE deleted_at IS NULL`.

`Define` refuses it on a resource without a `DeletedColumn`, whose every row is live, and refuses what it refuses of `Unique`. A create or an update may take a deleted row's values, a delete frees a row's, and a restore of a row whose values a live row took since fails with `quarry.ErrConflict` naming the constraint, on every provider. An upsert on it (`OnConflict`) conflicts with live rows alone, so `Revive`, which no deleted row could need, is refused (`ErrUnsupported`); the providers name the index's predicate in the `ON CONFLICT` target, which PostgreSQL and SQLite need to infer a partial index. A foreign key cannot reference a partial index, so no relation's `References` names one. The schema document marks it `"live": true` among `unique`.

The catalog check takes a `LiveUnique` only where a unique index of its name and columns is partial on exactly the deleted column being NULL, as the database renders the predicate or, on SQLite, as the migration wrote it: bare or quoted, in parentheses or not, `IS NULL` or SQLite's `ISNULL`. It refuses one whose index holds over every row, or is partial on another column, and a plain `Unique` whose index is partial, saying which option the index needs; a partial index of any other predicate holds no constraint.

A write that a unique constraint or the key refuses fails with `quarry.ErrConflict`, and nothing is written. `errors.As` finds a `*quarry.ConstraintError` under the `*quarry.StatementError` that names the stage:

- `Constraint` and `Columns` are the declared constraint's on every provider, found by the database's name for the index it violated or, where the database reports columns and no name (SQLite), by its columns;
- `Key` is set, with the key's columns and no name, for the key; a PostgreSQL or CockroachDB provider opened with `SkipCatalogCheck` cannot tell the key, and names the database's constraint instead;
- `Index` is the row of the write's batch that violated it where the provider can tell (a SQL statement of one row), and `-1` otherwise;
- `Err` is the driver's error.

```go
_, err := gadgets.Update(ctx, patch, quarry.ByID("g2"), scope)
conflict, ok := errors.AsType[*quarry.ConstraintError](err)
if ok && errors.Is(err, quarry.ErrConflict) {
	// conflict.Constraint == "gadgets_sku_key", conflict.Columns == []string{"sku"}
}
```

A foreign key or a check constraint the database enforces is a `*ConstraintError` too, of kind `ConstraintReference` or `ConstraintCheck`, naming what the database reports ([references](writes.md#references)), and is no `ErrConflict`; so is a unique index no declaration names, named as the database names it.

A constraint is checked row by row as each row is written, as SQLite, PostgreSQL and CockroachDB check one that is not deferred: an update that moves a unique value to a row another target holds until its own turn is refused, so a shift of every row's rank by one fails at its first row.

`Provider.Check`, or the resource's first request, refuses a declaration no unique index of the table holds, with a `*quarry.DeclarationError` ([the catalog check](operations.md#the-catalog-check)), so a migration and a declaration that disagree fail startup.

A declared constraint is a create's conflict target (`quarry.OnConflict`, [resolving conflicts](writes.md#resolving-conflicts)), and the schema document lists each as `unique`, by name with the fields that hold its values, so a client names one that exists. On a tenant-scoped resource only a constraint that holds the tenant column can be one (E2103).

### Write limits

`quarry.Limits` bound a multi-row write: a create batch, an update by a filter or by keys, and an update batch. `MaxRows` is the most rows it reaches: an update batch of more rows, a key target naming more keys, or a filter matching more rows fails with `quarry.ErrTooManyRows` and writes nothing, and a create batch of more rows is E2096, which matches `ErrTooManyRows` ([creates](writes.md#creates)). A filter's reads stop one row past the bound (`LIMIT MaxRows+1`), so the refusal costs at most that many rows. `MaxParameters` is the most parameters one statement of a create or an update batch binds, which chunks it. `MaxPairs` is the most junction rows one write's relation membership changes name: a create batch's relation members, counted over its rows and relations, and an update's rows times the keys its patch's relation operations name, summed over the operations. A create batch or a key target past it is E2098, matching `ErrTooManyRows`, with the pairs it names (`details.count`), the limit (`details.limit`), the relation whose changes take the running sum past it, in the patch's or the body's order (`details.field`), and, for a create, the row whose members pass it (`index`), before any statement runs. A filter target holds at most `MaxPairs` over its patch's keys rows, a tighter bound than `MaxRows` when it is fewer (`UpdatePlan.MaxRows`): its reads stop a row past it and a filter that matches more is E2098 before anything is written. A patch whose keys alone pass `MaxPairs` is refused for any target. A replace's removal of the members it leaves out is not counted: the pairs stored bound it, not the request. The default, `quarry.DefaultMaxPairs` (10,000), is ten owners at `patch.DefaultMaxRelationValues` (1,000) keys each, or every row of a `DefaultMaxRows` batch at 20, where the two factors alone would admit 500,000 junction rows per operation. `quarry.WriteLimits(l)` sets the resource's limits; a call's `quarry.WithLimits(l)` overrides them limit by limit, and a limit neither sets takes its default: `quarry.DefaultMaxRows` (500) rows, `quarry.DefaultMaxPairs` (10,000) pairs, and the dialect's parameter budget (SQLite `999`, PostgreSQL and CockroachDB `65535`). A negative limit is refused, by `Define` or by the call. The schema document states the resource's `MaxRows` as `write.max_rows` and its `MaxPairs` as `write.max_pairs`, which a client holds a batch to before it sends.

### Served operations

`quarry.Operations(ops...)` names the verbs the resource serves a client, served as the document's `operations` for clients and admin interfaces to offer. Without the option a resource serves every verb it can, `list`, `facets`, `get` and, unless it is declared `UnverifiedKey`, `create`, `replace`, `update`, `delete` and, on a resource with a `DeletedColumn`, `restore`, in that order; the document lists the named ones in that order whatever order they were named in. `quarry.Operations()` names none: a resource registered for its schema document alone, such as a relation's target that no route serves, offers no verb, its document has no `operations`, and `exchange.Routes` refuses it. `Define` refuses a verb the resource does not serve, `restore` without a `DeletedColumn` and a write of a resource declared [`UnverifiedKey`](#a-key-the-schema-holds-unique) among them, and one named twice. The server's own code is not held to it, but for a write under `UnverifiedKey`.

## Parser and generator options

`Option`s build a `*ParserConfig` (start from `DefaultConfig()`); `quarry.New` accepts them through `quarry.ParserOptions`.

The limits follow one rule, which filters and patches read alike through `(*ParserConfig).Effective`: zero selects the default for `MaxDepth`, `MaxCost`, `MaxConditions`, `MaxArraySize`, `MaxDocumentDepth` and `MaxPatternLength`, so a hand-built `&core.ParserConfig{MaxDepth: 10}` keeps the other defaults and no value forbids nesting altogether (the smallest depth is 1); zero or less is unlimited for `MaxInputSize` and `MaxPatchCopyBytes`; zero derives `MaxListBodySize`. A negative `MaxDepth`, `MaxCost`, `MaxConditions`, `MaxArraySize`, `MaxDocumentDepth`, `MaxPatternLength` or `MaxListBodySize`, a `MaxDocumentDepth` above 1,000, the deepest document SQLite's JSON functions read, and a `MaxPatternLength` above 12,500, the longest pattern SQLite matches, are refused by `(*ParserConfig).Validate`, which `New` calls, naming the option: `quarry: devices: parser options: WithMaxDepth(-1): a limit is never negative`. A parser built directly (`filter.NewFilterParser`, `patch.NewParser`) with a negative limit refuses every request it bounds.

<!-- BEGIN rendered parser-options: edit the code, then go test -tags=unit -run TestDocTables -update -->

| Option | Type | Default | Description |
|---|---|---|---|
| `WithMaxDepth(n)` | int | `5` | Filter boolean nesting, JSON filter document nesting, patch JSON Pointer segments and merge patch nesting, one bound for both. `0` is the default; negative is refused; the smallest depth is `1` |
| `WithMaxCost(n)` | int | `50` | `0` is the default; negative is refused. Estimated filter cost: about 1 per indexed condition, 10 per unindexed one, more for documents, relations, unanchored patterns and `$or`; a `$in` / `$nin` set costs one condition whatever its size |
| `WithMaxInputSize(n)` | int | `65536` | Filter / patch body bytes; `0` or less is unlimited, for filters and patches alike. A filter is bounded by it in a query string and in a POST list body alike. A request body is bounded however the parsers are: unlimited, a patch body read from a request is held to 1 MiB (`(*ParserConfig).PatchBodyLimit`), as a list body is (`ListBodyLimit`) |
| `WithMaxListBodySize(n)` | int | `0`: derived, `MaxInputSize` + `16384` (`81920` at the default input size), or `1048576` when `MaxInputSize` is unlimited | Bytes of a QUERY or POST list body ([`Resource.ParseListBody`](http-errors.md#the-same-request-as-a-post-body)); a body over it is E2063, read no further. `0` derives it; negative is refused. A list body is always bounded, since nothing in front of a handler bounds a body as header limits bound a URL. The derived headroom holds the members beside the filter: a cursor (at most 4096 bytes), sort, search, name lists and the JSON around them. Set it explicitly to at least `MaxInputSize` plus that room, or a filter a GET carries is refused in a body. `(*ParserConfig).ListBodyLimit` returns the effective bound |
| `WithMaxConditions(n)` | int | `20` | Filter leaf conditions. `0` is the default; negative is refused |
| `WithMaxArraySize(n)` | int | `100` | `$in` / `$nin` members, array `$contains` elements, values in a JSON filter document. `0` is the default; negative is refused. A set or an array `$contains` list binds as one parameter whatever its size, so this alone bounds it; raise it with `WithMaxInputSize` for endpoints filtering by large sets |
| `WithMaxDocumentDepth(n)` | int | `64` | How deeply, arrays and objects alike, the document a written value leaves at its field may nest: a create or replace body's member, a merge patch member, and a JSON Patch `add`, `replace`, `test` or `array_append` value, counted from the field (a value at `/attrs/a/b` starts two levels down, an appended element one); deeper is E2074 naming the path. `0` is the default; negative or above `1000` is refused: SQLite's JSON functions read no document nested more than 1,000 levels, and a stored one would fail every statement reading the column through them. PostgreSQL's and CockroachDB's jsonb set no fixed depth |
| `WithMaxPatternLength(n)` | int | `1024` | Characters in a `$like` or `$ilike` pattern (an escape's backslash counts), a string's `$contains` substring (E2073 naming the field) and a search term (E2073 naming the search parameter), from a JSON filter, flat parameters or a list body alike. `0` is the default; negative or above `12500` is refused: SQLite matches no LIKE or GLOB pattern longer than 50,000 bytes, and renders a character in at most 4 (a GLOB escape writes `*`, `?` and `[` in 3, lower-casing lengthens `Ⱥ` from 2 to 3). PostgreSQL and CockroachDB set no pattern length; the bound also keeps their per-row `ILIKE` folding of a search term short. A policy's own operands are the server's and are not bounded |
| `WithMaxPatchCopyBytes(n)` | int64 | `1048576` | Bytes a patch's `copy` operations may add during typed apply; `0` or less is unlimited |
| `WithJSONDecoder(d)` | `JSONDecoder` | `StdlibJSON`, which nil selects too | The JSON implementation that decodes request documents: filters, patches, and list, create and replace bodies. They are JSON text whatever the request's encoding (a binding carries another to it, [`quarryhttp.WithCodec`](../quarryhttp/README.md#encodings)). `Define` refuses one [`CheckJSONDecoder`](#another-json-library) does. What quarry writes and reads back itself does not go through it: typed patch application, a row's state, a stored JSON column and a cursor |
| `WithGeneratorOptions(o...)` | `...GeneratorOption` | none | Schema generation options a `Resource` generates its schemas with; each use adds to the earlier ones, a later option overriding one it conflicts with |

<!-- END rendered parser-options -->

`GeneratorOption`s configure a `SchemaGenerator` (`NewSchemaGenerator`, `quarry.NewSchemaRegistry`, or `WithGeneratorOptions`):

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithSQLTableName(name)` | string | `PluralSnake(type name)` | Table name for the type |
| `WithTableConvention(fn)` | `TableConvention` | `PluralSnake` | Table naming. `PluralSnake` and `PluralCamel` pluralize by the regular English rules (`Analysis` → `analyses`, `Quiz` → `quizzes`, `userIDs` → `user_ids`); name the table of an irregular noun (`Person`, `Leaf`, `Child`) with `WithSQLTableName` |
| `WithColumnConvention(fn)` | `NamingConvention` | `SnakeCase` | Column naming when a field has no column tag |
| `WithColumnMapper(m)` | `SQLColumnMapper` | none | Maps a field's column to the SQL expression that reads it. `MapColumn(table, column, type)` gets the column the `db` tag or the column convention names (the one patch writes), the same in every view of the field; the mapper's SQL is trusted and emitted as written, so it quotes any name a statement must quote (a reserved word, a mixed-case column) |
| `WithColumnTypes(types)` | `map[string]SQLType` | none | Copied physical column declarations; authoritative JSON/native-array profile for filter, patch, sort and search schemas |
| `WithFieldNameTag(tag)` | string | `"json"` | Tag holding external field names |
| `WithColumnTag(tag)` | string | `"db"` | Tag holding column names |
| `WithSortMaxFields(n)` | int | `3` | Sort fields a request may name |
| `WithSearchParam(p)` | string | `"search"` | Query parameter a search schema advertises (`search.param` in the schema document), which a resource's `ParseList` reads beside `search`; the list body member stays `search`. `New` refuses a `p` that is another list parameter, an `AcceptParams` name or a flat filter on a field ([search parameter](http-errors.md#search-parameter)) |
| `WithForeignTagKeys(keys...)` | `...string` | none | Tag keys another library reads, left alone though one is a character from a key quarry reads; calls accumulate |
| `GeneratorOptions.DefaultFilterOps` | `map[FieldType][]string` | filter package defaults | Default operators per type; each must apply to the type (`filter.OperatorsFor`) |
| `GeneratorOptions.DefaultPatchOps` | `map[FieldType][]string` | patch package defaults | Default patch operations per type |

A patch schema carries the two limits a patch is held to beside the parser's. Set them on a resource's schemas in `quarry.CustomizeSchemas` (`s.Patch`, `s.ServerPatch`), or on a schema built with `patch.NewPatchSchema` before it serves requests:

| Field | Type | Default | Description |
|--------|------|---------|-------------|
| `PatchSchema.MaxOperations` | int | `patch.DefaultMaxOperations` (`50`) | Operations in one patch, a merge patch's members and merged objects counted (E2066); `0` is unlimited. A create or a replace body is not counted |
| `PatchSchema.MaxRelationValues` | int | `patch.DefaultMaxRelationValues` (`1000`) | Keys one operation on a relation path names, repeats counted once (E2119, `Details` `count` and `limit`); `0` is unlimited. Served in the schema document as `max_relation_values` |

Table names and columns must be SQL identifiers (`[A-Za-z_][A-Za-z0-9_]*`); `TableName`, `ColumnName` and `MappedExpr` return an error otherwise, so a bad tag fails at schema generation. `MappedExpr` leaves the column unchecked when a `ColumnMapper` renders it. A resource's column must not begin with `quarry__`, in any case, which `New` refuses ([reserved column names](providers.md#reserved-column-names)). A table may take any name, one a statement gives its own rows among them ([table names](providers.md#table-names)).

Every statement quotes the tables and columns it names (`"user"."order"`) and qualifies each column it reads by its table — an `UPDATE`'s targets, and the stored values its `SET` and change predicate read, are its one table's columns — so a reserved word (`user`, `order`, `group`) or a mixed-case column reads as a name. A quoted name is case-sensitive: on PostgreSQL the `db` tag and the table name must be spelt as the catalog holds them — lower case for a column created unquoted, as written for one created quoted (`createdAt`). SQLite compares names without regard to case. Qualifying matters on SQLite, which reads an unqualified quoted name that matches no column as a string literal: a misspelt column is an error at execution, never a constant.

`WithFieldNameTag` changes schema field names, and typed patch application reads and writes each top-level field under that name. The option does not teach `encoding/json` a different struct-tag convention: a row is still encoded under its `json` names, and so are the members of a struct inside a JSON column.

## Value model

Request documents (JSON filters, JSON Patch and merge patch bodies) decode with `core.StdlibJSON`: the standard library's JSON on `encoding/json/v2` with encoding/json's data model, refusing a member named twice, invalid UTF-8 and data after the document (E2086), and keeping every number's literal (`json.Number`).

### Another JSON library

`core.WithJSONDecoder(d)` has a resource read requests with another JSON library. `Decode(data, v)` must read what `StdlibJSON` reads, because a decoder that is looser selects other rows than the client named: one that rounds `9007199254740993` filters on the record beside it. `Define` runs `core.CheckJSONDecoder(d)` and refuses, naming each breach and the document that showed it, a decoder that

- accepts a member named twice, at any depth;
- changes a number: in an `any` it is a `json.Number` of its text;
- stores another integer than the one sent, as 1 for `1.5` or a wrapped value for one out of the type's range;
- accepts invalid UTF-8, or an escape that is half a surrogate pair;
- accepts text after the value;
- reads another document than the one sent into an `any` or a `json.RawMessage`, or refuses one nested the 1,000 levels a column may store;
- reads a document nested more than 10,000 levels, where `encoding/json` stops. A decoder with no limit recurses as deeply as a request asks it to, and a Go process whose stack overflows ends, with no panic to recover.

`encoding/json` as it decodes by default breaks three of these, and so does a library that copies it, so one needs its strict options set. The [example server's tests](../examples/server/json_library_integration_test.go) hold `github.com/goccy/go-json` v0.12.0 to both settings: its `encoding/json` counterpart is refused, and its `encoding/json/v2` counterpart passes under the options written there. A program that reads requests with a decoder of its own can run `CheckJSONDecoder` as it starts. The answers are written by the binding's encoder, a setting of its own ([`quarryhttp.WithJSONEncoder`](../quarryhttp/README.md#another-json-encoder)).

| Function | Canonical result |
|---|---|
| `NormalizeInt(v, kind)` | `int64` in the signed kind's range (`reflect.Invalid`: the int64 range); `json.Number`, every Go integer kind, and integral floats within ±2^53 accepted; an unsigned kind is an error |
| `NormalizeUint(v, kind)` | `uint64` in the unsigned kind's range (`reflect.Invalid`: the uint64 range), negatives refused; otherwise as `NormalizeInt` |
| `NormalizeFloat(v, kind)` | Finite `float64`; float32 values are range-checked and rounded to the Go destination precision before binding |
| `NormalizeScalar(type, kind, v)` | Per `FieldType`: exact numbers, canonical decimal text, canonical lowercase UUID string, RFC 3339 UTC timestamp of fixed width (UTC years 0001 to 9999), string, bool, and the canonical text of a date, time, interval, inet, cidr or macaddr (a date from a `time.Time` at midnight, a time of day from a `time.Time`'s wall clock, as drivers scan and pgx binds them). A value of a named type reads as its kind's value: a named string (`type Stamp string`) as the string it holds for every type a string spells, timestamps and dates included, as a driver binds it. A float is finite: a request value holding NaN or an infinity is an error |
| `NormalizeStored(type, kind, v)` | A value a column holds, normalized as `NormalizeScalar` normalizes a request value, except that a float column's NaN and infinities are kept as `float64`, and a decimal column's as the text PostgreSQL's `numeric` writes (`NaN`, `Infinity`, `-Infinity`; `core.NonFinite`), since a table written outside quarry may hold them, and a bool column's integer 0 or 1 is `false` or `true`, as SQLite stores a boolean. A cursor's values are validated through it |
| `StoredScalar(type, kind, v)` | A row's value for a column, as a driver scans it or a row field holds it, in its canonical form and `false` for NULL: read through `StoredValue`, a number given as text read as that number, then `NormalizeStored`. `filter.ColumnValue` (the rows `filter.Evaluate` reads) and `filter.KeyValueOrder` (the values a cursor is minted from, through `StoredScalarOf`, which reads what `StoredScalar` reads) read rows through it, so a DATE that pgx scans into a `time.Time` mints the date a cursor for the key holds |
| `StoredValue(v)` / `Deref(v)` | The value the database holds for a Go value, and whether it is NULL: pointers and interfaces followed (`Deref`, which does only that, and refuses more than 32 in a chain, so a `*any` holding itself is an error rather than a loop, wherever a value is read), then a `driver.Valuer` read, again while its value is one, a pointer-receiver Valuer included. A value of a type quarry types by its Go type (`time.Time`, a UUID or decimal type, `Date`, `LocalTime`, `Interval`, `Inet`, `CIDR`, `MACAddr`) is kept as it is: its Valuer writes the canonical text `NormalizeScalar` gives it. Cursors, facets, membership lookups and relation keys read stored values through it, so a scanned `*any`, an `sql.NullString` or a UUID reads alike in each |
| `NormalizeJSON(v)` | A generic document (`map[string]any`, `[]any`, scalars) with `int64` / `uint64` / `float64` numbers; integers outside the supported range and decimal literals that change on float64 decimal round-trip are rejected |
| `CompareNumbers(a, b)` | Comparison by value without allocating: an integer exactly however it is written (`9007199254740993`, `"9007199254740993.0"`, `"9.007199254740993e15"`), against a float as the float's exact value; a fractional literal, or an integer literal beyond 64 bits, as its nearest float64. `IsNumber(v)` is true for the same types: `json.Number` and every Go integer or float kind, named types included |
| `DecimalText(v)` | A decimal's canonical text: plain notation, no exponent, no leading or trailing zeros, `"0"` for either zero; from a JSON number, a numeric string, a Go number, a `core.Decimal` or a decimal text marshaler; at most `MaxDecimalDigits` (1000) digits |
| `CompareDecimals(a, b)` | Exact decimal order of any two values `DecimalText` accepts |
| `ParsePointer` / `FormatPointer` / `EscapePointerToken` | RFC 6901 paths (`~0`, `~1` escapes) |
| `TypeOf(t)` | `TypeInfo{Type, Elem, NumberKind, SQLType}` — Go-only classification of a column's type; `SQLType` is empty, slices of scalars are arrays, maps/`any`/`json.RawMessage` and other slices are JSON, a nullable wrapper (`NullWrapperOf`) is its value's type, other structs are objects |
| `MemberTypeOf(t)` | `TypeOf`'s classification of a document's member or element: a nullable wrapper is the object encoding/json writes |
| `IsKeyType(t)` | Whether a `FieldType` is a scalar and so may be a key: anything but a document, array, geometry or opaque value. Key columns, relation correlation columns and target keys, and membership fields must be one. A tenant column is narrower: a string, UUID or integer, the types `Scope.Tenant`'s text names one value of |
| `NormalizeKey(types, key)` | A key with each value read as the database holds it (`StoredValue`) and normalized as its column's type (`NormalizeScalar`): the one key rule. A key of another length is an error naming both lengths; a value its column cannot hold, NULL, or a column of no scalar type is a `*KeyValueError` naming the value's position |
| `CompareCanonical(t, a, b)` | Two values of a column of type `t` in the order the SQL dialects give the column, each read as the database holds it (`StoredValue`): NULL after every value and equal to NULL; numbers and decimals by exact value, a float column's NaN after `Infinity` and equal to NaN, as PostgreSQL orders float8, a decimal column's `-Infinity`, `Infinity` and `NaN` texts alike, as it orders numeric, and a float32 column's finite values at float32 precision, as `real` holds them (`0.1` and `float32(0.1)` are equal there, and a value beyond float32's range is an error); strings by code point; UUIDs, timestamps, dates and times by canonical text; intervals by value, as PostgreSQL compares them, a month as 30 days and a day as 24 hours (`IntervalKey`: `P1M`, `P30D` and `PT720H` are equal; [interval equality](#interval-equality)); inet and cidr values in PostgreSQL's network order, by `NetworkKey` ([network keys](#network-keys)); false before true; an object (a scalar codec) by the scalar it reduces to. A value the type cannot hold, a float's NaN outside a float column, and a type with no order (a document, array, geometry or opaque value) are errors, never ordered by another reading. `filter.Evaluate`, key order and patch policies order and equate values through it, and keysets (`filter.KeyValueOrder`) order keys as it does |
| `CompareCanonicalTexts(t, a, b)` | Two canonical texts of values of type `t` in `CompareCanonical`'s order: a number's (a decimal's text, PostgreSQL's NaN and infinities among them) by value, any other type's by code point, which its canonical text orders as. A terms facet's ties (`filter.FacetBuckets`) order by it |
| `NonFinite(t, v)` | A stored value of a column of type `t` that is NaN or an infinity: a float's, or a decimal's as the text `numeric` writes. No request value, canonical text or facet key is one |
| `IsNaN(t, v)` | A stored value of a column of type `t` that is NaN: a float's, or a decimal's `NaN` text |
| `KeyTextOf(types, key)` / `CanonicalText(t, v)` | A key's, or one value's, canonical text, each value normalized as its column's type: equal for two keys a database holds exactly when it holds them equal (`"1.50"` and `1.5`, one instant in two zones, `-0` and `0`, a UUID in any spelling), and the text includes, facets (`filter.FacetKeys`) and typed lookups name the value by, which the statements write too. A timestamp written to PostgreSQL is held at the microsecond (`filter.Dialect.StoredKeyValue`), so two texts a fraction of one apart name one value there ([Timestamps](#timestamps)). NULL, NaN, the infinities and a document are errors. `NormalizedKeyText(types, key)` is the same text of a key `NormalizeKey` already gave, read without normalizing it again |
| `SchemaGenerator.FieldType(field)` | Go classification combined with declared physical `SQLType`; JSON scalar/slice fields become documents, typed objects retain members, and native arrays remain arrays |

### Numbers in a stored document

A row's JSON document decodes as `encoding/json` decodes it into the field's type, but for a number an `any` receives: at any depth of a `map[string]any`, a `[]any`, an `any`, or a struct's member of one of these, it is a `json.Number` of the stored digits, not a `float64`, which would round `9007199254740993` and `0.1234567890123456789`. So a document read and written back is the document that was stored, a [sort](queries.md#json-paths) by a member resumes where its page ended, and a row patched in Go (`ApplyValidatedPatch`) holds the digits the update stores. It holds for every row quarry reads: `Get`, `List` and its projections, the rows a write answers with, `Resource.Query` and `RowScanner`. The [Go client](../client/README.md#numbers-in-an-answer) decodes its answers the same way.

A `json.Number` is a string type: `n.Int64()` and `n.Float64()` read its number, `n.String()` its digits, and `encoding/json` writes it as a number. A member the application computes with is better declared, in a struct field of the type it has:

```go
type Reading struct {
	ID    string         `json:"id" db:"id" quarry:"pk"`
	Attrs map[string]any `json:"attrs" db:"attrs"`
}

celsius, ok := reading.Attrs["celsius"].(json.Number)
if !ok {
	return errors.New("the reading has no temperature")
}
degrees, err := celsius.Float64()
```

Every database keeps the number's value, and its own spelling of it: `1.50` and `1e2` read as `1.50` and `100` from PostgreSQL's `jsonb`, as `1.50` and `1E+2` from CockroachDB, and as `1.5` and `100` from SQLite, which holds [one text per value](../quarrysql/README.md#stored-documents-and-arrays). PostgreSQL's `json` keeps the text that was stored. `Int64` refuses a spelling with a point or an exponent, whole number or not; `Float64` reads every one. A document used as a filter's operand is refused (422 E2073) when it holds an integer beyond `int64` or a decimal of more digits than a `float64` keeps, since the databases would compare it differently. A type that decodes itself (`UnmarshalJSON`) reads its numbers as it chooses. An answer is in JSON where the encoding a client asked for holds no such number ([encodings](../quarryhttp/README.md#encodings)).

### Documents in json and text columns

A document field's column is `jsonb`, but PostgreSQL and CockroachDB hold it as well in a `json` column or in one of text (`text`, `varchar`, `char` or `citext`), directly or through a domain. `storage:"json"` and `storage:"text"` ([struct tags](#struct-tags)) tell its filters so; a read and a write learn the type from the database. On a struct, map or list type that writes itself (`driver.Valuer`) the tag also declares the column JSON, so it holds the value's JSON rather than what `Value` writes ([types that write themselves](#types-that-write-themselves)).

- **Read.** A map, a slice, a struct or a pointer to one decodes from the column's text as it does from `jsonb`. Text that is no JSON is the read's error, naming the column. The driver itself scans the text into a `json.RawMessage` or another slice of bytes, an `any`, an `sql.Scanner` and a type with pgx's `ScanText` or `ScanBytes`. A `quarry.RowScanner` over an application's own rows decodes a text column only when `quarry.ScanJSON` names it. A slice of scalars, such as `[]string`, is a native array, so a `text` column that holds one as JSON declares it: `quarry.ColumnType("tags", core.SQLJSON)`.
- **A value written whole.** A create, an upsert and an update store the same text in a column of text: a document's JSON text, so a string keeps its quotes (`"q"`), and exactly the text a struct, map or list type that is a `driver.Valuer` writes, JSON or not, `null` included, unless its storage tag or `ColumnType` declares the column JSON. A document that is the JSON null and whose type is no `driver.Valuer` is SQL NULL on a create there, unless `ColumnType` declares the column JSON.
- **A merge or a member write.** The column stores the text `jsonb` gives the document it makes (`{"a": 2, "b": 1}`), so it can differ from the text of the same document written whole. An update and a batch store a merge's document alike; a batch refuses a member write ([update batches](operations.md#varied-native-update-batches)).

Whole values and merges are written as the column's type only once the catalog check has read it ([the catalog check](operations.md#the-catalog-check)), as it has before any request runs. SQL compiled before it, or for a `filter.PostgresDialect` given no catalog (`WithCatalog`), takes every document column for `jsonb`: a `SET` clause still writes one of `json` or text, but a batch that merges into it fails (`42804` or `42846`), and an insert stores a JSON string without its quotes and a JSON null as SQL NULL.

## Schema discovery

`quarry.NewSchemaRegistry` holds the schemas discovery serves, one entry per name. Register each `Resource` with `quarry.RegisterResource(registry, resource)`: its filter schema (relations included), patch, sort and search schemas, under its table; `quarry.RegisterResources` registers every resource a model bound. A name is registered once: a second registration under it, such as a second resource over the same table, is `quarry.ErrRegistered` and leaves the first in place, and a `WithPaths` view is not registered. `SchemaFor(name)` returns an independent snapshot of discovery metadata; `FilterSchema`, `PatchSchema`, `SortSchema` and `SearchSchema` return copies of one name's schemas; `ResourceNames` lists registrations. The registry does not execute queries or install your resource handlers.

Each `create`, `replace` and `patch` section describes a typed document's members by what a whole write of its own write does with them (`client.ValueSchema.Members`): every member that holds a rule on the write, or holds members that do, at any depth, through a list's `element` and a map's `values`. Each lists its value's type and constraints (`enum_values`, the bounds), and what the write does with it left out, or sent as a `null` its type holds none of: `required` where the write refuses it, by its `required` tag, by a type that writes no zero value (`core.Date`), by a struct held by value whose own members would be required, or by a zero value its constraints refuse (`min:"1"` on an `int`); and `default` where the write gives it more than its zero value, as its type writes it: its `default` tag's value on the write, or the object its own members' rules fill. In `patch` they are the rules of an object a patch writes whole: a merge into a column that holds no document, and a JSON Patch `add` or `replace` of an object or an element. A member that holds no rule is not listed. A type that holds itself is described to its first recurrence.

```json
"create": {"fields": {"profile": {"data_type": "object", "nullable": true, "members": {
  "name":   {"data_type": "string", "required": true},
  "status": {"data_type": "string", "default": "draft"},
  "home":   {"data_type": "object", "default": {"city": "", "zip": "00000"},
             "members": {"zip": {"data_type": "string", "default": "00000"}}}
}}}}
```

Every document carries a `revision`: the first 128 bits of the SHA-256 of its JSON with the revision empty, in hex. A document's `resource` and `revision` are its identity, the key a client caches it by; the same schemas give the same revision on every replica that runs the same code, and any change to what the document says changes it.

The registry builds, hashes and encodes each document once, on its first request: nothing changes a resource's schemas once it is bound. `EncodedSchemaForContext(ctx, name)` returns that encoding, a read-only `EncodedSchema` with its `Revision`, its `ETag` (the revision quoted) and its JSON (`Len`, `WriteTo`); it is what the schema routes write, so a discovery request costs the view function and one write. `SchemaFor` and `SchemaForContext` build a document of the caller's own on each call and take its revision from the cache. The cache holds one document per resource or view the application holds, so its size is bounded by them, never by requests.

A resource whose grammar differs per request, such as a tenant's declared custom fields ([per-request paths](queries.md#json-paths)), is registered with `quarry.RegisterResourceViews(registry, resource, view)`, where `view func(context.Context) (*Resource[T], error)` returns the view a request sees: the resource itself, or one of its `WithPaths` views. `SchemaForContext(ctx, name)` is the document a request with `ctx` sees, the one the schema routes serve; `SchemaFor(name)` stays the resource's own. Serve the resource's routes with the same function (`exchange.WithViews`), so each request is parsed and run with the view its schema document describes, and discovery and parsing name the same fields:

```go
func tenantView(ctx context.Context) (*quarry.Resource[Item], error) {
	paths, err := tenantFields(ctx) // the tenant's PathDecls, from the application's store
	if err != nil {
		return nil, err
	}
	return items.WithPaths(paths...)
}

err := quarry.RegisterResourceViews(registry, items, tenantView)
// …
schemas, err := exchange.SchemaRoutes(registry)
// …
routes, err := exchange.Routes(items, scopeOf, exchange.WithViews(tenantView))
// …
err = binding.Mount(mux, "/api", schemas)     // GET /api/schemas/items: the tenant's document
// …
err = binding.Mount(mux, "/api/items", routes) // each request parsed and run with the tenant's view
```

The function runs on every discovery request and every request of the resource's routes, concurrently, so it must be safe for concurrent use. A view's document is cached with the view value: a function that builds a view on every request, as above, builds, hashes and encodes its document on every request, as it parses. One that holds a view per set of declarations, built again only when the declarations change, serves its cached document. A view of the same paths has the same revision for every tenant that declares them. Its error fails the request: a `*core.Error` is answered as it is (an unknown tenant as 404/E2078, say); any other is 500/E2121 from a schema route ([HTTP and errors](http-errors.md#schema-routes)) and left to the application by the resource's routes, as a scope function's error is. A resource the function returns that is neither the registered one nor a view of it (`Resource.IsViewOf`) is an error too. `HasViews(name)` reports a resource registered with views; the schema routes keep every answer for one out of shared caches (`Cache-Control: private, no-cache`, [HTTP and errors](http-errors.md#schema-routes)). See [HTTP and errors](http-errors.md) for routing and [TypeScript integration](integrations.md#typescript-client) for consuming the schema.

## Request-specific options

Parser limits, the JSON decoder, the clock and schema-generation options are `core.Option` / `core.GeneratorOption` values, listed above; `New` passes its resolved parser config to every sub-parser. The root package adds the options of a patch or create body's parse:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `quarry.WithPatchConstraints(pc)` | `quarry.PatchOption` | none | Holds the operations to `patch.PatchPolicyConstraints` inside `ParsePatch`, `ParseMergePatch`, `MergePatchMap`, `ValidateOperations`, `ApplyPatch` and the create parsers ([policy](patches.md#policy)) |
| `quarry.WithPatchValidators(validators...)` | `quarry.PatchOption` | none | The request's `patch.PatchValidator`s, after the policy's: checks that close over who is asking. Repeated, they add up in order |
| `quarry.WithPatchFindings()` | `quarry.PatchOption` | off: a broken constraint refuses the body | Keeps the declared constraints a patch breaks, and the document members it could leave as their type never writes them, on it (`ParsedPatch.Findings`) for the update's `quarry.Judge` to decide; without one the write is `ErrUnjudged`. A create's and a replace's body are refused as ever ([findings](patches.md#keeping-broken-constraints)) |

Builder options (`filter.List*`, `filter.With*`, `patch.With*`) are in [queries](queries.md#configuration) and [patches](patches.md#configuration).

## Per-call filter cost

`Resource.ParseFilterWithCost(query, maxCost)` applies a positive server-selected budget to one filter parse. It preserves the Resource's schema, JSON decoder, clock and other limits without mutating shared configuration. Use `ParseFilter` and `ParseRequestFilter` for untrusted requests under the configured request budget; never accept a larger cost limit from request input. Stored filters can use a separately approved server-policy budget.

## Civil dates

Use `core.Date` (or `*core.Date` for a nullable column) for SQL DATE values. It is a calendar value with exactly `YYYY-MM-DD` text, JSON, filter and cursor representations. It supports equality and ordering without converting the date to an instant. TIMESTAMPTZ fields continue to use `time.Time` and RFC3339 timestamps ([timestamps](#timestamps)).

```go
type Task struct {
    ID string `json:"id" db:"id" quarry:"filter,sort"`
    DueOn *core.Date `json:"due_on" db:"due_on" quarry:"filter,patch,sort"`
    DueAt *time.Time `json:"due_at" db:"due_at" quarry:"filter,patch,sort"`
}
```

`core.ParseDate("2028-02-29")` validates a value. Invalid calendar dates, timestamp strings, relative-time tokens and null for a non-nullable date are refused. A nullable patch can explicitly clear a date; omission leaves it untouched. `Date.Scan` and `Date.Value` provide native database/sql and pgx interoperability; native DATE values retain their calendar components in every session timezone. The zero Date is invalid. `Date.Time()` is an explicit conversion for an internal API that requires UTC-midnight `time.Time`; it does not change the public date representation.

`core.Date` infers the SQL DATE read rule; an explicit `ColumnType("day", core.SQLDate)` requires the same scalar. SQLite reads and compares calendar components of both canonical dates and legacy midnight-timestamp storage without rewriting rows or applying offsets. Its date expressions may require expression indexes for large date-range workloads. Request values and JSON responses remain date-only.

## Timestamps

A `time.Time` field (`*time.Time` for a nullable column) holds an instant. Its canonical text is `core.FormatTimestamp`: RFC 3339 in UTC with exactly nine fractional digits (`2026-01-02T01:04:05.500000000Z`, `core.TimestampLayout`). Filter values normalize to it, whatever offset a request writes (`2026-01-02T03:04:05.5+02:00` is the same instant), and cursors, patch values, update stamps and facet keys carry it. A request writes a timestamp in RFC 3339's form exactly: two-digit fields, a fraction of at most nine digits after a dot, and `Z` or an offset within ±23:59; and its instant falls in the UTC years 0001 to 9999, which keeps the canonical text's width fixed. Anything else, a `time.Time` outside those years included, is E2073 in a filter and E2077 in a patch. A row's timestamp reads back in UTC on every provider: the row contract (`quarry.RowScanner`) converts the `time.Time` a driver hands over, which pgx reads from a `TIMESTAMPTZ` in the process's local zone, and parses the text SQLite holds, so an answer's `created_at` is the same text whatever time zone the server runs in.

- **PostgreSQL**: declare the column `TIMESTAMPTZ`, which compares instants. A terms facet keys it as its canonical text through `to_char(… AT TIME ZONE 'UTC', …)`, so the keys do not depend on the session's `DateStyle` or `TimeZone`. PostgreSQL holds microseconds, rounding a finer value it is given half to even (`filter.Dialect.StoredKeyValue` gives a value as it holds it), so a key's last three fractional digits are zero, and an infinite timestamp has no bucket. A `timestamp` column without a time zone holds no instant: its facet keys would follow the session's `TimeZone`.
- **SQLite** has no timestamp type, so a timestamp column holds the canonical text. The zone is UTC and the width fixed, so text order is time order: ranges, sorts, keyset seeks and facets on the column agree with PostgreSQL for values at whole microseconds, and filters and sorts compare the column itself, with no expression to index. Declare it `DATETIME` or `TIMESTAMP` to scan it into a `time.Time`: modernc.org/sqlite parses the canonical text in a column of either type, and returns a `TEXT` column's as a string. `SQLiteDialect.MarshalValue` writes that text from a `time.Time`, a pointer to one, a `sql.NullTime` or any `driver.Valuer` that writes one, or RFC 3339 text, and each element of a list of timestamps (`[]time.Time`, stored as JSON text) the same way; filters, cursors, patches and stamps bind it. Rows the application writes itself must hold it too: bind `core.FormatTimestamp(t)`, or `MarshalValue`'s result. modernc.org/sqlite stores a `time.Time` bound directly as `t.String()` in the value's own offset, which neither compares nor facets as an instant.

Go compares timestamps at the nanosecond (`core.CompareCanonical`, `core.CanonicalText`, `filter.Evaluate`, a patch's `AllowedValues`), as SQLite holds a timestamp column and either database a document's member. A PostgreSQL `TIMESTAMPTZ` column holds a value rounded to the microsecond, so a value finer than that is where the two differ: there a filter's `{"at": {"$eq": "2026-01-02T03:04:05.0000004Z"}}` selects the row holding `…05.000000Z`, which `Evaluate` finds unequal. A patch's `DeniedValues` refuses a timestamp in the same microsecond as a listed one (`core.MicrosecondTimestamp`), since the column would hold the write as the denied value. An update batch holds its keys as PostgreSQL does (`Dialect.StoredKeyValue`), so the rows `Current` returns check against them. A value at a whole microsecond, `t.Truncate(time.Microsecond)`, is held as written, and every comparison agrees on it.

To migrate a SQLite database whose timestamps were written another way, rewrite each one as the canonical text of its instant. In Go: read it into a `time.Time` (modernc.org/sqlite parses its own text in a column declared `DATE`, `DATETIME` or `TIMESTAMP`) and write back `core.FormatTimestamp(t)`. Until a column is rewritten, rows written in different offsets compare, sort and facet by their text, not their instant.

## Time, interval and network values

Five value types give SQL types that Go would otherwise hold as a `string` one canonical text each, as `core.Date` does for DATE. Request values, patches, JSON, SQL parameters and cursors use the canonical text, so both backends hold the same text and a filter compares the same values on each. Use a pointer for a nullable column.

| SQL type | Go type | Canonical text | Input accepted | Default operators |
|---|---|---|---|---|
| `time` | `core.LocalTime` | `HH:MM:SS`, then `.` and 1–6 digits without trailing zeros (PostgreSQL's output); text order is time order | The same, with up to 9 fractional digits when those past the sixth are zeros. `24:00:00`, a leap second and an offset are refused | `$eq` `$ne` `$gt` `$gte` `$lt` `$lte`; sortable |
| `interval` | `core.Interval` (`Months`, `Days`, `Microseconds`, as PostgreSQL holds it) | ISO 8601, as PostgreSQL's `iso_8601` IntervalStyle writes it: `P1Y2M3DT4H5M6.5S`, `P1DT-1H`, `PT0S` | ISO 8601 designators `P[nY][nM][nW][nD][T[nH][nM][nS]]`, each field signed, a fraction on seconds only | `$eq` `$ne` `$in` `$nin` |
| `inet` | `core.Inet` (a `netip.Prefix`, host bits kept) | The address as `net/netip` writes it, with `/bits` only when shorter than the address | Any address or address/bits `netip` parses; a zone is refused | `$eq` `$ne` `$in` `$nin` |
| `cidr` | `core.CIDR` | `address/bits` | address/bits with no host bits set | `$eq` `$ne` `$in` `$nin` |
| `macaddr` | `core.MACAddr` | Six lowercase colon-separated octets | The six-octet forms `net.ParseMAC` reads | `$eq` `$ne` `$in` `$nin` |

```go
type Session struct {
    ID         string          `json:"id" db:"id" quarry:"filter,sort"`
    StartsAt   *core.LocalTime `json:"starts_at" db:"starts_at" quarry:"filter,patch,sort"`
    Idle       *core.Interval  `json:"idle" db:"idle" quarry:"filter,patch"`
    ClientIP   *core.Inet      `json:"client_ip" db:"client_ip" quarry:"filter,patch"`
    AllowedIPs []core.Inet     `json:"allowed_ips" db:"allowed_ips" quarry:"filter,patch"`
}
```

Equality and sets compare values: `192.168.0.5` and `192.168.0.5/24` are different inet values, as in PostgreSQL, and the canonical text of an inet, cidr, macaddr or time names its value one-to-one. An interval's does not: an interval filter compares by value, as PostgreSQL does, so `P30D` matches `P1M` ([interval equality](#interval-equality)). Text order is not the order of an interval or an address, so interval, inet, cidr and macaddr offer no range operator and cannot be sorted; a key of inet or cidr values pages in PostgreSQL's network order ([network keys](#network-keys)). An interval, inet or cidr field cannot be a facet: PostgreSQL's text of those values is not the canonical text, so the backends would key its buckets differently. A time or macaddr field can. A slice of a value type is a native array (`INET[]`); its element conditions take the element's operators.

Each type's `Scan` reads the text drivers return: PostgreSQL's output, pgx's text (`10:30:00.500000`, an inet host as `/32`, an interval as `14 mon 3 day 04:05:06.500000`), the server's default `postgres` IntervalStyle and `abbrev()`'s IPv4-compatible dotted form, and the canonical text SQLite holds. An `Interval` column reads as its ISO 8601 text on PostgreSQL under any IntervalStyle: it implies `ColumnType(column, core.SQLInterval)`. A column of a value type may declare only the storage that type reads through (`SQLInet` for an `Inet`, `SQLCIDR` for a `CIDR`, `SQLInterval` for an `Interval`, the array types for their slices) or a JSON type. An infinite PostgreSQL interval has no ISO 8601 form and is refused on read.

### Interval equality

An interval filter's `$eq`, `$ne`, `$in` and `$nin`, and an interval array's `$contains` and element conditions, compare by value on every provider, as PostgreSQL's own `=` does: by one total of microseconds that counts a month as 30 days and a day as 24 hours (`interval_cmp_value`). So `{"retention":"P30D"}` matches a row that stores `1 mon`, `30 days` or `720:00:00`, and `P1DT-1H` matches `PT23H`. A column still stores and reads back the fields it was written with: `P30D` reads back as `P30D` and `P1M` as `P1M`. A policy's allowed and denied values compare the same way, so denying `P1M` denies `P30D` and `PT720H` ([value constraints](patches.md#policy)); an update that skips unchanged rows compares what the row stores, so writing `P30D` over a stored `P1M` changes the row ([skipping unchanged rows](patches.md#skipping-unchanged-rows)). One encoding of the value, `core.IntervalKey` — 16 bytes, the whole days (months·30 + days + ⌊µs/86400e6⌋) as a big-endian int64 with its sign bit flipped, then the microseconds within the day — is the equality everywhere quarry holds it:

| Provider | An interval filter compares | Index that serves it |
|---|---|---|
| PostgreSQL | The column with its own `=`: `v = $1::interval`, `v = ANY($1::text[]::interval[])`, `tags @> $1::text[]::interval[]` | `INDEX (v)`; `GIN (tags)`; custom and generic plans alike |
| CockroachDB | The value as a `DECIMAL` of seconds, which is exact: `(v)::DECIMAL = $1::INTERVAL::DECIMAL`, `= ANY($1::STRING[]::INTERVAL[]::DECIMAL[])`, `(tags)::DECIMAL[] @> …` — CockroachDB's own interval `=` disagrees with PostgreSQL's on fields of mixed signs | `INDEX ((v::DECIMAL))`; `INVERTED INDEX ((tags::DECIMAL[]))` ([quarrycrdb](../quarrycrdb/README.md#intervals)) |
| SQLite | `parse_interval_key(v) = parse_interval_key(?)`, the value's `core.IntervalKey`, which [`quarrysql`](../quarrysql/README.md#functions) registers | `INDEX (parse_interval_key(v))`; an array is JSON text, which no index reads |

The key orders as the totals do, but no sort, range or key uses that order: an interval has no range operator, cannot be sorted, and is no key column ([keys](#keys)).

## Database enums

A string field whose column is a database enum declares it with `storage:"enum"`, and lists the type's labels in its `enum` tag in the order the type declares them. A relation whose one target key column is an enum declares it the same way on its field, and a relation a model declares takes it from the target definition's key:

```go
type Ticket struct {
    ID       int64    `json:"id"       db:"id"       quarry:"filter,sort"`
    Priority string   `json:"priority" db:"priority" quarry:"filter,sort,facet,patch" storage:"enum" enum:"low,medium,high,'it''s urgent'"`
    Levels   []string `json:"levels"   db:"-"        quarry:"filter,include,facet" relation:"ticket_levels,ticket_id,level" storage:"enum" enum:"low,medium,high,'it''s urgent'"`
}
```

```sql
-- PostgreSQL and CockroachDB
CREATE TYPE priority AS ENUM ('low', 'medium', 'high', 'it''s urgent');
-- SQLite: the label as text
CREATE TABLE tickets (id INTEGER PRIMARY KEY, priority TEXT CHECK (priority IN ('low', 'medium', 'high', 'it''s urgent')));
```

Values order by their label's position, not their text, on every provider: `low`, `medium`, `high`, `it's urgent`, where text order puts `high` first. That one order is a sort's and a keyset's, a key's pages and an update batch's lock order, an include's targets for each owner, and the order of a terms facet's buckets of one count.

| Provider | Column | Order |
|---|---|---|
| PostgreSQL | The enum type | The column's own (`ORDER BY priority`): an index on the column serves sorts and seeks, and a key's primary key index its pages, forwards and backwards (`TestKeyPlans_EnumKeysReadThePrimaryKey`) |
| CockroachDB | The enum type | The column's own |
| SQLite | `TEXT` holding the label | `CASE priority WHEN 'low' THEN 0 WHEN 'medium' THEN 1 … END`, the labels in the tag's order, which an index on that expression serves ([index design](operations.md#index-and-query-design)); a text that is no label orders as NULL, so a `CHECK` keeps it out |

Filters take equality, sets and the NULL tests of its labels (default `eq ne in nin`; `null` and `not_null` when declared in `filter_ops`). A value that is no label is E2087; a range or a pattern in `filter_ops` fails generation, as does `search` on the field, since text order and parts of a label mean nothing to the type. A key of the type takes `eq` and `in`, and an update by a key that is no label is `ErrKeyInvalid`. A patch writes a label, which the `enum` tag validates (E2077 otherwise); the database binds it as the enum.

The tag must list the type's labels in its order: PostgreSQL and CockroachDB order by the type, SQLite by the tag. On PostgreSQL and CockroachDB, `Provider.Check` and a resource's first request hold the resource to it ([the catalog check](operations.md#the-catalog-check)): a column whose type is an enum, or a domain over one, without `storage:"enum"`, a field declaring an enum of a column that is none, and labels that differ from the type's in members or order are each an `*EnumMismatchError`, the resource refused for the process's life; where the field declares no enum, the error gives the `enum` tag the type's labels make. A label added to the type goes into the tag, in its place, in the same release, and on SQLite the `CASE` index is recreated with it; the PostgreSQL and CockroachDB providers see it after a restart. Generation refuses `storage:"enum"` on a field that holds no string, on a relation whose target key is not one string column, and without labels or with a label listed twice; `quarry.ColumnType` declares no enum (`core.SQLEnum` is refused there) and no other type for such a column.

## Decimals

A decimal field holds an exact number: PostgreSQL `numeric`, SQLite `NUMERIC` or `REAL`. Its Go type is any named type whose value or pointer has the method set `Coefficient() *big.Int` and `Exponent() int32` (`core.Decimal`) — `github.com/shopspring/decimal`'s `Decimal` and `*Decimal` among them. The type is recognized by that shape, so quarry's core depends on no decimal library. A decimal library type with another method set declares its column `storage:"scalar:decimal"`; a document member declares itself in `paths` (`price:decimal`).

```go
type Invoice struct {
    ID    string           `json:"id"    db:"id"    quarry:"filter,sort"`
    Total decimal.Decimal  `json:"total" db:"total" quarry:"filter,patch,sort"`
    Tip   *decimal.Decimal `json:"tip"   db:"tip"   quarry:"filter,patch,sort"`
}
```

A request writes a decimal as a JSON number or as a string in the JSON number grammar (`"10.50"`, `"1.5e2"`; shopspring marshals a string). Hexadecimal, a leading `+` or `.`, a trailing `.`, leading zeros, NaN and infinities are refused: E2073 in a filter, E2077 in a patch. Every accepted value normalizes to one canonical text (`core.DecimalText`), so `"10.50"`, `10.5` and `"1.05e1"` are all `"10.5"`. A value with more than `core.MaxDecimalDigits` (1000, PostgreSQL's limit on a declared precision) digits in plain notation is refused, so a short exponent literal cannot expand into a million-digit bound value.

Filters take the numeric operators (default `eq ne gt gte lt lte in nin`; the NULL tests when declared in `filter_ops`). Comparison is exact and by value on every backend, never by text: SQL compares it as the dialect's exact decimal (`Dialect.DecimalValue` and `DecimalOrder` of a `filter.DecimalColumn`, `DecimalMember` or `DecimalParam` operand: `numeric` on PostgreSQL; on SQLite the functions [`quarrysql`](../quarrysql/README.md#functions) registers), a memory backend compares with `core.CompareDecimals`, and a keyset cursor carries the canonical text, so `9.5` sorts and seeks before `10.25`. A patch replaces a decimal with its canonical text, which the column parses; patch policy `Min`, `Max` and allowed and denied values compare a decimal path by value.

| Backend | Storage and precision |
|---|---|
| PostgreSQL | `numeric` holds every decimal exactly; a declared scale (`numeric(12,4)`) rounds what it stores, as PostgreSQL does. Facet terms count by `trim_scale(value)::text` (PostgreSQL 13+), so `2` and `2.00` share a bucket. From PostgreSQL 14 `numeric` also holds `NaN`, `Infinity` and `-Infinity`, which no request writes: they order, page and filter as `numeric` orders them, and no facet keys one ([non-finite numbers](queries.md#non-finite-numbers)) |
| SQLite | No decimal type, so quarry reads a decimal through two deterministic functions: `parse_decimal_key`, a BLOB that orders as the value and is equal exactly where values are, for equality, sets, ranges, sorts, keyset seeks and range facets, so one expression index serves every filter and sort ([index design](operations.md#index-and-query-design)); `parse_decimal`, its canonical text, for facet terms and the value a statement reads. Register them with [`quarrysql.Register`](../quarrysql/README.md#functions) before the database opens; a connection without them fails the statement (`no such function: parse_decimal`) rather than rounding. Declare a decimal column `TEXT` to hold every decimal exactly: quarry writes the canonical text, and reads a JSON number another writer stored (`10.50`, `1.05e1`) by value. A `NUMERIC` or `REAL` column converts text to REAL beyond 64-bit integers, keeping 15 significant digits: quarry compares exactly what it holds, which the column has already rounded. SQLite has no decimal NaN or infinity: `parse_decimal` reads that text, which only a table written outside quarry holds, as NULL, and a page ending on it seeks as a NULL boundary ([non-finite numbers](queries.md#non-finite-numbers)) |

A slice of decimals stays a `json` document: its elements' wire form is a string each, which no native array column holds as numbers. A decimal path member is a JSON number, or a JSON string in plain notation (`"9.50"`, not `"1e3"`) of at most 1000 characters; anything else is absent ([JSON paths](queries.md#json-paths)).
