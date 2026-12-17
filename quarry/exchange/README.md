# quarry/exchange

Quarry's HTTP contract without an HTTP stack. `Routes` builds a resource's route table, one entry per verb its `quarry.Operations` names: a method, a path below where it is mounted, and a function from a `Request` to a `Response`. `SchemaRoutes` builds the schema discovery routes. Each route's answer carries the status, the contract's header fields and the document a client reads, and `Found` and `Problem` give a route of the application's own the same answers to a read and to an error; a binding (`quarry/quarryhttp` for `net/http`, or the application's own) registers the routes on its router, reads each request into a `Request`, and sends the `Response` in the encoding the client accepts. exchange decides what an answer says; the binding owns the bytes it travels as.

The contract it holds every binding to: the status of every error code (`Status`), the problem body (`client.Error`), entity-tags and conditional requests (`Tagger`, `Conditional`; RFC 9110 §13), preferences (`Prefer`, RFC 7240), the query string decoded whole or refused (`ParseQuery`), and item paths with a segment per key column. It imports no `net/http`; a test holds it, the grammar and the store to that.

## Quick Start

```go
products := quarry.MustDefine[Product]("products",
	quarry.Operations(quarry.OperationList, quarry.OperationFacets, quarry.OperationGet, quarry.OperationUpdate),
	quarry.WriteLimits(quarry.Limits{MaxRows: 100}),
)
res, err := products.Bind(provider)
// …
digest, err := rowtag.Digest(res)
// …
routes, err := exchange.Routes(res, scopeOf,
	exchange.WithTagger(digest),
	exchange.WithPatchOptions(patchOptions),
	exchange.WithUpdateOptions(updateOptions),
)
// …
schemas, err := exchange.SchemaRoutes(registry)
// …
binding, err := quarryhttp.New(quarryhttp.WithErrorHandler(fail))
// …
err = binding.Mount(mux, "/api/products", routes)
// …
err = binding.Mount(mux, "/api", schemas)
```

`scopeOf` is the application's authentication of a request: the scope its verbs run under, or its own error, which the route returns untouched for the application to answer (401, 403):

```go
func scopeOf(ctx context.Context, _ exchange.Request) (quarry.Scope, error) {
	p, ok := principalOf(ctx)
	if !ok {
		return quarry.Scope{}, errUnauthenticated
	}
	scope := quarry.Scope{Tenant: p.Tenant}
	return scope, nil
}
```

The [server example](../examples/server) is a complete server built this way.

## Routes

`Routes` serves only the operations the resource declares (`quarry.Operations`); a route of an operation it does not declare is not in the table, so a router answers it 404 or 405 as it answers any unknown route. A resource that declares none, registered for its schema document alone (`quarry.Operations()`), has no routes to build and is refused. `{item}` is a path segment per key column, in key order, each named for its column: `{id}`, or `{warehouse_id}/{sku}`. Each value is escaped on its own, so the key `("w1", "a/b")` is `/stock/w1/a%2Fb`.

| Method | Path | Operation | Body | Answer |
|--------|------|-----------|------|--------|
| `GET` | `{collection}` | list | none | 200, a `filter.Page` |
| `QUERY` | `{collection}` | list | `Resource.ParseListRequest` | 200, a `filter.Page` with an ETag, or 304 |
| `POST` | `{collection}/query` | list | same list document | 200, a `filter.Page` |
| `GET` | `{collection}/{item}` | get | none | 200, the row; 304 for an `If-None-Match` naming its tag |
| `POST` | `{collection}` | create | an object, or an array of them | 201, `{"created": [...]}`; one row's `Location` and `ETag`; 200 for an empty array, which creates nothing. Under `on_conflict`, 201 when every row was created and 200 otherwise, `{"created", "updated", "existing", "indexes"}` |
| `PUT` | `{collection}/{item}` | replace | the row whole | 200, `{"updated": [...]}`; its `ETag` |
| `PATCH` | `{collection}/{item}` | update | a merge patch or a JSON Patch, by `Content-Type` | 200, `{"updated": [...]}`; its `ETag` |
| `PATCH` | `{collection}?id[]=…` | update | one patch for every row named | 200, `{"updated": [...], "failed": [...]}` |
| `DELETE` | `{collection}/{item}` | delete | none | 200, `{"deleted": [...]}` |
| `DELETE` | `{collection}?id[]=…` | delete | none | 200, `{"deleted": [...], "failed": [...]}` |
| `POST` | `{collection}/{item}/restore` | restore | none | 200, `{"updated": [...]}` |

