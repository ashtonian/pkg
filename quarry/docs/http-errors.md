# HTTP contract and errors

[Package overview](../README.md)

Quarry's HTTP contract is one route table per resource and the schema routes, built by [`quarry/exchange`](../exchange/README.md) (`exchange.Routes`, `exchange.SchemaRoutes`) with no HTTP stack, and served by a binding: [`quarry/quarryhttp`](../quarryhttp/README.md) for `net/http`, or an application's own for another router. exchange decides each answer's status, contract header fields (`ETag`, `Location`, `Preference-Applied`, `Vary`, `Cache-Control`) and document; the binding owns the bytes, the encodings a client sends and accepts. [Routes](../exchange/README.md#routes) lists every route and its answer, [conditional requests](../exchange/README.md#conditional-requests) the entity-tags and preconditions, and [preferences](../exchange/README.md#preferences) `Prefer`. The TypeScript SDK and `quarry/client` call these routes ([server contract](../sdk/ts/README.md#server-contract)); the [example server](../examples/server/) serves them, and `exchangetest` holds another binding to them ([`quarry/exchange/exchangetest`](../exchange/exchangetest/README.md)).

## Request parameters

The list routes read the `filter.Param*` query parameters, the names the TypeScript SDK and `quarry/client` send, and `QueryParamParser` skips them. Every other parameter naming a filterable field is a flat filter (`status=active&price_gte=10`); `Resource.ParseRequestFilter` ANDs those with the JSON `filter` parameter.

