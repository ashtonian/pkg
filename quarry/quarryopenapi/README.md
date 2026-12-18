# quarry/quarryopenapi

Quarry's HTTP routes as an [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.1) document. `Build` reads the route tables an application mounts ([`exchange.Routes`](../exchange/README.md), `exchange.SchemaRoutes`) and the schema documents its registry holds, and returns a `Document` describing every route: its parameters, request bodies, answers, header fields and the problem codes each status answers. A client generator, a gateway or a validator reads the contract from it without quarry's SDKs. `Handler` serves it.

The document is read from the same tables the routes serve, never restated by hand: a route the table holds is described, and a route the document describes is one the table holds. Its Schema Objects are JSON Schema draft 2020-12, OpenAPI 3.1's dialect.

## Quick Start

```go
info := quarryopenapi.Info{Title: "Catalog API", Version: "1"}
doc, err := quarryopenapi.Build(info, registry,
	quarryopenapi.Resource("/api/products", products, productRoutes),
	quarryopenapi.Schemas("/api", schemaRoutes),
	quarryopenapi.Refusals(
		quarryopenapi.Refusal{Status: http.StatusUnauthorized, Code: "E4010", Message: "authentication required"},
		quarryopenapi.Refusal{Status: http.StatusInternalServerError, Code: "E5001", Message: "internal error"},
	),
)
// …
doc.Components.SecuritySchemes = map[string]*quarryopenapi.SecurityScheme{
	"bearer": {Type: "http", Scheme: "bearer"},
}
doc.Security = []quarryopenapi.SecurityRequirement{{"bearer": {}}}
openAPI, err := quarryopenapi.Handler(doc)
// …
mux.Handle("GET /openapi.json", openAPI)
```

