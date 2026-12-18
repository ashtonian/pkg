# quarry/client/quarryclient

## Overview

The Go resource client of a quarry server: it sends the requests [`quarry/client`](../README.md) builds and decodes their answers, over an `*http.Client` built with [`httpx`](../../../httpx/README.md). A generated Go SDK emits a resource's row, create, merge-patch and catalog types and binds the resource to a `Client`; everything between a typed call and the server's answer is here, once, instead of in every SDK.

A `Client` serves the routes quarry defines for a collection ([exchange](../../exchange/README.md#routes)):

- a list (a GET with the query, or the same request as a JSON body, by POST or QUERY, once the URL would pass `Config.MaxURLLength`), a walk over its pages, and its facets;
- a get of one row with its includes, mask and expansions, and its `ETag`;
- a create of one row or of a batch, a replace, a merge patch or JSON Patch of one row or of a batch, a delete of one row or of a batch, and a restore;
- the resource's schema document.

A write of one row holds to the `IfMatch` it is given, the `ETag` a get or a write of the row answered, so it never writes over a state its caller did not read. `Do` sends any other route, one the application serves beside quarry's (an action) or one of quarry's with a header field the methods do not send (a `Prefer`), through the same transport, encoding and error decoding, with the header fields the call names (`Call.Header`).

It is a module of its own, `github.com/ashtonian/pkg/quarry/client/quarryclient`, released with quarry at its version and requiring `quarry/client` at that version, the released `httpx`, and nothing of the quarry server: a program that imports it links the client's wire types, httpx's transports and httpx's two dependencies (`github.com/sony/gobreaker/v2`, `golang.org/x/time`), and no quarry server package. Its tests replay the exchanges quarry records from its handlers, and the [example server](../../examples/server/README.md) drives it on every provider ([Testing](#testing)).

## Quick start

Requires Go 1.27 or later. Install with `go get github.com/ashtonian/pkg/quarry/client/quarryclient@latest`.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/client/quarryclient"
)

// Device is a row of the devices resource.
type Device struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// DeviceCreate is the devices resource's create body: the key and the
// required member, and a member the create may leave to its default.
type DeviceCreate struct {
	ID      string                `json:"id"`
	Name    string                `json:"name"`
	Enabled client.Nullable[bool] `json:"enabled,omitzero"`
}

// DevicePatch is the devices resource's merge patch: a member per patchable
// path, absent unless set.
type DevicePatch struct {
	Name    client.Nullable[string] `json:"name,omitzero"`
	Enabled client.Nullable[bool]   `json:"enabled,omitzero"`
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	cfg := quarryclient.Config{BaseURL: "https://api.example.com/api", MaxURLLength: 4096}

	// The transport carries the credentials, retries and deadlines.
	var lifecycle httpx.Lifecycle
	defer lifecycle.Close()
	httpClient, err := httpx.NewClient(
		httpx.WithLifecycle(&lifecycle),
		httpx.WithAuth(cfg.BaseURL, httpx.NewBearerTokenProvider(os.Getenv("API_TOKEN"))),
		httpx.WithRetry(httpx.WithMaxAttempts(3)),
		httpx.WithTimeout(10*time.Second),
	)
	if err != nil {
		return err
	}
	api, err := quarryclient.NewAPI(cfg, httpClient)
	if err != nil {
		return err
	}
	devices, err := quarryclient.NewClient[Device, DeviceCreate, DevicePatch](api, "devices")
	if err != nil {
		return err
	}

	// The resource's catalog, usually generated from its schema document:
	// handles that build conditions of a Device.
	name, enabled := client.NewSortableText[Device]("name"), client.NewField[Device, bool]("enabled")

	// GET /api/devices?…, a page at a time, following each page's cursor.
	params := client.ListParams[Device]{
		Filter:   client.And(enabled.Eq(true), name.Like("pump-%")),
		Sort:     client.Sort[Device]{name.Asc()},
		PageSize: 50,
	}
	for page, err := range devices.Pages(ctx, params) {
		if err != nil {
			return err
		}
		for _, d := range page.Items {
			fmt.Println(d.ID, d.Name)
		}
	}

	// POST /api/devices with {"id":"d1","name":"pump-1"}.
	made, err := devices.Create(ctx, DeviceCreate{ID: "d1", Name: "pump-1"})
	if errors.Is(err, client.CodeConflict) {
		return fmt.Errorf("d1 exists already: %w", err)
	}
	if err != nil {
		return err
	}
	fmt.Println(made.Location)

	// GET /api/devices/d1, then PUT it back renamed, only if no one wrote it
	// since (If-Match).
	d, err := devices.Get(ctx, quarryclient.Key{"d1"}, client.GetParams{})
	if err != nil {
		return err
	}
	d.Item.Name = "pump-7"
	_, err = devices.Replace(ctx, quarryclient.Key{"d1"}, d.Item, quarryclient.IfMatch(d.ETag))
	if errors.Is(err, client.CodePreconditionFailed) {
		return fmt.Errorf("d1 changed since it was read: %w", err)
	}

	// PATCH /api/devices/d1 with {"enabled":false}.
	answer, err := devices.Patch(ctx, quarryclient.Key{"d1"}, DevicePatch{Enabled: client.Set(false)})
	refused, ok := errors.AsType[*client.Error](err)
	if ok {
		return fmt.Errorf("HTTP %d, code %s: %s", refused.Status, refused.Code, refused.Message)
	}
	if err != nil {
		return err
	}
	fmt.Println(answer.Updated)
	return nil
}
```

## Routes

A collection's path is below `Config.BaseURL`: `NewClient(api, "devices")`, or `"tenants/t1/work-orders"` for a nested one. The schema routes are below `Config.SchemaPrefix` under the same base, beside the collections when it is empty.

| Call | Request | Answer |
|---|---|---|
| `Client.List` | `GET {collection}?{ListParams.Values}`; once that URL is longer than `Config.MaxURLLength`, `ListParams.Body` as `application/json` by `Config.ListBodyMethod`: `POST {collection}/query`, declared safe to replay (`httpx.WithReplaySafe`) since it reads as the GET does, or `QUERY {collection}`, safe by its method ([large lists](#large-lists)) | `client.Page[T]` |
| `Client.ListInto[U]` | As `List` | `client.Page[U]`: the items decoded into `U`, a projection such as a field mask's |
| `Client.Pages` | `List`, then `List` again with each page's `end_cursor` as the cursor while `has_next_page` is true | `iter.Seq2[client.Page[T], error]` |
| `Client.PagesInto[U]` | As `Pages` | `iter.Seq2[client.Page[U], error]` |
| `Client.Facets` | `List` of `{facets, filter, search, include_deleted}` with `NoRows` (`page_size=0`), sent as `List` sends it | `client.FacetsAnswer` |
| `Client.Get` | `GET {collection}/{client.ItemPath(key…)}?{GetParams.Values}` | `client.Row[T]`, its `ETag` from the answer's |
| `Client.Create` | `POST {collection}`, the create body as `application/json` | `client.CreateAnswer[T]`, its `ETag` and `Location` from the answer's |
| `Client.CreateMany` | `POST {collection}`, the bodies as a JSON array | `client.CreateAnswer[T]`, the rows in the request's order |
| `Client.Create` or `CreateMany` with `OnConflict(target, Merge\|Skip)` | `POST {collection}?on_conflict={target}&resolution=merge\|skip` | `client.CreateAnswer[T]` with `Updated`, `Existing` and `Indexes`; one row's `ETag`, and its `Location` only when created |
| `Client.Replace` | `PUT {collection}/{client.ItemPath(key…)}`, the row as `application/json` | `client.PatchAnswer[T]`, its `ETag` |
| `Client.Patch` | `PATCH {collection}/{client.ItemPath(key…)}`, the merge patch as `application/json` | `client.PatchAnswer[T]`, its `ETag` |
| `Client.PatchOps` | The same path, the JSON Patch as `application/json-patch+json` | `client.PatchAnswer[T]`, its `ETag` |
| `Client.PatchMany` | `PATCH {collection}?id[]=…&id[]=…`, the merge patch as `application/json` | `client.PatchAnswer[T]`, its `Failed` the ids that updated no row |
| `Client.PatchManyOps` | The same query, the JSON Patch as `application/json-patch+json` | `client.PatchAnswer[T]` |
| `Client.Delete` | `DELETE {collection}/{client.ItemPath(key…)}` | `client.DeleteAnswer[T]` |
| `Client.DeleteMany` | `DELETE {collection}?id[]=…&id[]=…` | `client.DeleteAnswer[T]`, its `Failed` the ids that reached no row |
| `Client.Restore` | `POST {collection}/{client.ItemPath(key…)}/restore` | `client.PatchAnswer[T]`, its `ETag` |
| `Client.Schema` | `GET {SchemaPrefix}/schemas/{schema name}` | `client.Schema` |
| `API.Schemas` | `GET {SchemaPrefix}/schemas` | `client.SchemaList` |
| `Client.Do` | Any method to `Call.Path` below the collection, or below a row when the key is not nil; `Call.Query`; `Call.Header`; `Call.Body` as `application/json` | Decoded into `out`; `out` nil reads no body |
| `API.Do` | Any method to `Call.Path` below the base URL | As `Client.Do` |

`Replace`, `Patch`, `PatchOps` and `Delete` take `IfMatch(etag)`, which sends `If-Match` with the tag as the server sent it: the write is made only while the row holds that state, and is refused 412 (`client.CodePreconditionFailed`) with nothing written otherwise; `IfMatch("*")` asserts only that the row exists. Given more than once it names several states, any of which the write holds to. A server that requires preconditions (`exchange.RequirePreconditions`) answers a write without one 428 (`client.CodePreconditionRequired`). A row read from routes that tag no rows has no `ETag`, and `IfMatch("")` is `ErrNoETag` before anything is sent. `Restore` takes none: a deleted row is outside every read, so no tag a client holds names its state.

`Replace` sends `T` whole, as a get answers it: read the row whole, not under a field mask, since a member the type holds is written as it holds it and one the body leaves out is reset. A row type holding a member the service fills, which no column stores, cannot be sent whole: the server refuses the member (`client.CodeMemberNotWritable`), so such a resource is replaced through `Do` with a body of its own.

Every request carries `Accept: application/json, application/problem+json`: a 2xx answer is JSON, and a refused request's answer is quarry's error body or an RFC 9457 problem document. A merge patch travels as `application/json`, which quarry's patch route reads as a merge patch beside `application/merge-patch+json` (`Resource.ParsePatchRequest`), as the TypeScript SDK sends it and quarry records it. A key value is one path segment, escaped on its own: `Key{"w1", "a/b"}` is `{collection}/w1/a%2Fb`. A batch's ids (`PatchMany`, `DeleteMany`) travel as `id[]` parameters in the URL whatever `Config.MaxURLLength` says, as the route has no body form for them, and each id is the value of a key of one column; a batch of no ids, or a `CreateMany` of no rows, is refused before anything is sent. The schema name is the path's last segment unless `WithSchemaName` names it, for a collection served under a path other than its registry name.

A list's includes and expansions (`ListParams.Include`, `Expand`, `ExpandFields`) travel with its other parameters, in the query or the body, naming the same names on either: an element listing names apart by commas is those names, as the query's reading has it ([`ListParams`](../README.md)). The page answers them in `Relations`, `Truncated` and `Expanded`: `page.Relations[relation][owner]` names an item's related keys, and `client.ExpandedRows[U](page, relation)` decodes the expanded rows by those keys into `U`, the target's row type or a narrower one for the relation's mask. A get's (`GetParams`) come back on the row: `row.Relations[relation]` and `client.ExpandedRowsOf[U](row.Expanded, relation)`.

`Client.Schema` reads the whole document on each call and keeps none, so it sends no `If-None-Match`; a caller that caches documents keys them by `Resource` and `Revision`. A server whose grammar differs per request (quarry's `RegisterResourceViews`) answers the document of the view the request picks, by what the `*http.Client`'s transport sends (its credentials, a tenant header), and parses the same client's lists against that view.

`Pages` sends nothing until its first iteration. Each range over the sequence it returns is a walk of its own from the cursor it was given, so the sequence can be ranged again, and from several goroutines at once. A walk ends after a failed call, when the loop breaks, and at the last page, and it fails with a `*ResponseError` rather than loop when a page says it has a next page but gives no `end_cursor`, or gives back the cursor it was asked with.

A number an `any` receives in an answer, a row's `map[string]any` among them, is a `json.Number` of the digits the server sent ([Numbers in an answer](../README.md#numbers-in-an-answer)), in what `Do` decodes for the application's own routes too. Sent back, it is the same number.

### Large lists

Proxies and load balancers cap URL length, commonly at 8 or 16 KB, below what a filter may hold. Past `Config.MaxURLLength` a list, a page of a walk or a facets request is its JSON body instead, by `Config.ListBodyMethod`:

- `POST {collection}/query`, the default, passes what passes any POST.
- `QUERY {collection}` is safe and idempotent by its method, so httpx's `RetryTransport` sends it again as it does a GET. Every proxy on the way must pass the method and its body, so try it on your deployment first ([HTTP QUERY](../../docs/http-errors.md#http-query)).

Each answers the page the GET does, and a cursor from one continues on another, so a walk may change transports between its pages. A QUERY that is refused, a 405 or 501 included, is the call's error: the client does not send it again as a POST.

net/http follows a 301 or 302 to a QUERY with a GET that has no body, which would list every row. The client follows a QUERY's redirect by `httpx.CheckQueryRedirect` instead, whether the `*http.Client` was built by httpx or not: a 301, 302, 307 or 308 to the same origin gets the QUERY with its body, a 303 is read by GET, and a redirect to another origin is returned as the call's `*client.Error`. A `CheckRedirect` of the caller's own is kept; one that lets net/http drop the body makes the call a `*ResponseError`.

## Errors

| Error | When | Match with |
|---|---|---|
| `*client.Error` | The server answered a status outside 2xx: its status and quarry's error body, or the RFC 9457 problem document a server whose envelope is one answers, with its `Problem` and `FieldErrors` and its code from the `code` extension (`client.DecodeErrorResponse`; relative problem URIs resolve against the URL that answered, without its query); or only the status when the body is neither (a proxy, a load balancer). With no `Status`, nothing was sent: `quarry/client` refused a list for no rows as the server would (`Facets` of no field, or `client.ListParams.NoRows` beside a parameter that shapes rows), with the server's code and parameter. The writes' codes: `CodeNotFound` (404, a key the scope reaches no row with), `CodeConflict` (409, a key or a unique value another row holds; `Details["constraint"]` names a declared constraint), `CodePreconditionFailed` (412), `CodePreconditionRequired` (428), `CodeRequiredMember` and `CodeMemberNotWritable` (a create or replace body the resource refuses), `CodeStoredValueDiffers` (a replace changing a member it does not write), `CodeTooManyCreateRows` and `CodeDuplicateBatchRows` (a batch create; `Index` names the row) | `errors.As`; its code with `errors.Is(err, client.CodeUnknownField)` |
| `*ResponseError` | A 2xx answer the call cannot read: no body where it reads one (a 204 included), a body past `Config.MaxResponseBytes` (its `Err` is `httpx.ErrResponseTooLarge`), a body that is not JSON, a document without the members the call reads (a page's `items` and `page_info.has_next_page`, a patch answer's `updated`, a facets answer's `facets` object, a schema list's `schemas`), one that does not decode into the call's type, or a walk whose cursors would not advance | `errors.As`; the cause with `errors.Is` / `errors.As` on its `Err` |
| `*SchemaResourceError` | The schema route answered the document of another resource than the one asked for: `WithSchemaName` or `Config.SchemaPrefix` points at another route | `errors.As` |
| `*client.SchemaVersionError` | A schema document in a format version `quarry/client` does not read, inside a `*ResponseError` | `errors.As` |
| `client.ErrKeyValue`, the filter and operation errors | What `quarry/client` refuses to build (`client.Cond.Err`, `client.Operation.Err`, a key value with no path text); nothing is sent | `errors.Is` |
| `ErrNoETag` | `IfMatch("")`: the row was read from routes that tag no rows; nothing is sent | `errors.Is` |
| The transport's error | The `*http.Client` failed the request: a dial or TLS failure, the context's deadline, an httpx layer's error (`httpx.ErrCircuitOpen`, `httpx.ErrRateLimited`) | `errors.Is` |

Every error names the call's method and URL without its query: the query holds filter and search text, and the URL errors of `net/http` that would repeat it are unwrapped to their cause.

## For generated SDKs

A generator emits, per resource, the types [`quarry/client`'s generator notes](../README.md#for-generated-sdks) list (the catalog, the row type, the merge-patch struct and the key's columns) and a binding over this module:

- **A create struct** per resource, from the schema document's `create` section: a member per entry, a `required` one (the key's members among them when `key_source` is `client`) as its value, every other one a `client.Nullable` tagged `omitzero`, so a member left out takes its `default`; under `client_or_generated` the key's members are such, a create that leaves them out taking the key the server makes. A typed document's `members` say the same of the document's own members on a create, at any depth: one marked `required` the create refuses to leave out, and one with a `default` takes it when left out.
- **A constructor** per resource: `quarryclient.NewClient[Row, RowCreate, RowPatch](api, path)`, with `WithSchemaName` when the collection's path does not end in its registry name.
- **Typed calls** that forward to the `Client`: `List`, `Pages`, `Facets`, and `ListInto` and `PagesInto` where the SDK offers a projection of the row, `Get`, `Create` and `CreateMany` (with their `CreateOption`s), `Replace`, `Patch`, `PatchMany`, `PatchOps`, `PatchManyOps`, `Delete`, `DeleteMany`, `Restore` and `Schema`, keyed by `Key` in the schema document's `key` order, for the verbs the schema document's `operations` lists.
- **Typed expansions**: for each relation the schema document marks `expandable`, a reader of a page's rows over `client.ExpandedRows`, typed by the target resource's row type, or by a narrower type when the SDK offers the relation's mask (`ExpandFields`).
- **The application's routes** through `Client.Do` and `API.Do`, which keeps their encoding, error decoding and transport the same as quarry's.

The SDK takes the `Config` and `*http.Client` from its caller, so the application keeps the base URL in its configuration and the credentials, retries and limits in its transport.

## API reference

- `Config` — where the API is and how much of an answer a call reads
- `API`, `NewAPI` — the server's API on an `*http.Client`; `API.Schemas`, `API.Do`
- `Client[T, C, P]`, `NewClient`, `ClientOption`, `WithSchemaName` — one collection of `T`'s rows; `Client.List`, `Client.Pages`, `Client.Facets`, `Client.Schema`, `Client.Do`
- `Client.ListInto`, `Client.PagesInto` — a list of `T`'s rows, its conditions and sort `T`'s, with the items decoded into another type
- `Client.Get` — one row, with its includes, mask and expansions (`client.GetParams`), and its `ETag`
- `Client.Create`, `Client.CreateMany`, `Client.Replace`, `Client.Delete`, `Client.DeleteMany`, `Client.Restore` — the writes of one row or a batch
- `Client.Patch`, `Client.PatchOps`, `Client.PatchMany`, `Client.PatchManyOps` — merge patches and JSON Patch documents, of one row or a batch
- `WriteOption`, `IfMatch`, `ErrNoETag` — a one-row write's precondition
- `CreateOption`, `OnConflict`, `KeyConflict`, `Resolution` (`Merge`, `Skip`), `ErrConflictTarget` — a create that writes a row that conflicts on the key or a declared unique constraint (`client.Schema.Unique`) into the existing row, each member it names whole, or leaves it; an empty target or another resolution is `ErrConflictTarget` before anything is sent. The server refuses an undeclared target or `Merge` on a resource that serves no update (`client.CodeInvalidListParam`), a target that reaches past the tenant (`client.CodeConflictTargetUnscoped`) and one holding a column it fills (`client.CodeConflictTargetFilled`)
- `Key` — a row's key, a value per key column
- `FacetParams[T]` — what a facets request of `T`'s rows counts
- `Call`, `ErrCallHeader` — a request `Do` sends: its path, query, header fields and body; a `Header` naming `Accept` or `Content-Type`, which the call sets itself, is refused
- `ResponseError`, `SchemaResourceError` — a 2xx answer the call cannot read, and a schema document of another resource

| Option | Default | Effect |
|---|---|---|
| `WithSchemaName(name)` | The collection path's last segment, unescaped | The registry name `Schema` asks the schema route for and checks the document against; one path segment |

## Configuration

`Config` carries the tags [`pkg/config`](../../../config/README.md) reads, so an application loads it with the rest of its settings, from files, the environment and Kong flags ([`config/kongprovider`](../../../config/kongprovider/README.md)): `API quarryclient.Config \`koanf:"api"\`` in its settings struct is the `api.*` keys below. A zero member is its default, so a `Config` built in code needs only `BaseURL`.

| Key | Type | Default | Description |
|---|---|---|---|
| `base_url` | string | required | The quarry server's API: an `http` or `https` origin and path prefix (`https://api.example.com/api`), with no query, fragment or credentials; every collection's path is below it |
| `schema_prefix` | string | `""` | Path below `base_url` of the schema routes (`{prefix}/schemas/{name}`, `{prefix}/schemas`); empty, they are beside the collections |
| `max_url_length` | int | `0` | Longest list URL, in bytes, sent as a GET; a longer list is sent as a JSON body by `list_body_method`. `0` sends every list as a GET, `1` every list as a body |
| `list_body_method` | string | `POST` | Method of a list past `max_url_length`: `POST`, to `{collection}/query`, or `QUERY` ([RFC 10008](https://www.rfc-editor.org/rfc/rfc10008.html)), to the collection itself; `exchange.Routes` serves both. It has no effect while `max_url_length` is `0` |
| `max_response_bytes` | int64 | `10485760` | Largest answer body a call reads, error bodies included; `0` is `httpx.DefaultMaxResponseBytes` (10 MiB) |

`NewAPI` refuses a nil `*http.Client`, a base URL that is not an absolute `http` or `https` URL or that holds credentials, a query or a fragment, a schema prefix with a query, a fragment, an empty segment, a `.` or `..` segment (spelt with dots or escaped, `%2e`) or a control character, a list body method other than `POST` and `QUERY`, and a negative bound. The timeouts, retries, connection limits, credentials, metrics and logging are the `*http.Client`'s ([`httpx`](../../../httpx/README.md)); a call's context bounds it as well.

## External dependencies

- [`github.com/ashtonian/pkg/quarry/client`](../README.md), at this module's version: the request builders and answer types. The two release together, and release-please moves the requirement as it releases them.
- [`github.com/ashtonian/pkg/httpx`](../../../httpx/README.md) v0.8.0: bounded body reads (`httpx.ReadAtMost`, `httpx.DrainAndClose`), the replay declaration of the list POST (`httpx.WithReplaySafe`), the redirects of a QUERY (`httpx.CheckQueryRedirect`), and the transports the caller builds its `*http.Client` with; through it `github.com/sony/gobreaker/v2` and `golang.org/x/time`.

httpx is required at its released version, not the working tree: inside the repository's Go workspace the build uses the workspace's copy, and the release check builds the module against the released one, so a use of an httpx API not yet released fails there. The release check archives `quarry/client` from the working tree beside this module, as the two are released. The tests use the standard library alone, since a test dependency would be listed in every consumer's module graph.

## Build, run and test

From this module directory:

```sh
GOWORK=off go test -tags=unit -race -count=1 ./...
GOWORK=off go vet -tags=unit ./...
GOWORK=off go mod tidy -diff
```

From the repository root, `make test-quarry-client` runs this module's tests with `quarry/client`'s in the workspace, never from the test cache, which checks no file outside a test's module, such as the `../../testdata` these tests read. `make quarryclient-release-check` installs a candidate module ZIP into a fresh consumer without the workspace, resolving `quarry/client` and `httpx` at the versions `go.mod` requires; it runs the tests, checks that no module beyond these and httpx's two dependencies supplies a package the client links and that the quarry server module is not in the module graph, builds the quick start above and checks `go.mod` is tidy. `make quarry-example-check` runs the example server's tests, this client's among them.

## Testing

- `wire_test.go` replays `../../testdata/sdk_wire.json`, the exchanges quarry records from its handlers on every engine, as a server: each request the client sends must be a recorded one (method, escaped path, query, content type and JSON body), and each recorded answer decodes into the call's type. It walks the recorded pages through `Pages`, sends each recorded list (a page with its total, one under a field mask, the second page of a walk, one with expansions, facets alone) by GET, POST and QUERY and reads the page the GET reads, patches a row of a composite key, reads the facets, the schemas and the recorded refusals, and, through a transport that sends the recorded view header, the view's schema document and a list on its declared path. It decodes the expanded rows with `client.ExpandedRows`. It sends the recorded reads and writes of one row through the typed methods (a get, masked and of a missing row; creates of one row, of a batch and of a key held already; a replace under the create's `ETag` and under that tag once stale; deletes of one row and of a batch; a restore), each answer with the `ETag` and `Location` the method reads. A request matches only with the headers the recording names as it names them. Every recorded exchange is sent at least once but the conditional GET, which the client never sends. A module ZIP does not carry quarry's testdata, so outside the repository the test skips.
- `client_test.go` holds the client to what no recorded exchange shows: `../../testdata/schema_document.json`, the document quarry records with every member set, read whole through `Client.Schema`, the member rules of each section among it; `IfMatch`'s header and `ErrNoETag`, empty batches, the configuration `NewAPI` refuses, answers that are not the call's (no body, not JSON, the wrong shape, past the bound, another resource's schema document, an unknown schema version), refused requests with and without quarry's body and as an RFC 9457 problem (its code, field errors, the `Accept` field asking for it, and its type resolved without the request's query), walks whose cursors would not advance, what is refused before anything is sent (among it every path of `../../testdata/request_paths.json`, which `Do` sends below the base URL, a collection and a row as the file says or refuses, as the TypeScript SDK's `request` does), the patch bodies and content types, `Do`'s requests, a call ending with its context, the bound past which a list is a body, by each method, its retry behind httpx's `RetryTransport`, where a create is sent once.
- `../../examples/server/client_integration_test.go` drives the client against the example server on SQLite, PostgreSQL and CockroachDB: page walks and facets over the three transports, a cursor of each continued on the others, merge patches and JSON Patches of a row and a batch, the schema routes, coded errors, `Do`, and `Config` loaded through `pkg/config`.

## Operations

The module logs nothing and keeps no state beyond its configuration; a `Client` and an `API` are safe for concurrent use, as the `*http.Client` is. Retries are the transport's: httpx's `RetryTransport` retries the GETs, PUTs and DELETEs, a list's QUERY, and its POST to `{collection}/query`, which the client declares safe to replay; it sends a create, a patch and a restore once, as POST and PATCH, unless the caller's transport opts every request in (`httpx.WithRetryNonIdempotent`). Metrics, logs and traces of each request come from the `*http.Client` (httpx's `WithMetrics` and `WithLogging` hooks). When a call fails:

- `*client.Error` with a code: the server refused the request ([error catalog](../../docs/http-errors.md#error-codes)). A 422 names the field or operator; compare the request with the server's schema document (`Client.Schema`).
- `*client.Error` without a code: the body was neither quarry's nor a coded problem. Its `Status` is the proxy's, load balancer's or handler's; check `BaseURL` and the route. A `Problem` on it is an `about:blank` problem without a `code` extension: the server's problem writer does not map quarry's codes ([RFC 9457 problem details](../../docs/http-errors.md#rfc-9457-problem-details)).
- `*ResponseError`, "the body is not JSON" or a member missing: the URL reached something other than a quarry route. Check `BaseURL`, `SchemaPrefix` and the collection path; its `URL` is the one sent.
- A 405 or 501 without a code on a long list alone: something on the way does not take QUERY. Set `list_body_method` to `POST`.
- `*ResponseError`, "a 301 redirect was followed as a GET without the QUERY's body": the `*http.Client`'s `CheckRedirect` let net/http change the request. Point `BaseURL` at the address redirected to, or call `httpx.CheckQueryRedirect` in that policy.
- `*ResponseError` wrapping `httpx.ErrResponseTooLarge`: lower the page size, narrow a field mask, or raise `max_response_bytes`.
- `*SchemaResourceError`: the schema route answered another resource; set `WithSchemaName` to the registry name, or fix `SchemaPrefix`.
- "a path has no \"..\" segment" (or `"."`, or their escape, `%2e`) from `NewAPI`, `NewClient` or `Do`: a proxy, router or browser would resolve the segment and send the request to another path (`items/../admin` is `/admin`). A dynamic segment that may be one cannot be sent below a path; `url.PathEscape` leaves dots as they are.
- "a path holds no control character" from `NewAPI`, `NewClient` or `Do`: the path text carries a raw byte below 0x20 or 0x7f, often a newline from configuration or input read with its line ending. Trim it, or escape a segment that holds one with `url.PathEscape`.
- A `*ResponseError` from `Pages` about the cursor: the server's keyset pagination is broken; the walk stopped instead of repeating a page.
- A context deadline or an httpx error (`httpx.ErrCircuitOpen`, `httpx.ErrRateLimited`): the transport stopped the request; see httpx's [failure handling](../../../httpx/README.md#failure-handling-and-failover).

## Security

Credentials are the transport's: `httpx.WithAuth` binds a provider to the API's origin, so they never travel to another host on a redirect. `NewAPI` refuses credentials in the base URL, since every error naming the URL would repeat them. Errors name a request's URL without its query, which holds filter and search text, whether the request failed to be built or to be sent: the `*url.Error` net/http returns, which repeats the whole URL, is replaced by the error it wraps. Every answer body is read through `httpx.ReadAtMost` to `max_response_bytes`, an error body included, and a call that reads no answer drains at most 64 KiB before closing it. Values are encoded with encoding/json and query parameters with `net/url`, and each key value is escaped as one path segment, so a value never changes a request's structure; a collection path, `SchemaPrefix` or `Call.Path` with a query, a fragment, a `.` or `..` segment, spelt with dots or escaped (`%2e`), or an ASCII control character is refused before anything is sent, as the TypeScript SDK refuses the same paths, and a control character must be escaped (`%0A`). The server validates every request; this module's refusals are a convenience, not a control. Do not show a `*client.Error`'s `Message` or `Details` to end users as-is.

## Code map

| File | Responsibility |
|------|----------------|
| `doc.go` | Package overview |
| `api.go` | `Config`, `API`, `NewAPI`, `Call`, `ErrCallHeader`, `API.Do`, `API.Schemas`: the base URL, its validation, sending a request and reading its answer within the bound |
| `client.go` | `Client`, `NewClient`, `ClientOption`, `WithSchemaName`, `FacetParams`: lists, by URL or by body, and their projections (`ListInto`, `PagesInto`), the page walk, facets, the schema document, `Client.Do` |
| `write.go` | `Client.Get`, `Client.Create`, `Client.CreateMany`, `Client.Replace`, `Client.Delete`, `Client.DeleteMany`, `Client.Restore`, `WriteOption`, `IfMatch`, `ErrNoETag`, `CreateOption`, `OnConflict`, `KeyConflict`, `Resolution`, `ErrConflictTarget`: a row's reads and writes, their preconditions, a create's conflict handling and the header fields their answers carry |
| `patch.go` | `Key`, `Client.Patch`, `Client.PatchOps`, `Client.PatchMany`, `Client.PatchManyOps`: a row's or a batch's merge patch or JSON Patch; the `id[]` query of a batch |
| `shape.go` | The members each answer must hold before it decodes: a row, a page, a create, patch or delete answer, a facets answer, a schema list |
| `errors.go` | `ResponseError`, `SchemaResourceError` |
| `../../../tools/check-quarryclient-release.sh` | The candidate archive in a fresh consumer against the released requirements: module graph, linked modules, tests, the quick start and tidiness |

## References

- [quarry/client](../README.md) · [httpx](../../../httpx/README.md) · [HTTP contract and errors](../../docs/http-errors.md) · [Client integration](../../docs/integrations.md#go-client) · [TypeScript SDK server contract](../../sdk/ts/README.md#server-contract)

## License

[MIT](LICENSE).