| Parameter | Constant | Meaning |
|---|---|---|
| `filter` | `ParamFilter` | JSON filter |
| `sort` | `ParamSort` | `-price,name` |
| `cursor` | `ParamCursor` | A `page_info` cursor |
| `page_size` | `ParamPageSize` | Items per page; `0` asks for no rows, only the facets or the total ([facets](#facets)) |
| `include_total` | `ParamIncludeTotal` | Populate `page_info.total_count`: `exact` counts, `estimated` takes PostgreSQL's estimate of a large population and flags it `page_info.total_count_estimated` ([totals](queries.md#totals)) |
| `include_deleted` | `ParamIncludeDeleted` | Include soft-deleted rows |
| `search` | `ParamSearch` | Free-text search. A resource built with `core.WithSearchParam(p)` also reads it from `p`, the parameter its schema document advertises ([search parameter](#search-parameter)) |
| `facets` | `ParamFacets` | Facet fields. A list, on `GET` or over a `POST` body, answers their counts in the page's `facets` beside its items; with `page_size=0`, the counts alone ([facets](#facets)). The resource must declare `quarry.OperationFacets` |
| `fields` | `ParamFields` | Response field mask: the fields each item returns ([field mask](queries.md#field-mask)) |
| `include` | `ParamInclude` | Relation fields whose related IDs the page carries in `_relations` |
| `expand` | `ParamExpand` | Expandable relation fields whose related IDs the page carries in `_relations` and whose rows it carries in `_expanded` ([expand related rows](relations.md#expand-related-rows)) |
| `fields[<relation>]` | `ExpandFieldsParam(relation)` | The field mask of an expanded relation's rows: names of the target resource's response fields. The bracket names the list's relation, not a type as JSON:API's does; given beside `fields`, which masks the items |

Each list parameter is given once: a repeat is E2067 naming it, from `Resource.ParseList` and `ParseRequestFilter` alike, where `q.Get` would otherwise read the first and drop the rest. `facets`, `fields`, `include`, `expand` and `fields[<relation>]` take their names comma-separated in one value. A flat field parameter may repeat: `status=a&status=b` is the set `{"status":{"$in":["a","b"]}}`.

A binding decodes the query string with `exchange.ParseQuery`, never `url.URL.Query()`. The latter drops a pair that does not decode, an invalid percent-escape or a `;`, and keeps the rest, so `?category=%zz` would list every row and a filter that targets an update would reach rows the client did not name. `ParseQuery` refuses the whole query string as E2067; `quarryhttp` and `exchangetest.Router` read every request through it.

Lists answer with `filter.Page[T]`, each item narrowed to the request's [field mask](queries.md#field-mask) (the list route reads the masked columns alone, `Resource.ListPartial`): `{"items": […], "page_info": {"has_next_page", "has_prev_page", "start_cursor", "end_cursor", "total_count", "total_count_estimated"}, "_relations": {…}, "_truncated": {…}, "_expanded": {…}, "facets": {…}}`. `items` is always an array: `[]` for a list that matches nothing, since `filter.NewPage` (and so `Resource.Page` and `Resource.List`) never leaves it `null`. `start_cursor`, `end_cursor` and `total_count` are present when set (`total_count` with `include_total`), and `total_count_estimated` only as `true`, when the total is an estimate; `_relations` holds, per `include` or `expand` field, each owner's related IDs, present when the request asked for includes or expansions; `_truncated`, per `include` or `expand` field, the owners whose IDs were cut at the per-owner cap, present when one was; `_expanded`, per `expand` field, each related row once by its ID, under the relation's mask `fields[<relation>]`, present when one was found; and `facets`, per facet field, its `{"key", "count"}` buckets, present when the request asked for facets and the server ran the list plan's facet statement (`Resource.List` does). Errors answer `{"code", "message", "path", "index", "details"}` (`client.Error`; `path`, `index` and `details` only when set), or an RFC 9457 problem document ([below](#rfc-9457-problem-details)).

### Facets

Facet counts alone are a list for no rows: `GET {collection}?page_size=0&facets=category,brand`, or `"page_size": 0` in a [list body](#the-same-request-as-a-post-body). The answer is a page of no items and no cursors, with its `facets` (and its `total_count` under `include_total=true`), counted over the whole match under the same filter, search, tenant floor, soft-delete masking and policy a page would be; no page is read. `page_size=0` takes `facets`, `include_total`, the filters, `search` and `include_deleted`; `cursor`, `sort`, `include`, `expand`, `fields` and `fields[<relation>]` shape rows and are E2067 beside it, as is `page_size=0` asking for neither facets nor a total. A list that names `facets` from a resource that does not declare `quarry.OperationFacets` is E2067 "serves no facets". Because facets are a list, they have the list's body form, and a cache or proxy treats them as it treats any `GET`. On the server, `Resource.ParseFacets` and `Resource.Facets` count the same facets with no page to refuse, and `Resource.BuildFacets` compiles the statement a page asking for the same facets carries.

### Search parameter

The search's query parameter is `search` unless the resource's generator options name another (`core.WithGeneratorOptions(core.WithSearchParam("q"))` in `quarry.ParserOptions`). The schema document advertises it as `search.param`, and `Resource.ParseList`, `ParseFacets` and `ParseRequestFilter` read it as a list parameter, never a field filter. `search` stays an alias: the bundled clients (`quarry/client`, the TypeScript SDK) always send `search`, so they reach a resource whatever it advertises. The search is given once: `q` and `search` in one request, or either twice, is E2067 naming the parameter. A list body takes the search in the member `search` whatever the query parameter is, and the schema document states it as `search.member`; a `q` in a POST's query string is E2067, like any list parameter there, and the SDK's switch from `GET` to `POST` moves its `search` parameter to that member. `New` refuses a search parameter a request already gives another meaning, naming both: another list parameter (`sort`), a parameter the endpoint reads itself (`AcceptParams`), or a flat filter on a field (`name`, `price_gte`, the key). `NewModel` refuses a relation and `WithPaths` a path whose flat filter the search parameter would be.

### The same request as a POST body

A filter document travels in the URL, and every proxy, CDN and load balancer in front of the server caps URL length, commonly at 8 or 16 KB, below what a filter may hold once an endpoint raises `MaxArraySize`. A list endpoint therefore also accepts the same request as one JSON body on `POST` to the same path: the parameters above as members, `filter` as the filter document itself (an object), `page_size` as a number, the flags as booleans, and `facets`, `include`, `expand`, `fields` and each `fields[<relation>]` (the member named as the parameter) as arrays of names.

```json
{"filter": {"status": "active", "id": {"$in": ["…", "…"]}}, "sort": "-price,name", "page_size": 50, "include_total": "exact"}
```

`Resource.ParseListBody` validates it as `ParseList` validates a query string, with the same limits and codes. An unknown member, or one of the wrong JSON type, is E2067; a member named twice is E2086. The `filter` member is bounded by `MaxInputSize`, as the `filter` parameter is, and the whole body by `MaxListBodySize` ([`core.WithMaxListBodySize`](schema-configuration.md#parser-and-generator-options), `Resource.ListBodyLimit`): by default `MaxInputSize` plus 16 KiB for the other members, or 1 MiB when `MaxInputSize` is unlimited. A body over it is E2063, read no further. Flat field filters don't apply to a body. A body that cannot be read to its end is a `*quarry.BodyReadError`, not a request error ([reading a patch request](patches.md#reading-a-patch-request)). `client.ListParams.Body` encodes the document from Go.

The body travels in a `POST` to `{collection}/query`, a route of its own beside the create route's `POST {collection}`, served wherever the resource lists (`exchange.Routes`). Its query string may carry only the parameters the endpoint reads itself (`AcceptParams`), so one request cannot carry two filters; its body is `application/json`, or a binding codec's media type, which the binding carries to JSON text first. A framework that hands its handlers a request's parts calls `Resource.ParseListPost(query, contentType, body)`, which applies the same rules. A page's cursors continue on either transport. `quarry/client` and the TypeScript SDK send every list and facets request as a `GET` until a client sets its URL bound (`MaxURLLength`, `maxURLLength`), past which the same request goes as a body, or a call asks for the `POST` ([large filters](../sdk/ts/README.md#large-filters)). A batch's `id[]` keys stay in the URL: the batch routes have no body form for them.

### One row's URL

One row is `{collection}/{item}`, for its get, replace, patch, delete and restore: a path segment per key column, in the order of the schema document's `key`, each value escaped on its own, so a value holding `/` keeps it, as `%2F`, in its segment. A one-column key is one segment, `/api/products/p01`; the key `("w1", "a/b")` of a resource keyed `(warehouse_id, sku)` is `/api/stock/w1/a%2Fb`, routed as `/api/stock/{warehouse_id}/{sku}`. The item routes read each segment, unescaped on its own, as its column's text (`Resource.ParseKey`): an integer column's as decimal digits, a float's as a JSON number, a bool's as `strconv.ParseBool` reads it, and any other column's as its value's text. A router routes no path of another number of segments, and a text its column cannot hold is `quarry.ErrNoSuchKey`, answered 404 E2101 as a row the scope does not reach is. A value that is empty, `.` or `..` has no URL, since URL parsing drops dot segments, escaped or not. A created row's `Location` is its item URL, built the same way (`Resource.KeyTexts`). A client builds the path with `client.ItemPath(key...)` in Go and `resource.patch(key, input)` in the TypeScript SDK, each writing a value as `ParseKey` reads it. A batch's `id[]` holds one value per row, so the batch routes are served for a one-column key only; each value is read with `ParseKey`, and one that names no row the scope reaches is a `failed` entry with E2101. An application handler that passes a request's text straight to `quarry.ByIDs` gets the server's error, `quarry.ErrKeyInvalid`, when its column cannot hold it: read keys with `ParseKey` first.

## Handler responsibilities

An application that writes its own list handler rather than serving `exchange.Routes` takes on what the list route does. `ParseRequestFilter(q)` ANDs the JSON `filter` with flat field parameters and applies limits to the combined filter. It does not parse every list option or execute a query. Your handler validates page size/booleans, selects policy from authenticated context, passes sort/search/cursor options, and executes the plan. `Resource.ParseList` checks every `fields` name, but neither `fields` nor `include_deleted` takes effect by itself: the service drops the members the mask leaves out when it writes the rows ([field mask](queries.md#field-mask)), and grants deleted rows through `Scope.IncludeDeleted`. Neither is an authorization control.

A flat parameter naming no filterable field is E2071 unless it is a list parameter (`Param*`) or one the handler reads itself: pass those names with `filter.QueryParamAccept(names...)` (to `ParseRequestFilter` or `filter.NewQueryParamParser`) or `quarry.AcceptParams` (to `Resource.ParseList`). Neither takes a name a list request already reads, a list parameter or a flat filter on a field: `New` and `NewQueryParamParser` refuse it with a plain error, the server's mistake rather than the client's. `filter.QueryParamLenient()` ignores unknown names instead; a misspelt filter then returns every row, so prefer the accepted list. JSON filter fields are schema-checked either way.

## Schema routes

`exchange.SchemaRoutes(registry)` builds the schema discovery routes, `GET schemas/{resource}` and `GET schemas`, which a binding mounts where the API sits. They sit apart from every collection, so no schema path is an item path. With `quarryhttp`, one `WithReporter` hook receives, with the request, whatever an answer could not carry:

```go
binding, err := quarryhttp.New(quarryhttp.WithReporter(func(r *http.Request, err error) {
	level := slog.LevelWarn // the response could not be written
	if errors.Is(err, quarry.ECodeSchemaEncodingFailed) || errors.Is(err, quarryhttp.ErrUnencodableDetails) {
		level = slog.LevelError // a document or details that cannot be encoded: a server defect
	}
	if errors.Is(err, quarry.ECodeSchemaViewFailed) {
		level = slog.LevelError // a view function that failed, its error wrapped
	}
	logger.Log(r.Context(), level, "writing response", slog.String("path", r.URL.Path), slog.Any("error", err))
}))
// …
schemas, err := exchange.SchemaRoutes(registry)
// …
err = binding.Mount(mux, "/api", schemas) // GET /api/schemas/{resource}, GET /api/schemas
```

The schema document advertises each resource's filterable fields and their operators, its patch paths, sort fields, the names its field mask may hold (`mask.fields`: every field a response carries, sorted, for a resource `RegisterResource` registered; [field mask](queries.md#field-mask)), its list bounds (`list`: `default_page_size`, `max_page_size` and `max_expand_rows`, for a resource `RegisterResource` registered, with each expandable relation's `expand_limit`, so a client tells the rows an expansion carries per item and a page too large for its expansions before it sends; [expand related rows](relations.md#expand-related-rows)) and search: the searched fields, how they are matched (`search.mode`: `substring`, or `language` with its text search configuration in `search.language`; [search and facets](queries.md#search-and-facets)), the query parameter a `GET` takes the search in (`search.param`) and the body member a `POST` takes it in (`search.member`, always `search`; [search parameter](#search-parameter)). It states how the resource's rows are written ([definitions and writes](schema-configuration.md#definitions-and-writes)): `operations`, the verbs the server serves a client (`quarry.Operations`), so a client or admin interface offers only those; `key_source`, where a created row's key comes from (`client`, `generated` or `database`); `tenancy`, whose rows the resource holds (`tenant`, `global` or `none`: a scope naming a tenant is held to it, reaches every row, or is refused with E2122; [tenancy](schema-configuration.md#tenancy)); `create` and `replace`, the members of a create body and of a replace body, each with its value's schema as a patch path carries it, `required` for a member the body must name (E2090: in a replace, also each member a response carries that holds no NULL and declares no default, which the replace could not reset) and `default` for the constant an absent member takes (`quarry.Default`), with `refused`, the members a response carries that the body may not name (E2091), `max_relation_values`, the most keys a relation member names (E2119), and, in `replace`, `held`, those a replace compares with the stored value rather than writes (E2092 for another); `write.max_rows`, the most rows one multi-row write names (`quarry.Limits.MaxRows`: E2096 for a create batch, E2098 for a batch patch's or delete's keys); and each filter field's `writable`, the verbs that take it from a client. A member a body names that its section neither writes, refuses nor holds is E2076. `create`, `replace` and `writable` describe the declaration, whichever verbs `operations` serves. A type registered without a resource (`Register[T]`) has no `operations`, `key_source` or `tenancy`. Its filter fields are exactly the names a request filter may name (`ResourceSchema.RequestFields`): the `quarry:"filter"` fields and the key, tagged or not, never the tenant or soft-delete column; each lists the operators the parser takes on it, so a field that declares one NULL test (`null`, `not_null`, `exists`) lists all three. A client validating against the document accepts what the server accepts; [`testdata/schema_document.json`](../testdata/schema_document.json) is one with every member set. It is a versioned format: `version` is `quarry.SchemaVersion`, which stays the same when a member is added and increments when one is removed, renamed or redefined. Version 2 removed a field's `immutable`, which `writable` replaces. A client refuses a version it does not read, as the TypeScript SDK does with `SchemaVersionError`. `GET schemas/{resource}` answers 404 E2078 for a resource the registry lacks. Registration and discovery are separate from the resource's own routes; the [example server](../examples/server/server.go) shows both.

Each document carries its `revision`, a hash of its content ([schema discovery](schema-configuration.md#schema-discovery)): a client caches the document by its `resource` and `revision`. `GET schemas/{resource}` sends the revision, quoted, as the answer's `ETag`, and answers a request whose `If-None-Match` names it (`*`, or a tag equal by weak comparison, so `W/"…"` too) 304 with the `ETag` and no body. The list route carries each document's revision and no `ETag`. For a resource registered with views (`quarry.RegisterResourceViews`), every answer of `GET schemas/{resource}` (the document, the 304 and the view function's error) carries `Cache-Control: private, no-cache`, and so does the list route's when any resource has views. The answer is the request's own, such as a tenant's declared fields, and a shared cache cannot know what picks the view, so it must not store it. A private cache, such as a browser's, revalidates it on every use, by its `ETag` where it has one, so a client whose user or tenant changed is answered for the new one. A 304 still saves the body while the view's revision holds. The binding adds the header only to a response that has no `Cache-Control`: one the application set before it, such as `private, max-age=60` from a middleware that knows how long a tenant's declarations hold, is kept as it is, on the 304 and the error too, and is then the application's to get right. No `Vary` names the view's headers, since the route cannot know which request headers pick the view. The answers for a resource registered without views carry no `Cache-Control`, which stays the application's.

A resource registered with `quarry.RegisterResourceViews` is served, on both routes, as the request sees it: the document of the view its view function returns for the request's context (`SchemaRegistry.SchemaForContext`), with that view's revision, so a tenant's declared fields are discoverable and a client that cached another view's document sees a new revision. Serve the resource's own routes with the same function (`exchange.WithViews`), so each request is parsed in the view its document describes. A view function's `*core.Error` is answered as its problem; any other error is answered 500 E2121 with the catalog message only, the error, wrapped and matching `quarry.ECodeSchemaViewFailed` through `errors.Is`, going to the binding's reporter alone, since it is the application's and may name what a client should not see. A failing view fails the whole list route.

Each document is encoded once, when the registry builds it, and answered as that JSON text (`exchange.JSONText`): in JSON the binding writes it as it is, with its `Content-Length`; in another encoding the binding encodes it whole before writing any of it. A document that cannot be encoded is answered 500 E2120 with the catalog message only; the encoding error, which names Go types, goes to the reporter alone, matching `quarry.ECodeSchemaEncodingFailed` through `errors.Is`. A `Write` the `ResponseWriter` fails once the status is sent (a body past net/http's buffers going to a client that left, an `http.TimeoutHandler` past its deadline, a middleware writer's own error) reaches the reporter as that error; the status is already sent, so nothing changes for the client. Reporting write failures is best effort: net/http buffers a response of up to about 6 KiB and sends it after the handler returns, so a client that disconnects in that window is not reported. The reporter runs on the request's goroutine and must be safe for concurrent use. Without one, the routes answer the same way and nothing is reported. Every member of the schema document encodes, so E2120 means a defect in quarry or in a `CustomizeSchemas` hook: alert on it, not on write errors.

## Error handling

Every route answers an error quarry codes (`quarry.Coded`) with its problem: its code's status (`exchange.Status`) and `client.Error`. That is a parse error anywhere in the error's chain, and every refusal of the store: a key no row has (E2101), a unique value or key held already (E2093), a reference or check constraint (E2099, E2100), a request that reaches too many rows (E2098). Any other error is the application's, and the route returns it for the binding to hand to the application (`quarryhttp.WithErrorHandler`). An application's own handler answers an error the same way with `exchange.Problem(err)`, which returns the problem answer, or the error itself when quarry does not code it, and sends the answer through its binding (`quarryhttp`'s `Send`). A patch error names the member it is about in `path`, its JSON Pointer, the resource field that pointer's first token names in `details.field`, and, from a JSON Patch, the operation in `index`, counting from 0 (from a batch create, the row; a merge patch's or a replace's refusal has none, since its body holds no operations), so a client binds it to a form field or an operation without reading the message:

```
PATCH /api/products/p01  {"category":"nope"}
422 {"code":"E2077","message":"invalid value for path '/category': value \"nope\" is not one of: electronics, clothing, books, home","path":"/category","details":{"field":"category"}}
```

A `*core.Error` marshalled by a server itself writes the same members. `quarryhttp` encodes the body before writing anything and sends it with its `Content-Length`; middleware that rewrites the body, such as compression, must drop that header, as it must for `http.ServeContent`. A `Details` entry an encoding cannot hold, such as a `NaN` from `strconv.ParseFloat`, is left out: the client still gets the status, code, message and the entries that encode, and the reporter (`quarryhttp.WithReporter`) receives an error matching `quarryhttp.ErrUnencodableDetails` that names each dropped entry and wraps its encoding error. The reporter also receives a `Write` that fails once the status is sent, on the same best-effort terms as the [schema routes](#schema-routes). Without one, both are dropped.

`Send(w, r, exchange.Response{Status: status, Body: v})` answers a handler's own value the same way, in the encoding the request accepts: encoded whole before anything is written, then sent with its `Content-Length`, a failed `Write` going to the reporter. A value that cannot be encoded, and an answer with no HTTP status, go to the error handler with nothing written, for the application to answer as its own failure; streaming a `json.Encoder` into the `ResponseWriter` instead sends the status before the encoder can fail, so the client receives a 200 with a truncated body.

A `*core.Error` means the request is at fault, and nothing else is one, but for the three coded 500s: E2120 and E2121 from the [schema routes](#schema-routes), and E2122, a scope naming a tenant on a resource that declares no tenancy (`quarry.ErrTenantUnbound`, [tenancy](schema-configuration.md#tenancy)). Each is answered with the catalog message alone, and `exchange.Problem` returns the error beside the answer for the binding's reporter, since it is the server's and may name what a client should not learn. What the server supplied and cannot build is a plain error wrapping a sentinel, which quarry does not code, so a route leaves it to the application to log and answer as its own 500: a policy that does not compile (`filter.ErrPolicyInvalid`: a field the resource lacks, an operator or value the field's type does not take, a negated empty group, a membership lookup that does not apply), a policy-scoped relation built without the target's policy (`filter.ErrRelatedPolicyRequired`), a tenant-scoped relation table joined or looked up without a tenant (`filter.ErrRelationTenantRequired`), a relation declared or wired so it cannot be evaluated, such as one resolved outside SQL without a lookup (`filter.ErrRelationUnresolvable`), a missing tenant (`quarry.ErrTenantRequired`), a write's widened scope (`quarry.ErrWriteScope`), a patch schema path with no column (`patch.ErrSQLColumnMissing`), a computed column's expression refusing the dialect, a raw SQL fragment or a hand-built AST that does not build. A request value no provider stores is the request's, refused before any statement runs: an integer above the int64 every provider stores ([integer storage](providers.md#integer-storage)) is E2073 as a filter operand, alone, in a set or in an array's `$contains`, as a typed field whose Go kind cannot hold it is, and E2077 as a patch value; a cursor bound beyond it is E2082, since quarry mints no such cursor. The same integer as a target key is the caller's `quarry.ErrKeyInvalid`, and as `Scope.Tenant` the server's `quarry.ErrTenantInvalid`.

`quarry.Coded(err)` returns the coded error a client is answered with: a `*core.Error` anywhere in the chain, or a store refusal coded as above, which wraps the store's error so `errors.Is` and `errors.As` still find it. `exchange.Status(quarry.Code(pe.Code))` is its status; expose `Code`, `Message`, and appropriate `Details` in the error envelope. `Details` is keyed by `core.DetailField` (`"field"`, the request field a refusal is about, as the request named it: [the field rule](../core/README.md#api-reference)) and `core.DetailParameter` (`"parameter"`, the list parameter). Treat unrelated database/internal errors through your normal server error handling rather than labeling every failure a bad request. Do not leak underlying SQL or credentials through error details. Where quarry's own text names a Go type it writes the type as `gowalker.TypeText` does, an unnamed struct type's fields without their tags, so no tag value (a `description`, a `label`, anything an application keeps there) reaches a message; the module's source is checked for any other way of printing a type. Text quarry wraps from encoding/json or a driver is that library's own and can still print such a type with its tags.

Patch validation can return joined parse errors. `errors.As` returns the first; applications needing all failures traverse the joined errors. An operation reports at most its first 10 failures, and the first carries the total in `details.failures` (`patch.DetailFailureCount`) when there were more. Declared enum/bounds failures expose `patch.ConstraintError{Constraint, Limit}` through each E2077's cause; [patch validation](patches.md#validation) defines the vocabulary and ordering. The application still owns its HTTP envelope and any translation of these typed causes into client details.

`errors.Is(err, filter.ECodeUnknownField)` matches a specific code through wrapping. `quarry.Codes()` returns every `quarry.Code`, sorted; each provides its wire string and default message, and `exchange.Status(code)` its HTTP status, which exchange's routes answer. Each code is defined once, as a row of the `core.Code` table (`core.CodeUnknownField`) holding its message, and `quarry.Codes()` is that table; a status is the transport's, so the grammar packages hold none. `filter.Codes()` and `patch.Codes()` list the codes their grammars raise, and with the verbs' refusals (E2090–E2093, E2096–E2101: `quarry.ECodeConflict` and the others `quarry.Coded` answers), schema discovery's E2078, E2120 and E2121 (`quarry.ECodeSchemaNotFound`, `quarry.ECodeSchemaEncodingFailed`, `quarry.ECodeSchemaViewFailed`) and the contract's E2094, E2095 and E2102 (`exchange.ECodePreconditionFailed`, `exchange.ECodePreconditionRequired`, `exchange.ECodePreferenceRefused`) they are the table; a limit both grammars enforce, such as E2063, is one value. The package imports no application error catalog. Consumers can map these values when registering their own catalog.

### RFC 9457 problem details

The TypeScript SDK also reads RFC 9457 problem documents (`application/problem+json`), so a server whose envelope is one keeps quarry's codes and per-member failures by mapping a `*core.Error` onto it:

| Problem member | From |
|---|---|
| `status` | `exchange.Status(quarry.Code(pe.Code))` |
| `detail` | `Message` |
| `code` (extension) | `Code` |
| `errors` (extension) | One `{"pointer": Path, "detail": Message, "code": Code}` per joined patch failure; `Path` is the member's JSON Pointer |

`type` names the server's own problem type; `about:blank`, with `title` set to the status phrase, is valid when it has none. The SDK takes `ApiError.code` from the `code` extension, else from `type`, and `ApiError.errors` from the `errors` entries ([client errors](../sdk/ts/README.md#errors)).

exchange's routes answer quarry's own body, `client.Error`, for servers that have no envelope. A server that answers RFC 9457 has a problem writer for all its errors, not only quarry's: authentication, not-found and internal failures share its `type` URIs, `instance` and extension members. It serves each route with its binding's `Read`, then `Route.Serve`, and writes an answer whose body is a `client.Error` through that writer with the mapping above, every other answer through the binding's `Send`; a quarry-specific problem writer would answer in a second, inconsistent dialect.

## Error codes

All known codes describe permanent failures and are listed below; retry and catalog classification belong to the consumer. `exchange.Status(code)` answers each code's status, the HTTP column below, so a handler that writes `client.Error` itself needs no table of its own; a code quarry does not define is 422. A code quarry no longer raises is retired, never given to another error: [`testdata/retired_error_codes.json`](../testdata/retired_error_codes.json) lists each with the release that last raised it.

<!-- BEGIN rendered error-codes: edit the code, then go test -tags=unit -run TestDocTables -update -->

| Code | HTTP | Meaning |
|---|---|---|
| E2061 | 422 | Filter cost exceeds `MaxCost` |
| E2062 | 422 | `$in` / `$nin` value is not an array |
| E2063 | 422 | Filter or patch body exceeds `MaxInputSize` (for a patch body read from a request, 1 MiB when `MaxInputSize` is unlimited), or a POST list body exceeds `MaxListBodySize` |
| E2064 | 422 | Patch operation not allowed on the path |
| E2065 | 422 | Sort values at a page boundary too large for a cursor |
| E2066 | 422 | Too many patch operations |
| E2067 | 422 | Malformed or unsupported list parameter, a list parameter given twice, a query string that does not decode, or a query parameter a write route does not read (any but a batch's `id[]`) |
| E2068 | 422 | `test` cannot compile to SQL |
| E2070 | 422 | Patch operation cannot compile to SQL (move, copy, a nested path SQL cannot address, a native array's element other than an `add` at its end, `array_append` on a document, or what the dialect refuses to write, test or compare) |
| E2071 | 422 | Unknown filter field |
| E2072 | 422 | Operator not allowed |
| E2073 | 422 | Value does not fit the field |
| E2074 | 422 | `MaxDepth` exceeded |
| E2075 | 422 | Invalid JSON Patch operation or pointer |
| E2076 | 422 | Patch path not in the schema |
| E2077 | 422 | Patch value invalid |
| E2078 | 404 | Schema not found |
| E2079 | 422 | Sort field not allowed |
| E2081 | 422 | Too many sort fields |
| E2082 | 422 | Invalid cursor |
| E2083 | 422 | Invalid relation |
| E2084 | 422 | Patch path forbidden by policy |
| E2085 | 422 | Patch value violates policy, or a created row the scope's policy does not admit (`Index`: the first) |
| E2086 | 422 | Invalid JSON — a member named twice, invalid UTF-8 or data after the document included — or malformed `$and` / `$or` / `$not` |
| E2087 | 422 | Value not in the enum |
| E2088 | 422 | Array or document exceeds `MaxArraySize` |
| E2089 | 422 | Too many filter conditions |
| E2090 | 422 | A create body leaves out a member it must name: a `quarry:"required"` field, or a key column under `ClientKeys`; a replace body leaves out a `required` member, or one whose field holds no NULL and declares no default |
| E2091 | 422 | A create body names a member a create does not take from a client: a server, read-only, tenant, lifecycle or computed field, or the key under `GeneratedKeys` or `DatabaseKeys`; a replace body names a member the resource stores no column of |
| E2092 | 409 | A replace body carries a member the replace does not write (the key, the tenant, a lifecycle, `create`, `server`, computed or read-only field) with a value other than the stored one; nothing is written |
| E2093 | 409 | A write the key or a declared `Unique` refuses: the value is held by another row; `details.key` or `details.constraint` names which, and `Index` the batch row (`quarry.ErrConflict`) |
| E2094 | 412 | `If-Match` names no tag the row has, or `If-None-Match: *` names a row that exists; nothing is written ([conditional requests](../exchange/README.md#conditional-requests)) |
| E2095 | 428 | A one-row replace, patch or delete without `If-Match` on routes built with `exchange.RequirePreconditions` |
| E2096 | 422 | A create batch of more rows than its `MaxRows` (`WriteLimits`); also matches `quarry.ErrTooManyRows` |
| E2097 | 422 | Two rows of a create batch share a key, or the values of a declared `Unique` (NULLs distinct); `details.rows` names both |
| E2098 | 422 | An update, delete or restore that reaches more rows than its `MaxRows` (`WriteLimits`), refused before anything is written; also matches `quarry.ErrTooManyRows` |
| E2099 | 409 | A reference refuses the write, the schema's foreign key's on a SQL provider and the memory provider's own: a delete a has-many's `Restrict` or a belongs-to refuses, or a row naming a related row that does not exist or is another tenant's ([references](writes.md#references)); the constraint is not named |
| E2100 | 422 | A check constraint refuses the row; the constraint is not named |
| E2101 | 404 | The scope reaches no row with this key: none is stored, it is outside the scope, or no key column holds the text; in a batch, a `failed` entry |
| E2102 | 400 | `Prefer: handling=strict` with a preference the route does not apply; `details.tokens` names them ([preferences](../exchange/README.md#preferences)) |
| E2112 | 400 | Invalid geo coordinates or box |
| E2113 | 400 | Invalid geo distance |
| E2114 | 400 | Invalid geo polygon |
| E2115 | 400 | Geo operator or shape not supported by the dialect |
| E2116 | 400 | Invalid UUID |
| E2117 | 422 | `move`, `copy` or `test` on a relation path, refused by `BuildPatchSQL` when a hand-built schema allows it; a generated schema allows none of them, so the parser refuses them as E2064 |
| E2118 | 422 | Relation patch value is not a set of keys: an `add` or `remove` naming none, or a null key (a value that is not a list, or a key of the wrong type, is E2077) |
| E2119 | 422 | Relation patch exceeds its maximum: more keys in one relation operation than `PatchSchema.MaxRelationValues`; `Details` holds `count` and `limit` |
| E2120 | 500 | A schema discovery handler could not encode its document |
| E2121 | 500 | A schema discovery handler's view function failed (`quarry.RegisterResourceViews`) |
| E2122 | 500 | A scope names a tenant on a resource that declares neither `quarry.TenantColumn` nor `quarry.Global` (`quarry.ErrTenantUnbound`): the server's configuration, answered with the catalog message alone and the error going to the binding's reporter |

<!-- END rendered error-codes -->

`quarry.Error` and `core.Error` name the same type. `ErrorCode()` and `ErrorMessage()` support structural error introspection without a framework dependency; `errors.Is(err, filter.ECodeUnknownField)` holds through wrapping, and the original cause remains reachable.

See [the TypeScript client](../sdk/ts/README.md#errors) for `ApiError` and client-side schema-validation errors.
