# quarry/quarryhttp

Quarry's `net/http` binding. It mounts the routes [`quarry/exchange`](../exchange/README.md) builds on a router (`Mount`), and, for a handler an application writes itself, reads one request into exchange's values and sends exchange's answer (`Read`, `Send`). It owns the bytes: the encodings a client sends and accepts (JSON, and any codec added with `WithCodec`), what writes JSON (`WithJSONEncoder`), each answer encoded before anything is written and sent with its `Content-Length`. What an answer says — its status, its contract header fields, its document — is exchange's.

## Quick Start

```go
binding, err := quarryhttp.New(
	quarryhttp.WithQueryDiscovery(),
	quarryhttp.WithCodec(msgpack.Codec), // github.com/ashtonian/pkg/httpx/codec/msgpack
	quarryhttp.WithErrorHandler(s.fail),
	quarryhttp.WithReporter(s.responseFailed),
)
// …
routes, err := exchange.Routes(products, scopeOf)
// …
err = binding.Mount(mux, "/api/products", routes)
// …
schemas, err := exchange.SchemaRoutes(registry)
// …
err = binding.Mount(mux, "/api", schemas)
```

The error handler answers what no route answers: the scope function's error, the database's verdict on the request's transaction, and a failure no request is to blame for. It reads the database's verdict first, then why work stopped from the request's context, which carries the request's deadline. The order matters: a COMMIT settles past the request's deadline and its client's leaving (the provider's `settle_timeout`), so a commit whose outcome is unknown often ends after the deadline, and answering it as a timeout invites a client to repeat a write that may have been applied:

```go
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	clientLeft := errors.Is(ctx.Err(), context.Canceled) // no one reads an answer
	switch {
	case errors.Is(err, errUnauthenticated):
		s.send(w, r, http.StatusUnauthorized, client.Error{Code: "E4010", Message: "authentication required"})
	case errors.Is(err, quarry.ErrCommitUnknown):
		s.log.ErrorContext(ctx, "commit outcome unknown", slog.Any("error", err))
		if !clientLeft {
			s.send(w, r, http.StatusInternalServerError, client.Error{Code: "E5002", Message: "the commit may have been applied; read before sending the request again"})
		}
	case errors.Is(err, quarry.ErrSerialization):
		s.log.WarnContext(ctx, "transaction aborted to keep transactions serializable", slog.Any("error", err))
		if !clientLeft {
			w.Header().Set("Retry-After", "1")
			s.send(w, r, http.StatusServiceUnavailable, client.Error{Code: "E5005", Message: "nothing was kept; send the request again"})
		}
	case clientLeft:
		s.log.DebugContext(ctx, "request cancelled", slog.Any("error", err))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.log.WarnContext(ctx, "request deadline exceeded", slog.Any("error", err))
		s.send(w, r, http.StatusGatewayTimeout, client.Error{Code: "E5004", Message: "the request did not finish within its deadline"})
	case isBodyReadError(err): // *quarry.BodyReadError: the client sent less than it declared
		s.log.WarnContext(ctx, "reading request body", slog.Any("error", err))
		s.send(w, r, http.StatusBadRequest, client.Error{Code: "E4001", Message: "the request body was not received whole"})
	default:
		s.log.ErrorContext(ctx, "request failed", slog.Any("error", err))
		s.send(w, r, http.StatusInternalServerError, client.Error{Code: "E5001", Message: "internal error"})
	}
}

func (s *server) send(w http.ResponseWriter, r *http.Request, status int, body any) {
	s.binding.Send(w, r, exchange.Response{Status: status, Body: body})
}
```

Put the request's deadline on its context (`r.WithContext`) before the binding's handler runs, so every query runs under it; the [server example](../examples/server) does this for every route, and is a complete server built this way.

## Configuration

`quarryhttp` reads no environment. `New` takes `...Option`; a binding holds its codecs and hooks and is safe for concurrent use.

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithCodec(c)` | `Codec` | none: JSON alone | Adds an encoding beside JSON ([encodings](#encodings)). `New` rejects missing, wildcard or overlapping media types, including JSON and derived patch types |
| `WithJSONEncoder(enc)` | `JSONEncoder` | `encoding/json`, as `json.Encoder` writes a value | Writes every answer sent in JSON, problems included ([another JSON encoder](#another-json-encoder)). `New` refuses nil |
| `WithQueryDiscovery()` | `Option` | off | Register collection `OPTIONS` for [QUERY discovery](#query-discovery) |
| `WithErrorHandler(fn)` | `func(http.ResponseWriter, *http.Request, error)` | 500 with no body | Answers what no route answers: an error a route leaves to the application (its scope function's, a failure no request is to blame for), a body read that failed (`*quarry.BodyReadError`), and an answer that does not encode in JSON or has no status. `fn` writes the whole response |
| `WithReporter(fn)` | `func(*http.Request, error)` | none: dropped, the answers are the same | Reports what an answer could not carry: a problem's details that do not encode (`ErrUnencodableDetails`), an answer a codec refused, sent in another encoding ([encodings](#encodings); `ErrCodecRefused`), a server failure a route answered without disclosing it (a schema document that does not encode, 500 E2120; a view function that failed, 500 E2121; a tenant on a resource that declares no tenancy, 500 E2122), and a `Write` that fails once the status is sent. It runs on the request's goroutine, so it must be safe for concurrent use |

The limits a request is read under are the routes': each `exchange.Route` states its `BodyLimit` from the resource's (`core.WithMaxListBodySize`, `core.WithMaxInputSize`; [parser options](../docs/schema-configuration.md#parser-and-generator-options)).

## Encodings

JSON is always spoken. `WithCodec` adds another encoding, whose `Codec` carries the JSON data model: `Encode` writes what `encoding/json` writes for a value (its members, field masks, `json:"-"` and `MarshalJSON` alike), and `Decode` into a `*json.RawMessage` gives a document's JSON text. `httpx/codec/msgpack`'s `Codec` is one; quarry imports no codec.

- **Requests.** A body whose `Content-Type` is a codec's media type is read whole, to one byte past the route's `BodyLimit` (E2063 past it, measured on the bytes that arrived), and carried to JSON text, which the route reads as it reads JSON; a body that does not decode is E2086. A codec of type `application/x` also carries the patch media types: `application/merge-patch+x` is read as `application/merge-patch+json`, and `application/json-patch+x` as `application/json-patch+json`. A body of any other type, JSON's among them, is passed to the route as it arrived, for the route to read in the type it names or to refuse (415 E2123); an empty body is passed with the type its request names. A 415's `Accept`, and its `Accept-Patch` or `Accept-Post`, list the route's types and then each codec's type that carries to one of them ([body media types](../docs/http-errors.md#body-media-types)). A codec body that could not be read to its end reaches the route as a body whose read fails, so the route reports it as it reports a JSON body's (`*quarry.BodyReadError`).
- **Answers.** An answer is written in the encoding the request's `Accept` prefers (RFC 9110 §12.5.1): the most specific matching range sets each encoding's quality. Media parameters must match the response. More matching parameters win at equal type specificity. JSON wins a quality tie. When none match, QUERY pages return 406. Other answers fall back to JSON. QUERY always varies on `Accept`, as does every answer when codecs are enabled.
- **Answers a codec refuses.** An encoding may hold fewer values than JSON, and an untyped document may hold any of JSON's. `httpx/codec/msgpack` writes an integer within 64 bits exactly and a decimal as the nearest float64, and refuses an integer beyond 64 bits (`123456789012345678901234567890`), one written with a fraction or exponent that no float64 holds (`9007199254740993.0`), and a number beyond float64's range (`1e400`). A codec whose `Encode` fails is passed over for that answer, which is then in the encoding `Accept` prefers of the others, or in JSON when it accepts none: the same status, `ETag` and `Vary`, with the `Content-Type` of the encoding it is in. So one such row does not fail a page that holds it, and a write that was stored is not answered as a failure. A QUERY whose `Accept` leaves only codecs that refuse the page is 406, as for an `Accept` that names no encoding at all. A client that accepts a codec reads each answer by its `Content-Type`. Each refusal goes to the reporter as `ErrCodecRefused`, naming the codec and its reason. An answer that JSON does not encode either goes to the error handler.
- **Holding a codec to the contract.** `exchangetest.Check` replays recorded exchanges through a binding in a codec and compares each answer with the recorded JSON, numbers digit for digit; quarry runs it for every recorded exchange through quarryhttp with a second encoding. A codec that encodes Go values as they are (field names, `json:"-"` fields) fails it.

### Another JSON encoder

Answers in JSON are written by `encoding/json`. `WithJSONEncoder(enc)` has another library write them, `Encode(v)` returning the body as it is sent. It must write the JSON `encoding/json` writes: the same members under the same names, `json:"-"`, `omitempty` and field masks alike, each type's own `MarshalJSON` called, every number's digits kept. White space, the order of a map's members and which characters are escaped are its own. A schema document is JSON text already and is sent as it is; a codec's answers are the codec's.

Before deploying one:

1. **Hold it to recorded answers.** No check at startup can tell that an encoder writes every type an application answers with as `encoding/json` does. Record exchanges of the application's own routes through the default encoder (`exchangetest.Record`), and replay them through a binding built with the new one (`exchangetest.Check`): [`json_library_integration_test.go`](../examples/server/json_library_integration_test.go) does so with `github.com/goccy/go-json`.
2. **Measure it on the application's routes.** A get's row (`quarry.Row`) and a masked list's items (`quarry.Partial`) write themselves with `encoding/json`, whichever encoder calls them, so there a library that is faster on plain structs can be slower. An unmasked list's items are the application's own rows.

A row's and a schema document's `ETag` stay as they are: a tag names a state, not the bytes of an answer ([rowtag](../exchange/rowtag/README.md)). A [QUERY](../docs/http-errors.md#http-query) page's tag hashes the bytes sent, so a change of encoder changes it, and an encoder that orders a map's members anew each time gives a page no tag that matches. Request bodies are read by the resource's decoder, a setting of its own ([another JSON library](../docs/schema-configuration.md#another-json-library)).

## QUERY discovery

`WithQueryDiscovery()` lets `Mount` register `OPTIONS` on [QUERY](../docs/http-errors.md#http-query) collections unless the route table supplies it. `Allow` lists the mounted collection methods, including HEAD for GET. ServeMux also lists them on 405. `Accept-Query` on OPTIONS, QUERY results and QUERY media refusals lists JSON and the enabled codecs. A codec needs a concrete media type.

Leave discovery off when the application handles OPTIONS, including catch-all preflights. If you enable discovery, handle browser preflights in middleware before routing and authentication. The binding sets no CORS policy.

## API Reference

- `New(opts ...Option) (*Binding, error)` — the binding of the options given.
- `(*Binding).Mount(router Router, path string, routes []exchange.Route) error` — registers each route on `router` as `"METHOD path/route.Path"` (`"PATCH /api/stock/{warehouse_id}/{sku}"`), each answered by `Handler`. `path` is the collection's (`"/api/devices"`) or where the schema routes sit (`"/api"`, or `""` for the root); a path that is neither `""` nor absolute, or ends in `/`, is refused, and a pattern that conflicts with one the router holds panics, as `ServeMux.Handle` does. A `GET` route answers `HEAD` too, as `ServeMux` routes it.
- `(*Binding).Handler(route exchange.Route) http.Handler` — `Read`, then `route.Serve`, then `Send`. A request `Read` or the route refuses is answered with its problem; an error the route leaves to the application goes to the error handler; a server failure the route answered goes to the reporter beside its answer.
- `(*Binding).Read(r *http.Request, route exchange.Route) (exchange.Request, error)` — `r` as exchange reads it: the method; the collection's path, `r`'s escaped path less the route's own segments; the path parameters (`r.PathValue`), as `ServeMux` unescaped them; the query decoded whole or refused as E2067 (`exchange.ParseQuery`); the header fields; and, for a route that reads a body, the body as JSON text ([encodings](#encodings)). A route parameter with no path value is `ErrNoPathValue`.
- `(*Binding).Send(w http.ResponseWriter, r *http.Request, res exchange.Response)` — writes `res`: its header fields, then its status, then its body in the encoding `r` prefers of those that carry it ([encodings](#encodings)), with its `Content-Type` and `Content-Length`. The body is encoded before a header field is set or anything is written; JSON text already (`exchange.JSONText`, a schema document) is written as it is in JSON, its length known. Header fields add to what the application set before: `Vary`'s values join its own, and a `Cache-Control` it set is kept. A problem whose details do not encode is answered without them and reported; any other body that does not encode in JSON, and an answer with no HTTP status, goes to the error handler with nothing written and the header as the application left it: its answer carries no `ETag`, `Location`, `Vary` or `Cache-Control` of the one that failed.
- `Codec` — `ContentType`, `Encode`, `Decode`: `httpx.Codec`'s shape.
- `Router` — `Handle(pattern string, handler http.Handler)`; `*http.ServeMux` is one.
- `JSONEncoder` — `Encode`: what writes answers in JSON ([another JSON encoder](#another-json-encoder)).
- `Option`, `WithCodec`, `WithJSONEncoder`, `WithQueryDiscovery`, `WithErrorHandler`, `WithReporter` — [configuration](#configuration).
- `ErrNoPathValue` — a request whose route holds no value for a route parameter: a handler registered on a pattern without the route's wildcards, or a router that matched an empty segment. Behind `Mount` it never happens, so there it is a server defect.
- `ErrUnencodableDetails` — reported for a problem's details left out of its answer.

The cost of a request through the binding, on an Apple M2 Max (`go test -tags=unit -bench . ./quarry/quarryhttp`, each request starting with no response header): a schema document 0.54 µs and 9 allocations, the conditional GET answered 304 0.55 µs and 8, the list of every document 0.62 µs and 13 (`BenchmarkSchemaRoutes`) — the header field values `net/http` allocates, the request's path parameters and query, and the boxed answer; a 100-item page of eight members 54 µs and 406 allocations (`BenchmarkSendPage`), all but a handful of them `encoding/json` encoding the items.

## External Dependencies

None at runtime: `net/http`, the quarry module and `gowalker` (type text in errors). A codec and another JSON encoder are the application's.

## Build, Run, Test

```sh
make test-quarry-unit   # includes go test -tags=unit ./quarry/quarryhttp
```

The tests are unit tests over `httptest`; they need no database. The binding is also held to every recorded exchange of `testdata/sdk_wire.json`, in JSON and in a second encoding, on SQLite, PostgreSQL and CockroachDB (`go test -tags=integration -run TestCorpus/SDKWire ./quarry/quarrysql`).

## Operations

- **What reaches the error handler** is the application's to answer and log. A `*quarry.BodyReadError` is a client that sent less than it declared, or left: answer it 400 and log it at `WARN`. A request whose context was cancelled has no one reading the answer. Anything else from a route is a failure no request is to blame for: log it at `ERROR`.
- **What reaches the reporter.** `ErrCodecRefused` is an answer a client asked for in a codec and got in another encoding, since the codec's holds no such number: the client was answered, unless it was a QUERY that accepts nothing else (406). A row that causes it causes it on every read: find it by the request's path and store the number as a string, or in a field of a type the codec holds. `ErrUnencodableDetails`, or a 500 E2120, is a defect in this server (a `Details` value, or a schema document type, that does not encode): alert on it. A 500 E2121 wraps the error a view function returned (`quarry.RegisterResourceViews`), such as a tenant's field declarations that did not load: alert on its rate. A 500 E2122 is `quarry.ErrTenantUnbound`, naming a resource that declares neither `TenantColumn` nor `Global` under a scope with a tenant: a deployment defect, so alert on any. A failed `Write` means the client left or a middleware writer failed; the status was already sent, so nothing changed for the client. Log it at `WARN`.
- **Reporting a failed write is best effort.** `net/http` buffers a response of up to about 6 KiB and sends it after the handler returns, so a client that disconnects in that window is not reported.
- **A 500 with no body** is an error no handler answered: the binding has no `WithErrorHandler`. Add one.
- **`quarryhttp: encoding <type>`** in the error handler is a row or page JSON has no text for: an infinite or `NaN` float in a column, or a field type whose `MarshalJSON` fails. Every read that reaches the row fails so, and a write that answers with it was stored: read the row in the database before sending the write again, then correct the value.
- **`Content-Length` is always set.** Middleware that rewrites the body, such as compression, must drop that header, as it must for `http.ServeContent`.
- **A client in a codec's encoding gets 422 E2063 for a body a JSON client may send**: the limit is measured on the bytes that arrived, and an encoding can be larger than JSON. Raise the resource's limit, or have the client send JSON.
- **A client gets JSON though it asked for a codec**: check its `Accept` names the codec's media type exactly, and that the binding was built with that codec (`WithCodec`).
- **A codec answer differs from the JSON one** (a member missing, a number rounded): the codec does not carry the JSON data model. Hold it to the recorded exchanges with `exchangetest.Check`.
- **An answer in JSON changed shape after `WithJSONEncoder`** (a member renamed, missing or present where it was omitted, a number rounded): the encoder does not write what `encoding/json` does for that type. Remove the option, then hold the encoder to exchanges that answer with the type ([another JSON encoder](#another-json-encoder)).
- **A plain-text 404 from `ServeMux` on an item URL** means the path has another number of segments than the key has columns; check the client sends a value per key column, each escaped on its own.
- **`ErrNoPathValue` from `Read`** means a handler serves a route on a pattern that lacks one of its wildcards: register the route through `Mount`.

## Security

`Read` passes only the route's path values, the decoded query, the header and the body; every value is the route's to validate, and exchange's routes refuse any text a key column cannot hold before a statement binds it. A body is never read past the route's limit plus one byte. The error handler's default answer is 500 with no body, since an error may name what a client should not learn; a problem body describes the request, never the database. Nothing here authenticates or authorizes: the routes' scope function does. A route cannot set a header field outside the contract (`exchange.ResponseHeader`), so `Content-Type`, `Content-Length` and the transfer fields are the binding's alone.

## Code Map

| File | Responsibility |
|------|----------------|
| `quarryhttp.go` | `Codec`, `JSONEncoder`, `Router`, `Option`, `WithCodec`, `WithJSONEncoder`, `WithQueryDiscovery`, `WithErrorHandler`, `WithReporter`, `New`, `Binding`: a codec's media types, the patch types it carries, the default error answer |
| `mount.go` | `Mount`, `Handler`: routes registered in `ServeMux` syntax, each request read, served and sent |
| `read.go` | `Read`, `ErrNoPathValue`: path values, the query, the collection's path, a codec's body carried to JSON text, a failed read passed to the route |
| `send.go` | `Send`, `ErrUnencodableDetails`: the contract's header fields over the application's, the encoding `Accept` prefers (`exchange.Negotiate`), JSON text written as it is, problems without the details that do not encode |
| `mount_test.go` | `Mount` patterns and refusals; `Handler` reading each part of a request and answering each outcome |
| `send_test.go` | `Send`: problems and their `Content-Length`, details that do not encode, failed writes, what goes to the error handler, the header merge, the configured JSON encoder, codec refusals |
| `codec_test.go` | Encodings: bodies carried to JSON text and patch media types, other types passed as they are, `Accept` negotiation, a codec body's failed read reaching the route as a `*quarry.BodyReadError` |
| `schema_test.go` | The schema routes through the binding: documents, 404 E2078, a codec's client, write errors, views and their revisions, 304, `Cache-Control`, a view function that fails |
| `bench_test.go` | `BenchmarkSendPage`, `BenchmarkSchemaRoutes` |
| `provider_test.go` | The provider the tests' resources compile for |

## Dependencies

- *Imports*: `quarry/exchange`, `quarry/client`, `quarry/core`, `quarry/filter`, `quarry/internal/httpjson`, `gowalker`, standard library
- *Imported by*: `quarry/examples/server`, the corpus (`internal/corpus`)
- *Package boundary*: the quarry module

## References

- [exchange](../exchange/README.md) · [Package overview](../README.md) · [HTTP and errors](../docs/http-errors.md) · RFC 9110 §12.5.1 (Accept)
