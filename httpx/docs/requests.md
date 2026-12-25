# Requests and responses

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md)

## Use standard requests and responses

Transport composition does not change the request API. Create requests with
`http.NewRequestWithContext`, set normal headers, and call `client.Do`:

```go
req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
if err != nil {
	return err
}
resp, err := client.Do(req)
if err != nil {
	return err
}
defer func() { _ = resp.Body.Close() }()
if resp.StatusCode != http.StatusOK {
	err = fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
	return err
}
body, err := httpx.ReadAtMost(resp.Body, 1<<20)
```

A nil error does not mean HTTP success. Handle the status codes your
application accepts, then read bytes, call your own decoder, or stream the
body. `ReadAtMost` is an optional bounded reader: it returns
`ErrResponseTooLarge` rather than treating a prefix as a complete value.
Transport layers do not impose a general response-read limit for you.
See the [complete quick start](../examples/quickstart/main.go).

Close each response body. Read it to EOF when appropriate for connection
reuse, but do not drain an unbounded stream just to reuse a connection.
Closing also releases a concurrency limiter slot or hedge winner's context.

## Bounded response cleanup

`DrainAndClose(ctx, body, maxDrainBytes)` is an explicit cleanup operation after
the caller finishes inspecting a body or makes its protocol decision. It reads
at most the supplied budget from the body's current position and attempts
`Close` once, including after a read error, invalid budget or cancellation.
Replace an existing drain/close sequence with this operation; do not retain a
second deferred `Close`, call it repeatedly or use the body concurrently.
It does not close the client or its transport.

The result has `BytesDrained`, `EOF`, `DrainErr` and `CloseErr` fields. The budget
counts bytes exposed by that body, including the prefix `DecodeResponse` puts
back in front of an oversized one; it does not count earlier reads. Zero is close-only.
A negative budget or nil context records `ErrInvalidConfig` in `DrainErr`
without reading. Nil and typed-nil bodies are absent, and `http.NoBody` is known
empty; these report `EOF=true`. Other bodies report completion only when a read
returns `io.EOF`. A body exactly as long as the budget can leave `EOF=false`:
cleanup never reads an extra byte merely to prove completion. Exhausting the
budget alone is not a drain error. Repeated empty reads stop with
`io.ErrNoProgress`.

Cancellation is checked before and between reads. A context parameter cannot
interrupt an arbitrary blocking `Read` or `Close`; keep the original request
or client deadline and use a body that cooperates with cancellation. Cleanup
starts no goroutine and does not cancel the request's context.

Decide acceptance from the provider's protocol first. Required response
decoding still has to succeed; a later cleanup-only failure cannot reverse an
already accepted message or validated response. `CleanupResult` is an
observation value, not an error return. Keep its read and close errors separate
from delivery control flow. They preserve their underlying identities for
`errors.Is`, but may contain private diagnostics: log bounded classifications
or error-presence flags under the application's observation policy instead of
formatting arbitrary error strings.

## Streaming and request bodies

Pass an `io.Reader` to `http.NewRequestWithContext` for uploads, and set the
representation's `Content-Type` yourself. For small JSON payloads,
`json.Marshal` plus `bytes.NewReader` works with standard Go request-body
replay. Retry needs `GetBody` or a complete body recorded within its replay
bound; see [resilience](resilience.md).

For SSE, downloads and long polling, use `client.Do`, set the appropriate
`Accept` header, process the body incrementally, and cancel/close when the
consumer stops. Leave cache and hedging off for an unbounded stream and
manage reconnection at the application layer.

## Timeouts and cancellation

An ordinary `http.Client` keeps the timeout you configure. Request-context
deadlines and cancellation propagate through the transports, including
retry/backoff waits and rate-limit admission. Choose a total budget that
includes connection setup, redirects, attempts and response-body reads.

