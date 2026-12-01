# quarry/client

## Overview

The Go side of quarry's wire, for SDKs that call a quarry server. It builds requests in quarry's grammar: typed filters, sort orders, list parameters, a row's item path, merge-patch members and JSON Patch operations. It decodes the answers: a list's page with its page info, includes, expanded related rows and facets, a facets answer, a patch answer, a refused request's error with its code, and the schema document.

It is a module of its own, `github.com/ashtonian/pkg/quarry/client`, and requires nothing beyond the standard library: a program that imports it lists it alone in its module graph, and links no quarry server package and no `net/http`. It is held to the same filter and patch corpora as the TypeScript SDK, and to the exchanges quarry records from its handlers ([Testing](#testing)).

## Quick start

Requires Go 1.27 or later. Install with `go get github.com/ashtonian/pkg/quarry/client@latest`.

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ashtonian/pkg/quarry/client"
)

// Device is a row of the devices resource.
type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func main() {
	// The resource's catalog, usually generated from its schema document.
	devices := struct {
		Name     client.SortableText
		Enabled  client.Field[bool]
		LastSeen client.SortableTime
	}{client.NewSortableText("name"), client.NewField[bool]("enabled"), client.NewSortableTime("last_seen")}

	// GET /devices?…: the list request.
	q, err := client.ListParams{
		Filter:   client.And(devices.Name.Like("pump-%"), devices.Enabled.Eq(true), devices.LastSeen.Gte(client.Ago(24*time.Hour))),
		Sort:     client.Sort{devices.LastSeen.Desc(), devices.Name.Asc()},
		PageSize: 50,
	}.Values()
	if err != nil {
		panic(err)
	}
	fmt.Println(q.Get("filter"))
	fmt.Println(q.Get("sort"))

	// Its answer.
	var page client.Page[Device]
	answer := `{"items":[{"id":"d1","name":"pump-1"}],"page_info":{"has_next_page":true,"has_prev_page":false,"end_cursor":"c1"}}`
	err = json.Unmarshal([]byte(answer), &page)
	if err != nil {
		panic(err)
	}
	fmt.Println(page.Items[0].Name, page.PageInfo.HasNextPage, page.PageInfo.EndCursor)

	// A refused request's answer.
	err = client.DecodeError(http.StatusUnprocessableEntity, []byte(`{"code":"E2071","message":"field 'colour' is not filterable"}`))
	fmt.Println(errors.Is(err, client.CodeUnknownField))
	fmt.Println(err)
}
```

```text
{"$and":[{"name":{"$like":"pump-%"}},{"enabled":{"$eq":true}},{"last_seen":{"$gte":"now-1d"}}]}
-last_seen,name
pump-1 true c1
true
client: E2071 (HTTP 422): field 'colour' is not filterable
```

`example_test.go` runs this request, a merge patch, a JSON Patch document, a page walk and a decoded error with checked output.

## Field types

A catalog field's type follows the operators its value type can declare on the server, so a misspelt field or an operand of the wrong type does not compile. The server still refuses an operator a field does not allow (E2072).

| Type | Value | Filter methods |
|------|-------|----------------|
| `Field[V]` | key, enum, boolean | `Eq`, `Ne`, `In`, `Nin`, `Null`, `NotNull` |
| `Ordered[V]` | number, decimal (`Ordered[decimal.Decimal]`: any type that marshals its exact text) | `Field`'s, `Gt`, `Gte`, `Lt`, `Lte` |
| `Text` | string | `Ordered`'s, `Like`, `ILike`, `Contains` |
| `Time` (`Ordered[Moment]`) | timestamp | `Ordered`'s, with `At(t)`, `Now()`, `Ago(d)` or `FromNow(d)` operands |
| `Ordered[Quoted[T]]`, `Field[Quoted[T]]` | a bool, integer or float the server declares `json:",string"` (schema `"wire": "string"`) | as for `T`, with `Quote(v)` operands sent as JSON strings (`"9007199254740993"`) |
| `Document[V]` | JSON document | `Eq`, `Ne`, `Contains`, `HasKey`, `Null`, `NotNull` |
| `Array[E]`, `OrderedArray[E]`, `TextArray` | array of keys / numbers, decimals, timestamps / strings: a column or a declared document member | `Contains`, `Null`, `NotNull`, `Some`, `None` (a condition on one element); `Element()` is a `Field[E]`, `Ordered[E]` or `Text` whose comparisons, combined by `And`, `Or` and `Not`, build that condition; `Append(e)`, an `array_append` operation on an array column |
| `Elements[V]` | JSON array of objects | `Document`'s, `Some`, `None` (a filter over element members) |
| `Relation[K]` | has-many or many-to-many | `Field`'s on target keys, `Some`, `None` (a filter over the target); `Replace`, `Add`, `Remove` membership operations |
| `Reference[K]` | belongs-to | `Field`'s on the target key, `Is`, `IsNot` |
| `Geo` | geographic | `Near(point, meters)` (meters positive and finite), `Within(shape)`, `Intersects(shape)`, `Null`, `NotNull` |

`SortableField[V]`, `SortableOrdered[V]`, `SortableText` and `SortableTime` add `Asc` and `Desc`; a sort-only field is a `SortKey`.

The value types are the caller's: an operand is encoded with encoding/json and its own `MarshalJSON`, so a date, an interval, a MAC address or a UUID is whatever type marshals the text the server reads (a `string` will do), an address a `netip.Addr` and a network a `netip.Prefix`.

An element condition names no field: `tags.Some(client.Or(tag.Like("a%"), tag.Eq("b")))`, with `tag := tags.Element()`, encodes `{"tags":{"$some":{"$or":[{"$like":"a%"},{"$eq":"b"}]}}}`. The empty filter is any element: `tags.Some(client.Filter{})`.

A relative `Moment` is sent as the server's token (`now-1d`) and resolved by the server's clock, so the client's clock never skews it.

A `Quoted[T]` travels as encoding/json writes a `json:",string"` field: its JSON text inside a JSON string. Use it for operands, merge-patch members (`client.Nullable[client.Quoted[int64]]`) and JSON Patch values (`client.Replace("/id", client.Quote(int64(42)))`) of such a field, and to decode its responses, so a 64-bit integer stays exact end to end.

## Encoding

- **Filter** encodes every condition in operator form (`{"name":{"$eq":"a"}}`), so a document value whose members start with `$` is never read as operators. `And` and `Or` flatten nested groups, so a filter built up in a loop stays within the server's nesting depth. The zero `Filter` matches every row and encodes as `{}`.
- **ListParams** encodes the list parameters the server's `ParseList` reads (`filter`, `sort`, `cursor`, `page_size`, `include_total`, `include_deleted`, `search`, `facets`, `include`, `fields`, `expand`, and `fields[<relation>]` for each relation in `ExpandFields`) and leaves zero members out: `Values` as a query string, `Body` as the JSON document the server's `ParseListBody` reads from a POST to the collection's `/query`, for a request too large for a URL. `IncludeTotal` is a `Total`: `TotalExact` counts the matching rows, and `TotalEstimated` takes the server's estimate of a large population where it has one (PostgreSQL), which the page flags in `PageInfo.TotalCountEstimated`. `NoRows` asks for no rows, only the facets or the total, as `page_size=0`; beside a `PageSize` it is `ErrRowsAndNoRows`.
- **Nullable[T]** is a merge-patch (RFC 7396) member: with the `omitzero` tag option the zero value is absent, `Null[T]()` clears the field, `Set(v)` writes it. Tag every `Nullable` member `omitzero`: `omitempty` does not omit a struct, so an absent member under it (or under no option) would encode as `null` and clear its column; encoding one is `ErrAbsentMember` instead. `Set` of a nil slice or map writes the empty one, and `Set` of a nil pointer is `Null`, since that is what it encodes.
- **Operation** is a JSON Patch (RFC 6902) operation; a `[]Operation` is the document. `Append(path, element)` and `Array[E].Append(e)` write quarry's `array_append` extension, which appends one element to an array column atomically. `Pointer(tokens...)` escapes member names into a JSON Pointer.
- **GetParams** encodes a get's parameters, what the server's `ParseGet` reads: `include`, `fields`, `expand` and `fields[<relation>]`, each as `ListParams` encodes it, zero members left out.
- **ItemPath(key...)** is the path of one row below its collection's path, the item route the server registers: a segment per key value, in key order, each escaped on its own (`url.PathEscape`), so `ItemPath("w1", "a/b")` is `w1/a%2Fb`. A value is written as the server's `ParseKey` reads its column: a string as itself, an integer in decimal, a float as its JSON number, a bool as `true` or `false`, a `Quoted` value as its value, and a `MarshalText` value (a UUID, a decimal, a `time.Time`) as its text.

## Decoding

The answer types mirror the JSON the server writes, member for member, so each decodes the recorded answer and encodes back to it.

| Type | Answer | Members |
|------|--------|---------|
| `Page[T]` | a list (a GET of the collection, or a POST of its `/query`) | `Items` (never null), `PageInfo`, `Relations` (`_relations`: related keys by relation, then by the owner's key text), `Truncated` (`_truncated`: the owners whose related keys were cut at the server's cap), `Expanded` (`_expanded`: each expanded relation's rows by key text, as JSON; `ExpandedRows[U](page, relation)` decodes them), `Facets` |
| `PageInfo` | a page's position | `HasNextPage`, `HasPrevPage`, `StartCursor`, `EndCursor` (send one back as `ListParams.Cursor`), `TotalCount` (with `IncludeTotal`), `TotalCountEstimated` (a total the server estimated: `TotalEstimated` on PostgreSQL, at or above the resource's threshold) |
| `FacetsAnswer` | the facets of a list for no rows (`NoRows`, `page_size=0`) | `Facets`: a `[]FacetBucket` (`Key`, `Count`) by field |
| `Row[T]` | a get of one row | `Item` (the row's members), `Relations` (`_relations`: the related keys by relation), `Truncated` (`_truncated`: the relations whose keys were cut at the server's cap), `Expanded` (`_expanded`: each expanded relation's rows by key text; `ExpandedRowsOf[U](row.Expanded, relation)` decodes them), `ETag` (the answer's header, not its body) |
| `CreateAnswer[T]` | a create of one row or of a batch | `Created` (the rows as the create wrote them, in the request's order); `ETag` and `Location`, the answer's header fields of a one-row create |
| `PatchAnswer[T]` | a patch, replace or restore of one row or of a batch | `Updated` (the rows as the write left them), `Failed` (`[]Failure`: `ID`, `Code`, `Error` of each batch key that matched no row, E2101); `ETag`, the answer's header field of a one-row write |
| `DeleteAnswer[T]` | a delete of one row or of a batch | `Deleted` (the rows as they were before the delete), `Failed` (`[]Failure`) |
| `Error` | a refused request (`DecodeError`) | `Status`, `Code`, `Message`, `Path`, `Index` (a JSON Patch operation's position), `Details` |
| `Schema`, `SchemaList` | the schema routes | the document's `Revision` (its identity with `Resource`, and the schema route's `ETag`), `Key`, the writes it states (`Operations`, the verbs the server serves; `KeySource`, where a created row's key comes from), `Filter` (`FilterSchema`, `FilterFieldSchema` with each field's `Writable` verbs, `RelationSchema`, `GeoConfigSchema`), `Patch` (`PatchSchema`, `PatchPathSchema`, `ValueSchema`, `RelationKeySchema`), `Create` and `Replace` (`BodySchema`, `BodyFieldSchema`: a member's `ValueSchema`, `Required` and constant `Default`, the `Refused` members and `MaxRelationValues`; `ReplaceSchema`'s `Held` members), `Sort` (`SortSchema`, `SortFieldSchema`), `Search` (`SearchSchema`: the searched fields, the parameter and body member, and `Mode`, `substring` or `language` with its `Language`), `Mask` (`MaskSchema`: the names a field mask may name), `List` (`ListSchema`: the page sizes and `MaxExpandRows`) and `Write` (`WriteSchema`: `MaxRows`) sections |

`T` is the caller's row type: a narrower struct for a field mask (`ListParams.Fields`, `GetParams.Fields`), whose items hold the masked members only, or `json.RawMessage` to keep each item as sent. A `Row`'s object carries the row's members and its own (`_relations`, `_truncated`, `_expanded`) side by side; decoding splits them, so `Item` holds the row's members alone, in the order sent, and encoding writes them back after the item's. The `ETag` and `Location` members are `json:"-"`: the server sends them as header fields, which the body does not carry, and `quarryclient` fills them from the answer. An expansion (`ListParams.Expand`, a relation the schema field marks `Expandable`) returns the relation's rows one hop away beside the page: `Relations[relation][owner]` names an item's related keys, and `ExpandedRows[U](page, relation)[key]` is that row as `U`, the target's row type or a narrower one for the relation's mask (`ListParams.ExpandFields`). Each row comes once however many items name it. The server caps the rows per item (the relation's `ExpandLimit`, 20 by default; an item cut there is in `Truncated`) and per page (`MaxExpandRows`, 500 by default, shared among the expansions over the page size): a page too large to carry one row per item is E2067 on `page_size`. The schema document states both caps (`FilterFieldSchema.ExpandLimit`, `Schema.List`), and `Schema.ExpandPerItem(relation, params)` reads them as the server does: the most rows of `relation` each item of the page carries, or, before the request is sent, the server's refusal of `params.Expand` as an `*Error` without a `Status`, in the server's order: a name of no field (E2071) or of no expandable relation (E2083), then a page too large (E2067 on `page_size`). It counts neither `ExpandFields` nor `Include`: a mask of a relation not expanded and more than three relations included and expanded together are the server's to refuse, which it does before a page too large. A document whose `list` bounds no page, a page size or `max_expand_rows` that is not positive or a default page size past the maximum, is refused as it is decoded, and a `Schema` built by hand with one makes `ExpandPerItem` return an error. `Page`, `CreateAnswer`, `PatchAnswer`, `DeleteAnswer` and `FacetsAnswer` encode a nil `Items`, `Created`, `Updated`, `Deleted` or `Facets` as `[]` or `{}`, as the server does, so a test server built on them answers what a real one does.

`DecodeError(status, body)` reads any non-2xx answer: a body in quarry's shape (a JSON object whose `code` and `message` are strings) fills the `*Error`; anything else (a proxy's page, an empty body) leaves it the status alone, with no `Code`. `path`, `index` and `details` are read one by one: a member of another JSON type is left out, and the code and message are kept, as the TypeScript SDK reads the same body. Match it with `errors.As`, and its code with `errors.Is`: a `Code` is an `errors.Is` target. The `Code*` constants are the codes quarry answers ([error catalog](../docs/http-errors.md#error-codes)), named as quarry's core package names them; an application answers codes of its own beside them, which arrive as a `Code` with no constant. A batch's `Failure.Code` from quarry's routes is `CodeNotFound` (E2101).

Decoding a `Schema`, alone or in a `SchemaList`, refuses a document whose `version` is not `SchemaVersion` with a `*SchemaVersionError`: the server raises the version when a member is removed, renamed or redefined, so a client that reads another version would misread it.

`Schema.Revision` is a hash of the document's content, so a cache keys a document by `Resource` and `Revision`: two documents with both equal are one document. A server whose grammar differs per request (quarry's `RegisterResourceViews`, a tenant's declared fields) serves each request its view's document, with its own revision. `GET schemas/{resource}` sends the revision as the `ETag`; a request with `If-None-Match: "<revision>"` is answered 304 with no body while the document is unchanged, which a cache sends to revalidate the document it holds.

## Errors

The client refuses only what the grammar cannot express; the server judges everything else (an operator a field does not allow, a value out of bounds, a distance past the Earth's circumference). A filter is refused where it is built: it carries its error (`Filter.Err`) from then on, and encoding it, `ListParams.Values` or `ListParams.Body` returns it. Operands are encoded when their condition is built, by encoding/json with their own `MarshalJSON` and tag options, so a built filter's wire value is fixed: changing a document, a slice, a pointer's target, raw JSON or the state a marshaler reads changes neither `ListParams.Values` nor `Body` afterwards, in a filter alone or shared by several, and a number keeps the text it was encoded with. A patch `Operation` is held to the same rule: its value is encoded when the operation is built (`Add`, `Replace`, `Test`, `Append`, an `Array`'s or a `Relation`'s methods), it carries `ErrOperand` for a value encoding/json refuses (`Operation.Err`), and marshaling a document holding it returns that error.

| Sentinel or type | When |
|----------|------|
| `ErrEmptyOr` | `Or()` of no filters, which would match no row |
| `ErrNegatedEmpty` | `Not` of the empty filter, which would match no row |
| `ErrOperand` | An operand with no spelling in the grammar: a non-finite number (`NaN`, `±Inf`, also inside a `Quoted`, a `Point` or a document), a `Near` distance that is not positive, a value encoding/json cannot encode. It wraps the cause |
| `ErrSubSecond` | A relative `Moment` that is not a whole number of seconds; in a filter, wrapped by `ErrOperand` |
| `ErrElementCondition` | A comparison of an array's `Element()` outside that array's `Some` or `None` (carried when nested in another `Some`, `None`, `Is` or `IsNot`; returned when encoded at the top), or a field's condition inside them |
| `ErrAbsentMember` | An absent `Nullable` encoded: its struct member is not tagged `omitzero` |
| `ErrKeyValue` | A key `ItemPath` cannot write: no value, a value of a type with no text (a struct, nil), a pointer (nil or not, whatever it points to: pass the value), a non-finite float, or a value whose text is `""`, `.` or `..`, which URL parsing drops from a path. It wraps the cause |
| `*Error` | The server refused the request: its status and quarry's error body (`DecodeError`) |
| `*SchemaVersionError` | A schema document in a format version this client does not read |

## For generated SDKs

A generator emits, per resource, from its schema document (`Schema`):

- **A catalog** of fields, one per `filter.fields` entry: a `relation` is a `Relation` (`has_many`, `many_to_many`) or a `Reference` (`belongs_to`); a `data_type` of `geo` is a `Geo`, of `array` one of the array types by its `element`, of `json` or `object` a `Document`, or an `Elements` when the entry lists `elements`; otherwise `gt`…`lte` among its `operators` make it `Ordered`, `like` makes it `Text`, and the rest are a `Field`. `wire: "string"` wraps the value type in `Quoted`. A `sort.fields` entry makes the field its `Sortable` variant, or a `SortKey` when it sorts and does not filter.
- **The row type** the get, list and write answers decode into (`Row[Row]`, `Page[Row]`, `CreateAnswer[Row]`, `PatchAnswer[Row]`, `DeleteAnswer[Row]`), with `json:",string"` on the members the schema marks `wire: "string"`; a replace sends it whole.
- **A create struct** of the `create` section's members: a `required` member, and the key when `key_source` is `client`, as its value; every other one a `Nullable` tagged `omitzero`, so a member left out takes its `default`.
- **A merge-patch struct** of `Nullable` members tagged `omitzero`, one per `patch.paths` entry; `Relation[K].Add`, `Remove` and `Replace` for membership paths (`relation: true`), with `Quoted` keys where `key` or `wire` says `string`.
- **The key**: `ItemPath` takes a value per `key` column, in order.

The routes are those `quarry/exchange` builds ([routes](../exchange/README.md#routes)): send `ListParams.Values` on a GET of the collection's path, or `ListParams.Body` as a POST to the collection's `/query` when the URL would be too long; the facets as a list with `NoRows`; a one-row get (with `GetParams.Values`), replace, patch, delete or restore to the collection's path, a slash and `ItemPath`; a create to the collection's path. Decode a 2xx answer into its type and any other with `DecodeError`. [`quarry/client/quarryclient`](quarryclient/README.md) does all of that over an httpx client, so a generated SDK binds each resource to a `quarryclient.Client` instead of sending requests itself ([its generator notes](quarryclient/README.md#for-generated-sdks)). The generated code then re-declares no wire type and imports no quarry server package.

The module releases with quarry, at quarry's version, as `quarry/client/quarryclient` does: a client and the server it was generated against share a release. What holds them together across releases is the wire, which both sides' tests pin to the exchanges quarry records, and the schema document's `version`: regenerate when it changes.

## API reference

- `NewField[V]`, `NewOrdered[V]`, `NewText`, `NewTime`, `NewArray[E]`, `NewOrderedArray[E]`, `NewTextArray`, `NewDocument[V]`, `NewElements[V]`, `NewRelation[K]`, `NewReference[K]`, `NewGeo`, `NewSortKey`, `NewSortable*` — catalog fields by name
- `And`, `Or`, `Not` — combine filters; `Filter.IsZero`, `Filter.Err`, `Filter.MarshalJSON`
- `At`, `Now`, `Ago`, `FromNow` — timestamp operands
- `Point`, `Box`, `Polygon` — geographic operands
- `Order`, `Sort` — sort orders; `Sort.String` is the sort parameter
- `ListParams.Values` — a list request's query parameters; `ErrRowsAndNoRows`
- `ListParams.Body` — the same request as a POST body
- `GetParams.Values` — a get's query parameters
- `Nullable[T]`, `Null[T]`, `Set` — merge-patch members; `ErrAbsentMember`
- `Operation` (`Err`), `Add`, `Remove`, `Replace`, `Move`, `Copy`, `Test`, `Append`, `Pointer` — JSON Patch
- `ItemPath`, `ErrKeyValue` — the path of one row, a segment per key value
- `ErrEmptyOr`, `ErrNegatedEmpty`, `ErrElementCondition`, `ErrOperand`, `ErrSubSecond` — what the grammar cannot express
- `Page[T]`, `PageInfo`, `FacetBucket`, `FacetsAnswer`, `Row[T]`, `CreateAnswer[T]`, `PatchAnswer[T]`, `DeleteAnswer[T]`, `Failure` — the answers
- `ExpandedRows[U, T]`, `ExpandedRowsOf[U]` — an expanded relation's rows of a page or of a row, decoded by key text
- `Error`, `DecodeError`, `Code` and its `Code*` constants — a refused request
- `Schema`, `SchemaList`, `SchemaVersion`, `SchemaVersionError` and the section types — the schema document; `Schema.ExpandPerItem` — the rows an expansion carries per item, or the E2067 a page too large is refused with

## Configuration

| Setting | Type | Default | Description |
|---|---|---|---|
| None | — | — | No environment variables, global settings or runtime options. |

## External dependencies

None: the module requires nothing, and its tests use the standard library alone, since a test dependency would be listed in every consumer's module graph.

## Build, run and test

From this module directory:

```sh
GOWORK=off go test -tags=unit -race -count=1 ./...
GOWORK=off go vet -tags=unit ./...
GOWORK=off go mod tidy -diff
```

From the repository root, `make test-quarry-client` runs the tests in the workspace. `make quarry-client-release-check` installs a candidate module ZIP into a fresh consumer, runs its tests, checks that its module graph holds this module alone, that it links only the standard library and no `net/http`, and runs the quick start above.

## Testing

The module's tests read quarry's recorded wire and corpora from `../testdata`, beside it in the repository; a module ZIP does not carry them, so outside the repository those tests skip.

- `wire_test.go` replays `testdata/sdk_wire.json`, the exchanges quarry records from its handlers on every engine (regenerated from quarry with `go test -tags=integration -run 'TestCorpus/SDKWire' ./quarrysql -update`): every answer decodes into its type, refusing a member the type does not hold, and encodes back to the recorded JSON; every request the client builds (the list parameters and body, a keyset walk following the decoded cursors, the item paths and patch bodies, a list through a request's view) is the recorded one; a schema document's revision is its `ETag`, a view's document has its own, and the conditional GET by the revision is answered 304 with no body; and the list parameter names are the server's.
- `error_test.go` holds the `Code*` constants to the server's catalog (`testdata/error_codes.json`) and to quarry's core declarations, so a code the server adds fails until it is mirrored.
- `schema_test.go` round-trips every schema document quarry records: `testdata/schema_document.json` and the schemas the corpora are judged against; holds `ExpandPerItem` to the server's verdict on every case of `testdata/expand_conformance.json` (regenerated from quarry with `go test -tags=unit -run TestEmitExpandConformance -update ./`), which the TypeScript client reads too; and refuses list bounds no server sends, decoded or built by hand.
- `conformance_test.go` classifies every case of `testdata/filter_conformance.json` and `testdata/patch_conformance.json`: the client builds it, refuses it itself, or cannot express it because its types rule it out. A new corpus case fails until it is classified, and a classification that names no corpus case fails too. A merge patch the client builds equals the corpus input.
- `write_conformance_test.go` does the same for `testdata/create_conformance.json` and `testdata/replace_conformance.json` (regenerated from quarry with `go test -tags=unit -run TestEmitWriteConformance -update ./`): each create body a generated create struct encodes, and each replace of the row type whole, equals the corpus input, so the server's verdict on it is the corpus's; a body the types cannot say is classified so.
- `TestClientRequests` records what the client builds in `testdata/client_requests.json` and fails when it builds anything else. quarry's `conformance_test.go` reads that file as the server: each filter means what its corpus case means (verdict, code, AST and SQL), the list parameters and body are `ParseList`'s request, every `Operation` constructor's document parses and `BuildUpdate` compiles or answers its documented code, and the geo filters parse. Regenerate it after an intentional change to what the client sends: `go test -tags=unit -run TestClientRequests -update ./`.

quarry imports nothing of this module, and this module imports nothing of quarry: each side checks the other through those files, in the same commit.

## Operations

The module builds requests and decodes answers, and sends nothing ([`quarry/client/quarryclient`](quarryclient/README.md) sends them): the caller's `http.Client` carries the timeouts, retries and connection limits, so give it a `Timeout` or each request a context deadline. A request the server refuses answers its E-code ([error catalog](../docs/http-errors.md#error-codes)); `DecodeError` reads it. When the client and a server disagree:

- A request the server refuses that it should take: compare the request the client built with `testdata/sdk_wire.json`'s record of the same request.
- An answer that fails to decode: a `*SchemaVersionError` means the server serves another schema document version (upgrade the client); a JSON type error names the member whose shape changed, so compare the answer with the recorded one.
- An `*Error` with no `Code`: the body was not quarry's (a proxy, a load balancer, an application handler of its own); its `Status` is the HTTP status.

## Security

The client encodes values with encoding/json and query parameters with `net/url`, so a value never changes a request's structure. Credentials are the caller's: set them on the `http.Request` the client's parameters are sent with. The server validates every request; the client's own refusals are a convenience, not a control. `DecodeError` and the answer types decode whatever the server sends: bound the body you read (`http.MaxBytesReader`, `io.LimitReader`) before decoding an answer from a server you do not trust, and do not show an `Error`'s `Message` or `Details` to end users as-is.

## Code map

| File | Responsibility |
|------|----------------|
| `doc.go` | Package overview |
| `filter.go` | `Filter`, `And`, `Or`, `Not`, encoding, `ErrEmptyOr`, `ErrNegatedEmpty`, `ErrElementCondition`, `ErrOperand` |
| `field.go` | `Field`, `Ordered`, `Text`, `Time`, `SortKey` and the sortable variants |
| `moment.go` | `Moment` (`At`, `Now`, `Ago`, `FromNow`), `ErrSubSecond` |
| `quoted.go` | `Quoted[T]`, `Quote`, `QuotedScalar`: values of `json:",string"` fields |
| `array.go` | `Array`, `OrderedArray`, `TextArray` and their element conditions |
| `document.go` | `Document`, `Elements`, `Relation`, `Reference` |
| `geo.go` | `Geo`, `Point`, `Shape` (`Box`, `Polygon`) |
| `sort.go` | `Order`, `Sort` |
| `list.go` | `ListParams`, `ErrRowsAndNoRows` |
| `patch.go` | `Nullable`, `ErrAbsentMember`, `Operation`, `Append`, `Pointer` |
| `item.go` | `ItemPath`, `ErrKeyValue`: a row's path below its collection, a segment per key value |
| `page.go` | `Page`, `PageInfo`, `FacetBucket`, `ExpandedRows`, `ExpandedRowsOf`: a list's answer |
| `row.go` | `GetParams`, `Row`: a get's request and answer |
| `answer.go` | `FacetsAnswer`, `CreateAnswer`, `PatchAnswer`, `DeleteAnswer`, `Failure`: the facets and write answers |
| `error.go` | `Code` and the `Code*` constants, `Error`, `DecodeError`: a refused request |
| `schema.go` | `Schema`, `SchemaList`, `SchemaVersion`, `SchemaVersionError` and the section types: the schema document; `Schema.ExpandPerItem` |
| `../../tools/check-quarry-client-release.sh` | The candidate archive in a fresh consumer: module graph, dependencies, tests and the quick start |

## References

- [quarry](../README.md) · [Queries](../docs/queries.md) · [Patches](../docs/patches.md) · [HTTP contract and errors](../docs/http-errors.md) · [Client integration](../docs/integrations.md#go-client)

## License

[MIT](LICENSE).