`productRoutes` and `schemaRoutes` are the tables the application mounts (`quarryhttp.Binding.Mount`) at the same paths, and `registry` holds every described resource's schema document and every relation target's. The [server example](../examples/server/README.md#openapi) serves its document this way, validates every exchange of its integration tests against it, and generates a Go client from it with oapi-codegen.

## Configuration

`quarryopenapi` reads no environment. `Build(info, reg, parts...)` takes:

| Input | Type | Default | Description |
|-------|------|---------|-------------|
| `info` | `Info` | required | The document's `info`: `Title` and `Version` are required (`ErrBuild` otherwise); `Summary` and `Description` optional |
| `reg` | `*quarry.SchemaRegistry` | required | Holds the schema document of every resource a `Resource` part names and of every relation's target, whose filter a relation's condition refers to. A resource registered with views (`quarry.RegisterResourceViews`) is described open: its filter admits members the base document does not declare, and its `sort`, `facets` and `fields` parameters any name |
| `Resource(path, res, routes, opts...)` | `Part` | none | `res`'s routes as `exchange.Routes` built them, mounted at `path`. Each resource is described once |
| `Named(name)` | `ResourceOption` | the row type's name, or the table's when the type has none an identifier holds | The stem of the resource's component names and operation IDs: `Product`, `ProductFilter`, `listProduct`. `Build` rejects duplicate component names and operation IDs. Use `Named` to give one resource a different stem |
| `Schemas(path, routes)` | `Part` | none | The schema routes as `exchange.SchemaRoutes` built them, mounted at `path`. At most once |
| `Refusals(refusals...)` | `Part` | none | The application's own refusals, which every described operation may answer beside quarry's: what its error handler and middleware answer (authentication, a body read that failed, a deadline, an internal error). Each `Refusal` is a `Status` from 400 to 599, a `Code` of `E` and four digits, a `Message` for the documentation and the `Headers` it sends (`WWW-Authenticate`, `Retry-After`) |

`Handler(doc)` encodes the document once; it takes no options.

## What the document describes

The default OpenAPI 3.1.1 document declares `QUERY` in `x-oai-additionalOperations.QUERY`. Call `doc.UseOpenAPI32()` before serving to emit the native `query` field in OpenAPI 3.2.0 and serve it with `Content-Type: application/vnd.oai.openapi+json;version=3.2`. Both use the same list body and page schemas as POST and GET. Generators that ignore extensions can still use `POST {collection}/query`.

- **Operations.** One per route, tagged with the resource's table. Operation IDs are the verb and the resource's name: `listProduct`, `httpQueryProduct`, `queryProduct`, `getProduct`, `createProduct`, `replaceProduct`, `updateProduct`, `updateManyProduct`, `deleteProduct`, `deleteManyProduct`, `restoreProduct`, and `listSchemas`, `getSchema`.
- **Parameters.** An item route's key columns as path parameters, in key order. A list's query: `filter` (a JSON filter, `content: application/json` holding `<Name>Filter`), every flat filter parameter a field's declared operators give (`price_gte`, `category_in`, from `filter.FlatParam`), `sort`, `cursor`, `page_size` (its default the resource's), `include_total` (an enum of the schema document's `list.totals`, its description stating `list.totals_up_to` where the resource bounds a total's count), `include_deleted` where the schema document keeps deleted rows (`list.deleted_rows`), `facets`, `fields`, and `include`/`expand` where the resource declares relations that take them. A create's `on_conflict` (an enum of `$key` and the declared unique constraints) and `resolution`; a batch's `id[]`. `Prefer` on every route. `If-None-Match` on a get and a list, and `If-Match` on a one-row route when the routes tag rows (`Route.Tagged`), required where the route requires a precondition (`Route.RequiresPrecondition`).
- **Bodies.** A create takes `<Name>Create` or `<Name>CreateBatch` (at most the resource's `write.max_rows`); a replace `<Name>Replace`, its held members admitted. Each states the schema document's `create` or `replace` section: a member it requires among the object's `required`, its constraints and its `default`, and a typed document's members as that section states them (`members`), at any depth, through a list's `items` and a map's `additionalProperties`, by the member's Go type where the row type is known and by the document alone where it is not; an update `application/merge-patch+json` (`<Name>MergePatch`) or `application/json-patch+json` (`<Name>JSONPatch`, each operation on a path that takes it); a query `<Name>ListBody`.
- **Answers.** A page (`<Name>Page`: `items` of `<Name>Row`, `page_info` with its cursors, `total_count` and the flags `total_count_estimated` and `total_count_at_least`, `facets` keyed by facetable field, and `_relations` and `_expanded` where the resource's relations take includes and expansions); a row; `<Name>Created`, `<Name>Updated`, `<Name>Deleted` with their batch `failed` entries; 204 and 304 where `Prefer: return=minimal` and `If-None-Match` give them; `ETag`, `Location`, `Preference-Applied` and `Vary` where the route sends them.
- **Refusals.** Each status a route answers, from quarry's codes (`exchange.Status`) and the application's `Refusals`, is a component response named for the verb and status (`Create409`, `Get404`) that the routes of that verb share. Its body is the shared `Problem` with `code` narrowed to the status's codes, which the response's description lists with their messages. `Code` enumerates every quarry code. A route that reads a body answers a body in another media type 415 E2123, whose response states the fields exchange lists the accepted types in: `Accept`, and `Accept-Patch` for a patch or `Accept-Post` for a create or a list query.
- **Components.** Per resource: `<Name>` (the read shape, every member optional since a field mask may leave any out, with the `x-quarry` extension), `<Name>Row`, `<Name>Page`, `<Name>Filter`, `<Name>ListBody`, `<Name>Create`, `<Name>CreateBatch`, `<Name>Replace`, `<Name>MergePatch`, `<Name>JSONPatch`, `<Name>Created`, `<Name>Updated`, `<Name>Deleted`. A relation's target not itself a part gets its read shape and filter, named for its table (`Suppliers`, `SuppliersFilter`). Shared: `Problem`, `Code`, `Failure`, `PageInfo`, `FacetBucket`, `CreateIndexes`, `SchemaDocument`, `SchemaList`, and a component of each section type the schema document holds, named for its type in package `client` below `SchemaDocument` (`SchemaDocument.BodyFieldSchema`, `SchemaDocument.ValueSchema`): each is described once and referred to wherever the document holds it, a typed document's `members`, `element` and `values` included, so a member is described at every depth. A generator names their types for them (`SchemaDocumentValueSchema`).
- **Null.** In an answer, a pointer, slice or map may be null unless its member's `omitempty` or `omitzero` leaves a nil out; that member is optional and never null. The options differ, and the document follows `encoding/json`: `omitempty` leaves out every nil, and an empty slice or map too, while `omitzero` writes an empty one as `[]` or `{}` and asks the type's `IsZero` method where it has one. In a body each of them may be null, since decoding reads null into it, and a merge patch keeps null for the members that take it.
- **`x-quarry`.** What JSON Schema cannot state about a resource rides on its read shape: `resource` (the table), `schema` (the path the schema routes serve its native document at), `key` (the key's columns in path order), `facetable` (the native document's facetable fields, none on a resource that serves no facets, as the list then takes no `facets` parameter), `searchable`, and `relations`, each with its `kind`, `target`, `includable`, `expandable` and `expand_limit`.

### Where the document says less than the server

- **JSON only.** The document describes the JSON encoding. A codec a binding adds (`quarryhttp.WithCodec`, MessagePack) carries the same data model but is not described.
- **Problems are `application/json`,** quarry's `client.Error`, not RFC 9457 `application/problem+json`.
- **Path parameters are strings.** A key column's text, which the route parses as its column's type (`Resource.ParseKey`); text the column cannot hold is a 404, as it names no row.
- **`page_size` has no maximum.** The server clamps a larger page size to the list's maximum (the resource's, or the one `exchange.WithListOptions` bounds it to) rather than refusing it, and the description says so. The default is the route's (`exchange.Route.PageSize`).
- **Read shapes require no member,** since a field mask may drop any.
- **A view resource is open.** Its filter, `sort`, `facets` and `fields` admit what a request's view may declare, which no static document can enumerate; its schema document (`getSchema`) states the view a request sees.
- **Filter semantics beyond shape.** The filter schema states each field's operators and operand shapes; limits counted across the whole filter (conditions, depth, cost) are the server's and refused with their codes.
- **A patch's member rules.** A merge patch and a JSON Patch write a typed document's members whole only where the column holds no document, or at an object or an element a JSON Patch sets, which no body schema can tell from the stored row: `<Name>MergePatch` admits any document there, and the schema document's `patch` section states the rules such a write holds its members to. A field a patch may not clear (`required:"patch"`, marked `required` in the `patch` section) takes no `null` in `<Name>MergePatch`.

## API Reference

- `Build(info Info, reg *quarry.SchemaRegistry, parts ...Part) (*Document, error)` — the document of `parts`. Refused, wrapping `ErrBuild`: an `Info` without a title or version, a nil registry, a part not made by `Resource`, `Schemas` or `Refusals`, a resource mounted twice, a route no table of exchange's holds, a component name two resources share, a resource or relation target the registry lacks, a refusal outside 400 to 599 or whose code is not `E` and four digits, and two routes of one verb that would answer a status with different codes.
- `Resource[T](path string, res *quarry.Resource[T], routes []exchange.Route, opts ...ResourceOption) Part`, `Named(name string) ResourceOption`, `Schemas(path string, routes []exchange.Route) Part`, `Refusals(refusals ...Refusal) Part`, `Part`, `Refusal{Status, Code, Message, Headers}` — [configuration](#configuration).
- `Handler(doc *Document) (http.Handler, error)` — serves `doc` encoded once: `GET` and `HEAD` answered in the document’s media type with an `ETag` (the first 16 bytes of the encoding's SHA-256, base64url), 304 to an `If-None-Match` naming it, 412 to an `If-Match` that does not; any other method is 405 with `Allow: GET, HEAD`. A document that does not encode is refused here, never at request time.
- `Document`, `Info`, `Server`, `Tag`, `SecurityRequirement`, `PathItem`, `Operation`, `Parameter`, `RequestBody`, `MediaType`, `Response`, `Header`, `Components`, `SecurityScheme`, `Schema`, `Types` — the OpenAPI 3.1 objects, to extend before serving: the application adds its own paths, servers, security schemes and requirements. Each decodes as well as encodes; `Operation` and `Schema` keep their specification extensions (`x-`). A `Response` with `Ref` set is a reference to a component response.
- `Boolean(b bool) *Schema`, `RefTo(name string) *Schema` — a boolean schema, and a reference to the component schema `name`.
- `Version` (`3.1.1`), `DocumentMediaType` (`application/vnd.oai.openapi+json;version=3.1`), `ErrBuild`.

## External Dependencies

None at runtime: the quarry module, `gowalker` and the standard library. The tests validate documents with `github.com/santhosh-tekuri/jsonschema/v6` against the OpenAPI Initiative's published OAS 3.1 schemas, vendored in `testdata/oas3.1` as published at their `$id`s (`https://spec.openapis.org/oas/3.1/schema/2026-11-05`, `schema-base/2026-11-05`, `dialect/2024-11-10`, `meta/2024-11-10`) under the Apache License 2.0 of the [OpenAPI Specification repository](https://github.com/OAI/OpenAPI-Specification). A newer published revision replaces the files in the same change that updates their names.

## Build, Run, Test

```sh
go test -tags=unit ./quarry/quarryopenapi                 # documents, handler, refusals and each route's codes, body and filter schemas
go test -tags=integration ./quarry/quarryopenapi          # the SDK wire fixture's document
go test -tags=integration -run TestWireDocument ./quarry/quarryopenapi -update   # rewrite testdata/sdk_wire_openapi.json
```

The unit tests hold every built document to the OAS 3.1 schema and its JSON Schema dialect, hold each kind of route's codes (`routes.go`) to what its routes answer, and hold the body and filter schemas to quarry's conformance corpora: every body and filter the parsers accept validates, and every one they refuse for its shape does not. The integration test renders the document of the routes `testdata/sdk_wire.json` was recorded through to `testdata/sdk_wire_openapi.json`; the [server example](../examples/server/README.md#openapi) replays every recorded exchange against that document with an independent validator (libopenapi-validator), validates each exchange of its own integration tests against the document it serves, and fails when its generated client (`make quarry-openapi-client-check`) is stale.

## Operations

- **`Build` runs once, at startup.** Build the document beside the routes, from the same tables, and fail startup on its error: an error is a defect in the wiring (a resource missing from the registry, two resources with one name), never a request's.
- **A client generator produced types that do not match the answers**: check the document was built from the tables the server mounts, at the paths it mounts them. A route mounted under another path than its `Resource` part names is described at the wrong path.
- **A refusal code a client sees is missing from the document**: the application's error handler or middleware answered it. Add it with `Refusals`.
- **`TestRouteKinds_DocumentEveryCodeTheirRoutesRaise` fails**: a route answered a code its kind's list in `routes.go` (`routeKind.codes`) lacks, or the list names a code no request in `routes_test.go` provokes. Add the code to the list with the request that provokes it, or remove it; a code a route answers only once it has read rows is stated there with why, since the test's providers hold none.
- **`Build` refuses with "answers N with other codes than another … route"**: two routes of one verb disagree on a status's codes, which the shared response component cannot describe. This is a defect in quarry's code tables; report it.
- **Clients refetch the document**: they should send `If-None-Match` with the `ETag`; the handler answers 304. The tag changes only when the encoded document does.
- **A validator refuses an answer of a resource with views**: check the resource is registered with `quarry.RegisterResourceViews`, which `Build` reads to describe it open.

## Security

The document describes the API's shape, not its data: no row, tenant or credential is in it. It does list every route, parameter, field, relation and error code the described resources serve, so serve it where that disclosure is acceptable; a server that mounts it without authentication (as the example does) publishes the API's surface to anyone who can reach it. Field-level hiding is the resources': a field the schema document does not expose is absent from this one too. The application states its own security schemes and requirements (`Components.SecuritySchemes`, `Document.Security`); `Build` states none.

## Code Map

| File | Responsibility |
|------|----------------|
| `doc.go` | The package documentation |
| `openapi.go` | `Document`, `UseOpenAPI32` and the OpenAPI objects, their encoding and decoding, `Boolean`, `RefTo`, `Version` |
| `build.go` | `Build`, `Part`, `Resource`, `Named`, `Schemas`, `Refusals`, `Refusal`, `ErrBuild`: parts read, components named, paths joined |
| `routes.go` | Each route's kind from exchange's table, its operation ID, and the quarry codes it answers |
| `operations.go` | Each operation: parameters, bodies, answers, header fields, and its refusals as shared component responses |
| `components.go` | The shared components and each resource's: read shape and `x-quarry`, row, page, bodies, patches, answers |
| `filter.go` | The filter grammar as JSON Schema: each field's operators and operands, logical and relation conditions, array elements, geo operands |
| `values.go` | A schema document field's value as JSON Schema: scalar types, quoted numbers, decimals, documents, arrays |
| `shapes.go` | A row type's members as JSON Schema, from its Go types, and the schema document's types as a component each |
| `handler.go` | `Handler`, `DocumentMediaType`: the document served with its `ETag` |
| `oas_test.go` | Validation against the OAS 3.1 schema and dialect in `testdata/oas3.1` |
| `document_test.go` | Every route described, refusals and their statuses, the application's refusals, what `Build` refuses, `Handler` |
| `routes_test.go` | Each kind of route's codes held to what its routes answer, each code provoked through a route |
| `bodies_test.go` | Body schemas held to the create, replace and patch conformance corpora |
| `filter_test.go` | Filter schemas held to the filter conformance corpus |
| `shapes_test.go` | Where a shape admits null, and the schema document's components held to its golden document at every depth |
| `wire_integration_test.go` | The SDK wire fixture's document, `testdata/sdk_wire_openapi.json` |
| `testdata/oas3.1/` | The OpenAPI Initiative's OAS 3.1 schema, base schema, dialect and meta-schema |

## Dependencies

- *Imports*: `quarry`, `quarry/exchange`, `quarry/client`, `quarry/core`, `quarry/filter`, `quarry/patch`, `gowalker`, standard library
- *Imported by*: `quarry/examples/server`
- *Package boundary*: the quarry module

## References

- [exchange](../exchange/README.md) · [quarryhttp](../quarryhttp/README.md) · [Package overview](../README.md) · [HTTP and errors](../docs/http-errors.md) · [OpenAPI 3.1.1](https://spec.openapis.org/oas/v3.1.1) · [JSON Schema 2020-12](https://json-schema.org/draft/2020-12)