The optional `NewClient` and `NewStandard` builders default to a 30-second
overall timeout. `transport.New` separately bounds dialing, TLS
handshakes and response headers, and `WithRetry(retry.WithAttemptTimeout(d))` bounds
[each attempt](resilience.md#attempt-timeouts). `WithTimeout(0)` disables the
builder's client-wide timeout, not those bounds. A long poll may also need
`WithBaseTransport(transport.WithResponseHeaderTimeout(...))` and, with `NewStandard`,
`WithRetry(retry.WithAttemptTimeout(0))`: it bounds each attempt to 9 seconds, uploads
and requests that are sent once included. When wrapping your own
base transport, its connection settings remain in effect.

## HTTP QUERY

`Query[T]` sends a read request with a JSON body. Check that the origin
and proxies support [QUERY](https://www.rfc-editor.org/rfc/rfc10008.html).

```go
items, _, err := httpx.Query[[]Item](ctx, client, endpoint, map[string]string{"status": "active"})
if err != nil {
	err = fmt.Errorf("querying active items: %w", err)
	return err
}
```

A nil body returns `ErrInvalidConfig`. A reader must hold encoded JSON. For
another format pass a [`NewBody` or a form](#request-bodies), or use
`MethodQuery`, `EncodeRequest` and `Do[T]`.
[Retries](resilience.md#retries) require replayable content.
Hedging defaults to GET. [QUERY caching](caching.md#query-responses) is opt-in.

`ParseAcceptQuery(resp.Header)` parses all `Accept-Query` lines as one
[Structured Field](https://www.rfc-editor.org/rfc/rfc9651.html) list.
An absent field returns `nil, nil`. Any malformed item returns
`ErrInvalidAcceptQuery` without partial results.

### QUERY redirects

Builders install `CheckQueryRedirect`. For QUERY, typed helpers use it
unless the client supplies a policy. Transport wrappers leave redirects
to the client. On a client you build yourself, set
`client.CheckRedirect = httpx.CheckQueryRedirect` before first use. Without a
policy, `net/http` follows the redirect to any origin, and what it sends after a
301 or 302 depends on the Go that builds the program:

- **Before Go 1.28**, a GET without the body, so the query is lost.
- **From Go 1.28**, the QUERY and its body, as every Go does after a 307 or 308.

With the check, every Go behaves the same: 301, 302, 307 and 308 replay QUERY
only within the same origin and authority.
Trailers or missing `GetBody` stop replay. A 303 selects GET without content.
Replay errors propagate. The limit is ten requests.

## Optional typed calls

`Get[T]`, `Query[T]`, `Post[T]`, `Put[T]` and `Patch[T]` create requests with
your context. `Do[T](client, req)` accepts a request you constructed when you
need custom headers, a method, an idempotency key or a different request codec.
`Delete` returns the response undecoded. These helpers accept an ordinary
`*http.Client`, including one configured with your own transports.

They decode a 2xx representation with the codec for its media type; JSON
and XML are built in. Media types match as HTTP defines them: type and
subtype case-insensitively, parameters ignored, so `Application/JSON;
charset=utf-8` decodes as JSON. A media type with no codec of its own falls
back to the format it is written in: a `+json` type
([RFC 6838 §4.2.8](https://www.rfc-editor.org/rfc/rfc6838.html#section-4.2.8)),
such as `application/vnd.api+json`, and `text/json` decode with the
`application/json` codec, and a `+xml` type and `text/xml` with the
`application/xml` one. A codec selected for the exact type
always wins. Any other type, a `Content-Type` that `mime.ParseMediaType`
rejects (malformed or conflicting parameters included), or a body without a
`Content-Type` returns `ErrNoCodec`. HEAD, 204 and 205 return zero `T` without
decoding, and so does an empty body without a `Content-Type`.

### Statuses

A status outside 2xx, `Delete`'s included, is a `*StatusError`: zero `T`, the
response, and an error with the status, a copy of the headers and the method of
the request that drew it. That covers a 3xx the client does not follow and a 304
to a conditional request you built yourself. The error's text names the method
and the status only, never the URL, the body or the server's reason phrase, so
it is safe to log.

Name the statuses you handle yourself with `WithAcceptedStatus`. They return
zero `T`, the response and a nil error:

```go
item, resp, err := httpx.Get[Item](ctx, client, endpoint,
	httpx.WithAcceptedStatus(http.StatusNotFound))
statusErr, isStatus := errors.AsType[*httpx.StatusError](err)
if isStatus && statusErr.StatusCode >= http.StatusInternalServerError {
	err = fmt.Errorf("item service is down: %w", err)
	return err
}
if err != nil {
	return err
}
if resp.StatusCode == http.StatusNotFound {
	fmt.Println("no such item")
	return nil
}
```

Accept a 404 on `Delete` when the resource may already be gone. An accepted
status is never an error, also when it holds a problem document or its body
fails to arrive; read `resp.Body` or call `DecodeProblem(resp)` to look.
Naming a 2xx is `ErrInvalidConfig`: every 2xx is a success already.

`errors.Is` and `errors.As` see through a `*StatusError` to what its body had to
say: the [problem](#problem-details) it held, or the error that kept the body
from being read. The transport layers do not judge statuses:
[retry](resilience.md#failure-handling-and-failover) returns the last response,
and the helper turns it into the error.

### Bodies

A typed helper has read the body, up to `WithMaxResponseBytes(n)` (10 MiB by
default, counted after decompression), and closed it when it returns. The
connection and any limiter slot are free, so you may drop the response.
`resp.Body` replays what was read, and closing it is a no-op:

| Result | Error | What `resp.Body` replays |
|---|---|---|
| Decoded 2xx, or one with nothing to decode | nil | The whole body |
| Accepted status | nil | The whole body, or what arrived of it, then the error that cut it short |
| Any other status | `*StatusError` | The same; nothing for a 101, whose connection is closed unread |
| No codec for the media type | `ErrNoCodec` | The same |
| Decoding failed | The codec's | The whole body |
| Body over the limit | `ErrResponseTooLarge` | The first `n` bytes, then the same error. The rest is gone |
| Body read failed after the headers arrived | The read's, unchanged for `errors.Is` | The bytes that arrived, then the same error |
| No response | The transport's | The response is nil |

The `bodyclose` linter cannot see that a helper closed the body, so it reports
a response you drop. Exclude the helpers' calls, in golangci-lint with a
`source` rule matching `httpx\.(Get|Query|Post|Put|Patch|Do)\[|httpx\.Delete\(`,
or close the body anyway.

Buffering is what makes this safe, and it has a price: a helper returns only
once the body has ended, reached the limit or failed, whatever the status. Use
`client.Do` for a stream, a protocol upgrade, or a body of any size; there you
own the body, as [above](#use-standard-requests-and-responses).
`DecodeResponse` and `DecodeProblem` serve that path: they judge no status, and
leave a body over the limit open and readable from its start.

### Request bodies

The type of the value you pass to `Post`, `Put` or `Patch` decides what is
sent:

| Body | `Content-Type` | Bytes sent |
|---|---|---|
| nil, or a nil pointer | none | No body |
| Struct, map, slice, number, `string`, `json.RawMessage` | `application/json` | The JSON encoding; a `string` is a quoted JSON string |
| `url.Values`, `NewFormBody(values)` | `application/x-www-form-urlencoded` | The encoded form, keys sorted |
| `NewBody(contentType, reader)` | `contentType` | The reader's bytes |
| Any other `io.Reader` | none, which many APIs answer with 415 | The reader's bytes |
| `[]byte` | | Nothing: `ErrInvalidConfig` |

A `[]byte` is refused because nothing says what it holds. Send it with
`NewBody(contentType, bytes.NewReader(b))`, or pass JSON you have already encoded
as a `json.RawMessage`, which goes out as `application/json`. `Query` follows the
same table, but refuses a missing body and sends a bare reader as
`application/json`.

Every row but the readers replays on a retry or a 307/308 redirect. A
`*bytes.Reader`, `*bytes.Buffer` or `*strings.Reader` does too, bare or in a
`NewBody`; a retry replays any other reader only up to `retry.WithMaxReplayBytes`. A
reader is spent once sent, while a `NewFormBody` can be sent again.

```go
upload := httpx.NewBody("text/csv", strings.NewReader("id,name\n1,Alice\n"))
result, _, err := httpx.Put[ImportResult](ctx, client, importURL, upload)
```

```go
form := httpx.NewFormBody(url.Values{
	"grant_type": {"client_credentials"},
	"scope":      {"orders:read"},
})
token, _, err := httpx.Post[Token](ctx, client, tokenURL, form)
if err != nil {
	err = fmt.Errorf("requesting a token: %w", err)
	return err
}
```

`EncodeRequest(req, codec, value)` replaces and closes the old request body,
sets its content type and length, and installs `GetBody` from the same bytes so
retries and 307/308 redirects replay the new payload. Encoding is in-memory;
use a reader for large uploads.

### Decode targets

A typed helper decodes `T` through a `*T`, exactly as
`DecodeResponse(resp, codec, &v)` decodes into `var v T`, so both paths give
the same value. For a pointer `T` the codec decides what it holds: JSON
`null` leaves it nil, so an optional response is distinguishable from a
zero-valued object, which yields a non-nil pointer. The protobuf codec
allocates the message, so protobuf responses use a pointer type, for example
`Do[*pb.Message]`; see the [protobuf example](../codec/proto/README.md). A
custom codec receives a pointer to the destination, as `json.Unmarshal` does.

### Choose the response codecs

When the request has no `Accept` header, a typed helper sends a copy of it
that lists the media types it can decode; the request you passed is never
modified, so reusing it with other options negotiates afresh. An explicit
`Accept` is sent unchanged.

By default the helpers accept and decode JSON and XML. Any other codec, one
from an optional module included, takes part only in the calls that select
it, so an origin that prefers protobuf never answers in it to an endpoint
whose destination type is a plain Go DTO. Select the codecs a call uses:

```go
jsonOnly := httpx.WithResponseCodecs(httpx.JSON)
item, _, err := httpx.Get[Item](ctx, client, endpoint, jsonOnly)
```

The selection replaces JSON and XML for that call: `Accept` lists its media
types in the order given, and a successful response decodes by the same rule,
so `WithResponseCodecs(httpx.JSON)` decodes `application/vnd.api+json` too. A
response the selection does not match returns `ErrNoCodec`, XML included
unless the selection names it. `Accept` never lists the types the fallback
covers; an API that insists on `application/vnd.api+json` in `Accept` needs it
set on the request passed to `Do[T]`. An explicit `Accept` header is still
sent unchanged, and the selection still decides what decodes. Repeated
`WithResponseCodecs` options add to the selection; an empty selection, a nil
codec or one media type named twice (in any spelling) is `ErrInvalidConfig`,
returned before anything is sent. An option value holds no per-call state, so
keep one per endpoint, or one beside a client for all its calls, and share it
across goroutines. Nothing is process-wide: two clients in one program accept
what their own calls select.

## Error inspection

### Problem details

Pass `WithProblemErrors()` to a typed helper or `Delete` to decode a failed
`application/problem+json` response into the `*httpx.Problem` its
`*StatusError` wraps:

```go
item, _, err := httpx.Get[Item](ctx, client, endpoint,
	httpx.WithProblemErrors(), httpx.WithMaxResponseBytes(1<<20))
problem, isProblem := errors.AsType[*httpx.Problem](err)
if isProblem {
	var code string
	decodeErr := problem.Extension("code", &code)
	if decodeErr != nil {
		return decodeErr
	}
	err = fmt.Errorf("getting item: %s (code %s): %w", problem.Title, code, err)
	return err
}
if err != nil {
	return err
}
```

`Problem` exposes the RFC 9457 `Type`, `Title`, `Status`, `Detail` and
`Instance` members. Unknown members remain `json.RawMessage` values in
`Extensions`, preserving numeric precision and application-specific schemas.
`Extension(name, target)` explicitly decodes one; a missing member returns
`ErrProblemExtensionNotFound`. Standard members with incompatible types are
ignored. A missing or empty `type` is `about:blank`. HTTP status codes in
`Status` are advisory; the `*StatusError` and `resp.StatusCode` have the
transport's.
Relative type and instance URIs resolve against `resp.Request.URL` when
available, without its credentials, query and fragment, so neither reaches the
problem or its `Error()`. Nothing fetches those URIs.

`DecodeProblem(resp, opts...)` also works with ordinary `client.Do` responses
and decodes regardless of status. The default media type is
`application/problem+json`, including parameters. Accept a known vendor JSON
type or an API's `application/json` problems explicitly with
`WithProblemMediaTypes(...)`; this option alone does not enable typed errors.
A vendor `+json` type is a problem type: every document sent as it is a
problem. `application/json` names no format, and the same API, or a gateway in
front of it, often sends other JSON errors as it, so a document sent as
`application/json` is a problem only when it is recognisably one: its `type`
an absolute URI, or its `title` a string beside an integer HTTP `status`. A
lone `status` or a bare-word `type` is common in other error formats, so
neither is enough. Any other `application/json` document returns
`ErrNotProblem` after the bounded read, its body replaying the bytes read.

Unselected media types return `ErrNotProblem` without reading or closing the
body. With `WithProblemErrors`, those responses, `application/json` documents
that are not problems, and responses to HEAD are a `*StatusError` that wraps
nothing. A malformed or oversized document is a `*StatusError` that wraps the
decoding error or `ErrResponseTooLarge`, never a partly decoded problem.

`DecodeProblem` follows `DecodeResponse`'s rules for the read and the body; a
typed helper follows [its own](#bodies). With typed problem errors enabled, the
automatic `Accept` lists the decodable media
types, then `application/problem+json` and any `WithProblemMediaTypes`, each
once; an explicit `Accept` is preserved. Problem media types match
case-insensitively, like response codecs. Server text is untrusted.
`Problem.Error()` omits detail, instance and extensions, but its title or type
can still contain private data; choose safe fields for application logs.

### Transport and decode errors

Use `errors.Is(err, httpx.ErrResponseTooLarge)` and the other
[sentinels](reference.md#errors), or `errors.As` for an underlying network
error. Logging snapshots redact error details; the caller's original error
chain is preserved. Use the returned error for control flow and the logging
hook for records with the [documented redaction](security-observability.md#logging-and-redaction).
A successful HTTP status can still contain an application-level error that
your code must interpret.

An error while reading, decompressing or decoding a body can occur after
`client.Do` succeeds. Handle that error, and close the body unless a typed
helper read it; the retry layer does not restart a response once body
consumption has begun. See
[failure handling and failover](resilience.md#failure-handling-and-failover)
for retry exhaustion, local admission errors and fallback behavior.