- **Facets** are the list with `page_size=0`: `GET {collection}?page_size=0&facets=category` answers a page of no items with its `facets` (and its total under `include_total=exact` or `estimated`), filtered as the list is. The `facets` parameter needs the facets operation; a list without it that names facets is 422 E2067.
- **A count** is the list with `page_size=0` and a total alone: `GET {collection}?page_size=0&include_total=exact` answers a page of no items whose `total_count` is `quarry.Resource.Count`'s, the statement a list's total runs and no page, and `total_count_estimated` under `include_total=estimated` as a list's. A resource's `quarry.TotalsUpTo` bounds that count as a list's, flagging a total it stopped at `total_count_at_least`, and `quarry.EstimatedTotalsOnly` refuses `include_total=exact` with 422 E2067.
- **A batch** names its rows by `id[]`, one key column's text each, so it is served only for a key of one column. Any other query parameter is 422 E2067 (a filter meant to narrow it would otherwise widen it), as is a batch that names no `id[]`. A batch that reaches more rows than the resource's `WriteLimits` `MaxRows` is 422 E2098, refused before any statement runs. Each id that names no row the scope reaches is a `failed` entry, `{"id": "…", "code": "E2101", "error": "the scope reaches no row with key …"}`, and the rest are written.
- **A create and a one-row write** (replace, update, delete, restore) refuse a query parameter (422 E2067), but a create's two below: each reads none, and one meant to narrow it would be ignored.
- **A body in another media type**, or one whose request names none, is 415 E2123 on every route that reads a body, unread: `details.accept` lists the types the route reads, sent too as `Accept` and as `Accept-Patch` to a `PATCH` or `Accept-Post` to a `POST` or `Accept-Query` to a `QUERY` ([body media types](../docs/http-errors.md#body-media-types)).
- **A create that resolves conflicts** names its target and resolution together, once each: `POST {collection}?on_conflict=<name|$key>&resolution=merge|skip` (`quarry.OnConflict` with `quarry.MergeExisting()` or `quarry.SkipExisting()`, [resolving conflicts](../docs/writes.md#resolving-conflicts)). `on_conflict` is a unique constraint the schema document lists in `unique`, or `$key`. A row that conflicts is merged into the existing row, as a merge patch of its members would be, or left as it stands; the answer holds the rows `created`, those merged into that the merge changed (`updated`), those left as they stood (`existing`), and `indexes`, each one's position among the request's rows. It is 201 when every row was created and 200 otherwise; for one row it carries the row's `ETag`, and its `Location` only when the row was created. Only one of the two parameters, a repeated one, another resolution, `merge` on a resource that serves no update, or a target the resource does not declare is 422 E2067 naming the parameter; a target of a tenant-scoped resource without the tenant column is 422 E2103, and one holding a column the server fills 422 E2104.
- **A key no row has** — not in the scope, not stored, or text no key column holds (letters for an integer key) — is 404 E2101 "the scope reaches no row with this key": the answer does not tell a row outside the scope from one that does not exist.
- **The get route** reads `fields`, `include` and `expand` as a list does (`Resource.ParseGet`); a masked row is the masked members alone.
- **Views.** A resource registered with views (`quarry.RegisterResourceViews`) is served with `WithViews` and the same function, so each request is parsed and run with the view its schema document describes: a tenant's declared field filters, sorts and facets its lists.
- **A route's errors.** A request the grammar, the store or the contract refuses is answered with its problem: the code's status (`Status`) and `client.Error`. The scope function's error, and an error no request is to blame for (a context that ended, a database gone), come back from `Route.Serve` with no `Response`, for the binding to hand to the application.

`SchemaRoutes`:

| Method | Path | Answer |
|--------|------|--------|
| `GET` | `schemas/{resource}` | 200, the resource's schema document as the request sees it, its revision its `ETag`; 304 for an `If-None-Match` naming it; 404 E2078 for a resource the registry lacks |
| `GET` | `schemas` | 200, `{"schemas": [...]}`, every registered resource's document |

They sit apart from every collection, so no schema path is an item path. Each answers the document the registry encoded once (`quarry.SchemaRegistry.EncodedSchemaForContext`) as JSON text (`JSONText`), which a binding writes without encoding it again. An answer for a resource registered with views carries `Cache-Control: private, no-cache`, which a binding sends unless the application set its own. A document that does not encode is 500 E2120 and a view function's error that is no parse error 500 E2121, each with the catalog message alone and the error beside the answer for the binding to report.

## Conditional requests

`WithTagger` names each row's state with a `Tagger`; without one no route sends an `ETag`, and an `If-Match` naming a tag is 412 E2094.

- **Answers.** A get, and a one-row create, replace, patch or restore, send the row's tag as a strong `ETag` (`"…"`). A get whose `If-None-Match` names it, or is `*`, is 304 with no body.
- **Writes.** A one-row replace, patch or delete under `If-Match` or `If-None-Match` runs through `Conditional`: in a transaction of its own (`quarry.Provider.Transact`) it reads the row with `quarry.ForUpdate` and what the tagger reads, holds the preconditions to the row's tag, and only then writes. No other writer changes the row between the comparison and the write: of writers that all name one state, one writes and every other is 412 E2094, nothing written. A key the scope reaches no row with is 404 E2101, as without the precondition (RFC 9110 §13.2.1).
- **Required preconditions.** `RequirePreconditions` refuses a one-row replace, patch or delete without `If-Match` as 428 E2095, so no client writes a row without naming the state it read.
- **Collections.** [QUERY](../docs/http-errors.md#http-query) validates the encoded page after applying the current scope. A create, a batch, a restore and lists over GET or POST have no validator: `If-Match` holds for them only as `*`, and `If-None-Match: *` fails them (a GET of a list 304, anything else 412). A restore those fields refuse is 404 E2101 when the scope reaches no row of the key, deleted or live, as the restore without them would be (RFC 9110 §13.2.1); the check reads the key alone (`Resource.Exists` on the writer, under `IncludeDeleted`), and only for a refused restore.
- **Malformed fields.** An `If-Match` the grammar does not read is 422 E2067, never read as no condition.

Preconditions are evaluated in RFC 9110 §13.2.2's order: `If-Match` by strong comparison, then `If-None-Match` by weak comparison. `Tag` gives the tag of a row a write left, in the write's transaction; `Conditional` is the building block for an application's own conditional write. `quarry/exchange/rowtag` holds two taggers (`Version`, `Digest`); an application that already versions or tags its rows returns its own, so the tags its clients and caches hold stay valid.

## Preferences

Every route reads `Prefer` (RFC 7240 §2: several fields, comma lists, parameters, quoted strings) and answers `Vary: Prefer`.

- `return=minimal` on a write: a create answers 201 with no body (204 for an empty array, which creates nothing), a replace, patch, delete or restore 204, the `Location` and `ETag` still sent.
- `return=representation` on a write: the default answer.
- `handling=strict`: a preference the server does not recognise, or the route cannot apply (`return=` on a read; both `return=` values at once), is 400 E2102, `details.tokens` naming them, before anything runs. Without it they are ignored.
- `Preference-Applied` names what the answer honoured, when the request sent any preference.

## Configuration

`exchange` reads no environment and holds no state beyond the route table. `Routes` takes `...Option`:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithTagger(t)` | `Tagger[T]` | none: no `ETag`, and `If-Match` naming a tag is 412 | Names each row's state for `ETag`, 304 and conditional writes. A tagger of another row type is refused |
| `RequirePreconditions()` | — | off | A one-row replace, patch or delete without `If-Match` is 428 E2095. Refused without a tagger |
| `WithPatchOptions(fn)` | `PatchOptionsFunc` | none | The options each create, replace and patch body is parsed with for its request: request-scoped validators and policies (`quarry.WithPatchConstraints`, `quarry.WithPatchValidators`), and `quarry.WithPatchFindings`, which needs a `quarry.Judge` in `WithUpdateOptions` |
| `WithUpdateOptions(fn)` | `UpdateOptionsFunc` | none | The options each update, replace and restore runs with for its request, such as the application's judgment of the rows it would leave (`quarry.Judge`, [judging rows](../docs/patches.md#judging-rows)). A `quarry.Error` its function returns is answered as a problem, any other error returned to the application |
| `WithListOptions(opts...)` | `...quarry.ListParseOption` | none: the resource's page sizes | The options every list is parsed with, over GET, QUERY and POST alike: `quarry.PageBounds(def, max)` gives these routes' lists a default page size of their own, above or below the resource's, and may lower its maximum; the lists the server reads for itself keep the resource's sizes. Refused when the bounds are none, or the resource serves no list |
| `WithViews(fn)` | `ViewFunc[T]` | none: every request is served by the resource itself | Picks the view of the resource each request is parsed and run with, after its scope: the function the resource was registered with (`quarry.RegisterResourceViews`), so a request names what its schema document advertises (a tenant's declared fields). It runs on every request. Its parse error is answered as its problem; any other error, and a resource that is not the routes' nor a view of it (`Resource.IsViewOf`), is left to the application. A function of another row type is refused |

The body limits are the resource's: a list body `Resource.ListBodyLimit` (`core.WithMaxListBodySize`), a write body `Resource.WriteBodyLimit` (`core.WithMaxInputSize`); each route states its own as `Route.BodyLimit`. A batch's row cap is the resource's `quarry.WriteLimits` `MaxRows`.

## API Reference

- `Routes[T](res *quarry.Resource[T], scopeOf ScopeFunc, opts ...Option) ([]Route, error)` — the route table above. A key column whose name is no identifier, a resource that serves no operation or facets but not list, a tagger or view function of another row type, `RequirePreconditions` without a tagger, and `WithListOptions` without a list or with bounds that are none are refused.
- `SchemaRoutes(reg *quarry.SchemaRegistry) ([]Route, error)` — the schema routes above.
- `Route{Operation, Method, Path, Params, BodyLimit, PageSize, Tagged, RequiresPrecondition, Serve}` — one entry: the verb (`""` for a schema route), the HTTP method, the path below the mount (`""`, `"query"`, `"{id}"`, `"{warehouse_id}/{sku}/restore"`, `"schemas/{resource}"`), the path parameters' names in order, the most body bytes it reads (0 for none), the rows a list answers without a page size (`WithListOptions`' bounds applied; 0 for any other route), whether it names a row's state with an entity-tag (`WithTagger`: a one-row answer's `ETag`, a get's 304, a one-row write's `If-Match` and `If-None-Match`; false for a schema route, whose document's revision is its tag), whether it refuses a one-row write without `If-Match` (`RequirePreconditions`: 428 E2095 on the item routes of replace, update and delete), and `Serve`. A description of the routes, such as [`quarryopenapi`](../quarryopenapi/README.md)'s OpenAPI document, reads the table rather than restating it. `Serve` returns an answer and nil; no answer and an error, for the application to answer; or an answer and an error, a server failure it answered without disclosing it, to send and report.
- `Request{Method, Collection, Params, Query, Header, Media, Body, EncodeQuery}` — what a binding read: the method; the collection's path as the client spelled it (a created row's `Location` starts from it); the path parameters, unescaped; the decoded query (`ParseQuery`); the header fields (`Header`, `Values(name)`, which `http.Header` and `textproto.MIMEHeader` satisfy); and the body as JSON text with its JSON media type (`application/json`, `application/merge-patch+json`, `application/json-patch+json`). Nothing in it is trusted.
- `Response{Status, Header, Body}` — the binding sends a document, a `QueryResult`, or nil for no body.
- `Request.EncodeQuery` selects a representation and returns `QueryResult{Media, Data}`. Send these bytes unchanged. An empty result means 406. With no encoder the binding gets the page and must use the default JSON encoding (including its final newline).
- `ResponseHeader{ETag, Location, PreferenceApplied, CacheControl, Vary, Accepted, AcceptQuery}` — the contract's header fields, each sent when set; `All()` yields each field's HTTP name and value, `Vary` once per member. A binding sets every other field, `Content-Type` and `Content-Length` among them, so no route can send one.
- `Accepted{Method, Media}` — what a 415 E2123 names: the media types the route reads a body in, sent as `Accept`, and as `Accept-Patch` when `Method` is `PATCH` or `Accept-Post` when it is `POST` or `Accept-Query` for `QUERY` ([body media types](../docs/http-errors.md#body-media-types)). A binding that carries another encoding to JSON adds the types it reads to `Media` before it sends them.
- `JSONText` — a body that is JSON text already (`MarshalJSON`, `WriteTo`, `Len`): a binding's JSON writes it as it is, and another encoding reads it through `MarshalJSON`. `quarry.EncodedSchema` is one.
- `Found(req Request, row any, etag string) Response` — the answer to a read of one row or document, under the request's preconditions and preferences as a get's: 200 with the row and its `ETag`, 304 when `If-None-Match` names the tag or is `*`, 412 E2094 when `If-Match` names neither. [`quarryopenapi`](../quarryopenapi/README.md)'s document route answers with it.
- `Problem(err error) (Response, error)` — the problem answer of an error quarry codes (`quarry.Coded`): every store refusal, a parse error, a refused precondition or preference; an E2123 sends its `details.accept` as `ResponseHeader.Accepted.Media`, and the routes set its `Method` to the request's; a coded server failure (500 E2122, a tenant on a resource that declares no tenancy) is answered with its error beside it, for the caller to report as a route's `Serve` returns it; any other error comes back as it is with an empty `Response` (a zero `Status` is no answer), and a nil one is `ErrNoError`.
- `Status(code quarry.Code) int` — the HTTP status of a code: 400 for a value the request cannot hold (a geometry, a UUID) or a preference refused under `handling=strict`, 404 for a schema the registry lacks or a row the scope does not reach, 409 for a write the stored rows refuse (a unique value, a reference, a held member), 412 and 428 for a precondition that fails or is missing, 415 for a body in a media type the route does not read, 500 for a schema the server could not build, and 422 for every other code and for one quarry does not define. The [error catalog](../docs/http-errors.md#error-codes) lists each code's status.
- `ParseQuery(raw string) (url.Values, error)` — a query string decoded whole, or refused whole as E2067 when any of it does not decode (an invalid percent-escape, a `;`): `url.URL.Query` drops such a pair, so a filter the request named would vanish and the list widen.
- `Negotiate(accept, offers []string) (int, bool)` — which of the media types a server can answer in a request's `Accept` values prefer (RFC 9110 §12.5.1): the index of the offer of the highest quality, the first of equals, and the first of all without `Accept`. The most specific range that matches an offer gives its quality, each of the range's parameters being one the offer carries. False when none is acceptable: answer 406, or fall back to the first. quarryhttp chooses an answer's encoding with it, and so can a handler of the application's own.
- `Tagger[T]` (`Reads`, `Tag`), `TagFunc[T]`, `Tag`, `Conditional`, `ErrNoTag`, `ErrPrecondition` — [conditional requests](#conditional-requests).
- `ScopeFunc`, `PatchOptionsFunc`, `UpdateOptionsFunc`, `ViewFunc`, `Option`, `WithTagger`, `RequirePreconditions`, `WithPatchOptions`, `WithUpdateOptions`, `WithListOptions`, `WithViews` — [configuration](#configuration).
- `ECodePreconditionFailed` (E2094), `ECodePreconditionRequired` (E2095), `ECodePreferenceRefused` (E2102) — the contract's own codes, which no store verb raises.
- `ParamOnConflict` (`on_conflict`), `ParamResolution` (`resolution`), `ResolutionMerge` (`merge`), `ResolutionSkip` (`skip`), `ParamIDs` (`id[]`) — the query parameters a create that resolves conflicts and a batch read, and a resolution's values.

## External Dependencies

None at runtime: the quarry module and the standard library. It imports no `net/http`.

## Build, Run, Test

```sh
make test-quarry-unit                                     # go test -tags=unit ./quarry/... includes ./exchange
go test -tags=integration -run 'TestCorpus/(SDKWire|Conditional|RowTags)' ./quarry/quarrysql   # every route on SQLite
```

The unit tests need no database: `codes_test.go` raises every code of the catalog through a route or the store and holds it to its status; `etag_test.go`, `prefer_test.go` and `negotiate_test.go` hold the precondition, preference and `Accept` grammars to their RFCs; `params_test.go` holds each write route to the query parameters it reads. The routes themselves are recorded on SQLite, PostgreSQL and CockroachDB by the corpus (`internal/corpus/wire.go`, `testdata/sdk_wire.json`), which both SDKs replay, and replayed through the bare routes and quarryhttp in two encodings (`quarry/exchange/exchangetest`).

On every engine, the corpus (`internal/corpus/conditional.go`) holds `Conditional` to:

- one writer of many under one `If-Match`;
- refusing a tag the row has left, whether another writer changed its columns or its memberships alone;
- the routes' `If-Match` and `If-None-Match`, with `Digest`, with an application's tagger and with none.

## Operations

- **A 500 with no body, or the application's own 500,** is an error a route left to the application: the scope function's, or a failure no request is to blame for. The binding's error handler receives it; check its log entry. A context that ended (`context.Canceled`) is a client that left, not a fault, unless the error matches `quarry.ErrCommitUnknown`: a `COMMIT` settles past the request's cancellation and deadline, so its unknown outcome is the database's verdict whatever the context says, and the write may have been applied.
- **A route answers 404 for a row the client can read elsewhere**: E2101 covers a row outside the request's scope as well as one that does not exist. Check the scope `scopeOf` gives the request (the tenant), and the key's text: an integer column reads decimal digits only.
- **Every conditional write is 412**: the client's `If-Match` names a tag the tagger no longer gives. A tagger whose encoding changed (`rowtag.Digest` across a release that changes what it covers) changes every tag once; clients read the row again. A tagger that reads a relation cut at its cap gives no tag (`ErrNoTag`), so its rows send no `ETag` and `If-Match` holds only as `*`: raise `rowtag.WithMaxKeys`.
- **A batch is 422 E2098**: it names more rows than `quarry.WriteLimits` `MaxRows` allows; split it, or raise the limit. An E2098 with `details.count`, `details.limit` and `details.field`, the relation whose changes pass the bound, is the membership bound instead: the batch's rows times the keys its patch's relation operations name, or a create's relation members over its rows, pass `MaxPairs`; split the batch or the keys, or raise `MaxPairs`.
- **A batch is 422 E2067 naming a parameter**: the client sent a filter beside `id[]`; a batch reads `id[]` alone.
- **A list that names facets is 422 E2067 "serves no facets"**: the resource does not declare `quarry.OperationFacets`.
- **A request is 415 E2123**: its `Content-Type` names a type the route does not read, or none; the answer's `Accept` lists those it reads. A client of the bundled SDKs never sends one; check a proxy or client that rewrites or drops `Content-Type`.
- **A request is 400 E2102**: the client sent `Prefer: handling=strict` with a preference the route does not apply, named in `details.tokens`.
- **A 500 E2120 or E2121 from a schema route**: a document that does not encode (a `CustomizeSchemas` hook or a custom type) or a view function that failed; the binding's reporter receives the cause.
- **A 500 E2122 from a resource's route**: `scopeOf` named a tenant and the resource declares neither `quarry.TenantColumn` nor `quarry.Global`; nothing ran, and the binding's reporter receives `quarry.ErrTenantUnbound` naming the table. Declare the resource's tenancy, or leave `Scope.Tenant` empty in a single-tenant server ([tenancy](../docs/schema-configuration.md#tenancy)). A provider opened with `RequireTenancy()` refuses such a resource at startup.

## Security

- Nothing here authenticates. `scopeOf` decides what a request reaches; a route runs every verb under the scope it returns, and returns its error untouched.
- A problem body describes the request, never the database: a store's refusal names only what the request named (the key or a declared unique constraint, the batch row), never a reference's or a check's constraint, nor the store's error under it. An error no request is to blame for is never answered by a route.
- E2101 does not tell a row outside the scope from one that does not exist, so a client cannot probe another tenant's keys.
- Every request value is untrusted: path parameters are read by `Resource.ParseKey`, which refuses text its column cannot hold before a statement binds it; the query is decoded whole or refused; bodies are bounded by the route's `BodyLimit`.
- A batch reads `id[]` alone, so a filter cannot widen it, and it is capped by `MaxRows`, and its membership changes by `MaxPairs`, before any statement runs.
- A schema document for a resource registered with views is the request's own (a tenant's declared fields), so it carries `Cache-Control: private, no-cache` and no shared cache serves it to another tenant.
- `Conditional` holds the row's lock from the comparison to the write, so no lost update passes an `If-Match`.

## Code Map

| File | Responsibility |
|------|----------------|
| `doc.go` | The package documentation |
| `request.go` | `Request`, `Header`, `QueryResult`, `Response`, `ResponseHeader` and `All`, `ParseQuery` |
| `routes.go` | `Routes`, its options, `ScopeFunc`, `PatchOptionsFunc`, `UpdateOptionsFunc`, `ViewFunc`, `Route`, `JSONText`: the route table and each verb's route, each request's view, item paths, batches, failures, one-row writes' parameter refusal |
| `answer.go` | `Found` and each verb's answer under preconditions and preferences |
| `schema.go` | `SchemaRoutes`: the documents as JSON text, their `ETag` and 304, `Cache-Control` for views, E2078, E2120, E2121 |
| `problem.go` | `Problem`, `ErrNoError`, the contract's codes and their errors |
| `status.go` | `Status` and the status table, the module's one table of each code's HTTP status |
| `tag.go` | `Tagger`, `TagFunc`, `Tag`, `Conditional`, `ErrNoTag`: tags and the locked compare-and-write |
| `etag.go` | Entity-tags and preconditions: `If-Match` and `If-None-Match` read and evaluated as RFC 9110 §13.2.2 orders them, `ErrPrecondition` |
| `prefer.go` | The `Prefer` grammar (RFC 7240 §2: a name lower-cased, a value unquoted, one the grammar does not read malformed and never dropped), what a route applies, refuses and reports |
| `negotiate.go` | `Negotiate`: `Accept`'s media ranges, their specificity, parameters and qualities, held to the offers |
| `codes_test.go` | Every catalog code raised through a route or the store and answered with its status; the catalog is the grammars', the verbs', discovery's and the contract's codes |
| `status_test.go` | A status for every code the catalog defines, and none for another |
| `problem_test.go` | Problems: a parse error's members, a patch error's path and index, a store refusal's disclosure, other errors left to the caller |
| `etag_test.go` | Entity-tags sent strong, preconditions evaluated in order, a malformed `If-Match` refused |
| `prefer_test.go` | The `Prefer` grammar, and what a route applies, refuses and reports |
| `negotiate_test.go` | `Negotiate`'s choice for each form of `Accept`, and `ExampleNegotiate` |
| `views_test.go` | `WithViews`: a request parsed in its view, the view function's refusals, a resource that is no view, a function of another type |
| `params_test.go` | Every write route's refusal of a query parameter it does not read |
| `exchangetest/` | [`exchangetest`](exchangetest/README.md): recording and replaying exchanges through any binding |
| `rowtag/` | [`rowtag`](rowtag/README.md): the `Version` and `Digest` taggers |

## Dependencies

- *Imports*: `quarry`, `quarry/client`, `quarry/core`, `quarry/filter`, `quarry/internal/jsonmask`, standard library
- *Imported by*: `quarry/quarryhttp`, `quarry/exchange/rowtag`, `quarry/exchange/exchangetest`, `quarry/examples/server`
- *Package boundary*: the quarry module

## References

- [Package overview](../README.md) · [HTTP and errors](../docs/http-errors.md) · [quarryhttp](../quarryhttp/README.md) · RFC 9110 §8.8.3, §13 (entity-tags, conditional requests) · RFC 7240 (Prefer)
