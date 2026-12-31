# Typed calls and codecs

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#decoding-helpers)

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

A failed call returns a `*StatusError`; [problem details](#problem-details)
turns an RFC 9457 body into a typed error. The
[reference](reference.md#decoding-helpers) lists every option.

## Statuses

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
from being read. The transport layers return a response whatever its status:
[retry](resilience.md#failure-handling-and-failover) returns the last response,
and the helper turns it into the error.

The helpers read the whole body. For a response you stream, call `client.Do` and
give the response to `CheckStatus`, which returns the same `*StatusError` and
leaves the body to you:

```go
resp, err := client.Do(req)
if err != nil {
	return err
}
defer func() { err = errors.Join(err, resp.Body.Close()) }()
err = httpx.CheckStatus(resp)
if err != nil {
	return err
}
_, err = io.Copy(w, resp.Body)
return err
```

Name the statuses you handle after the response: `httpx.CheckStatus(resp, http.StatusNotFound)`.

## Bodies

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
| Decoding failed | `*DecodeError`, which matches `ErrDecode` | The whole body |
| Body over the limit | `ErrResponseTooLarge` | The first `n` bytes, then the same error. The rest is gone |
| Body read failed after the headers arrived | The read's, unchanged for `errors.Is` | The bytes that arrived, then the same error |
| No response | The transport's | The response is nil |

A `*DecodeError` has the status and the media type, and wraps the codec's error,
so `errors.As` still reaches a `*json.SyntaxError`. Its text leaves out the URL
and ends in the codec's text, which can quote a value from the body.

The `bodyclose` linter cannot see that a helper closed the body, so it reports
a response you drop. Exclude the helpers' calls, in golangci-lint with a
`source` rule matching `httpx\.(Get|Query|Post|Put|Patch|Do)\[|httpx\.Delete\(`,
or close the body anyway.

Buffering is what makes this safe, and it has a price: a helper returns only
once the body has ended, reached the limit or failed, whatever the status. Use
`client.Do` for a stream, a protocol upgrade, or a body of any size; there you
own the body, as [Requests and responses](requests.md#use-standard-requests-and-responses) describes.
`DecodeResponse` and `DecodeProblem` serve that path: they judge no status, and
leave a body over the limit open and readable from its start.

## Request bodies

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

## Decode targets

A typed helper decodes `T` through a `*T`, exactly as
`DecodeResponse(resp, codec, &v)` decodes into `var v T`, so both paths give
the same value. For a pointer `T` the codec decides what it holds: JSON
`null` leaves it nil, so an optional response is distinguishable from a
zero-valued object, which yields a non-nil pointer. The protobuf codec
allocates the message, so protobuf responses use a pointer type, for example
`Do[*pb.Message]`; see the [protobuf example](../codec/proto/README.md). A
custom codec receives a pointer to the destination, as `json.Unmarshal` does.

## Codecs

Compression is about the wire encoding (`Content-Encoding`); a codec is about
the representation (`Content-Type`). You can read bytes, stream a response or
call `encoding/json` yourself through any httpx transport: a codec is needed
only by `EncodeRequest`, `DecodeResponse` and the typed helpers.

| Format | Module | When to use |
|---|---|---|
| JSON | Core | Ordinary REST APIs and Go structs |
| XML | Core | XML APIs that match `encoding/xml`'s model |
| CBOR | [codec/cbor](../codec/cbor/README.md) | Smaller bodies between Go programs that share `json`-tagged types |
| MessagePack | [codec/msgpack](../codec/msgpack/README.md) | A server that carries the API's JSON data model in MessagePack |
| Protobuf | [codec/proto](../codec/proto/README.md) | Generated protobuf messages and an agreed schema; decode with `Do[*pb.Message]` |

A codec from an optional module is a value you pass: to `EncodeRequest` for
a request body, to `DecodeResponse`, and to a typed helper with
`WithResponseCodecs`. Importing the module changes no call, and there is no
process-wide list, so two clients in one program can accept different
formats. A selected codec answers for the media type its `ContentType` names,
lowercase and without parameters, and that is the form `Accept` lists; a nil
codec, a content type that is not a concrete, well-formed `type/subtype`, or
one media type selected twice in any spelling is `ErrInvalidConfig`.
`DecodeResponse` decodes the body you supply; the caller decides whether that
response and status have a representation.

The CBOR codec writes the fields `encoding/json` would write, under the same
`json` tags, and gives UUIDs, times and bytes a binary form; see its [value
forms](../codec/cbor/README.md#value-forms).

MessagePack's default `Codec` follows `encoding/json`: `json` tags, hidden
fields, embedded-field selection, omission rules and custom JSON marshalers
are shared with the JSON API. Byte slices use base64 strings and time/UUID
types use their JSON representations. `NativeCodec` is an explicit opt-in
for `msgpack` tags, binary values, timestamp extensions and native marshalers;
it does not enforce `json:"-"`. Select it only on the calls whose peer agrees
on that native model.
To decode native MessagePack that does not arrive over HTTP, import
[`codec/msgpack/native`](../codec/msgpack/README.md#which-package-to-import),
which links no httpx code.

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

## Problem details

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
