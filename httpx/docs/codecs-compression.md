# Compression and optional codecs

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md)

## Negotiate and decode compressed responses

Go's transport negotiates and decodes gzip when a request names no
`Accept-Encoding`, and so does httpx's base transport: a client from
`NewClient` or `Chain.Client` without the compression layer gets gzip as a
plain `http.Client` does. Use `CompressionTransport` when you want an
explicit, composable policy: gzip and deflate support, optional Brotli,
configurable accepted encodings, or a custom compressor. Your requests and
responses still use `net/http`:

```go
transport, err := httpx.NewCompressionTransport(http.DefaultTransport,
	httpx.WithEncodings("gzip", "deflate"),
)
if err != nil {
	return err
}
client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
// Read the decoded bytes from the response returned by client.Do(req).
```

Importing [compress/brotli](../compress/brotli/README.md) registers Brotli.
Without an explicit `WithEncodings`, the layer advertises the encodings given
with `WithCompressor`, in option order, then the registered `br`, `gzip`,
`deflate` in that order. It sends no quality weights; the server chooses an
accepted encoding. `WithEncodings` sets the advertised list exactly, in the
order given; it selects which encodings are advertised, not how they are
implemented. `WithCompressor` and the level options give one transport its
own implementation of an encoding, which is used whether they come before or
after `WithEncodings`; for one encoding the last of them wins. Every listed
encoding needs that implementation or a registered compressor. Encoding names
compare case-insensitively, in these options and in the compressor registry.
`NewChain` uses the same options through
`WithCompressionT`; the client builders use `WithCompression`.

The layer supplies `Accept-Encoding` when it is absent and decodes supported
response `Content-Encoding` values. An explicit request header is preserved.
`WithEncodings()` with no names sends `Accept-Encoding: identity`, so the
origin sends no coding. The layer alone decides what the origin sees, whatever
base it wraps: a base with its own gzip negotiation, such as
`http.DefaultTransport`, never adds or decodes a coding behind it.
Unknown or stacked content codings pass through unchanged for the caller.
HTTP deflate uses zlib framing; the decoder also accepts raw DEFLATE for
interoperability. Decoding starts on the first body read, so malformed data
returns a read error. A decoded response has `Uncompressed` set, its wire
`Content-Encoding` and `Content-Length` removed, and unknown content length.

## Body and range semantics

HEAD, 1xx, 204, 205 and 304 responses are not decompressed. HEAD and Range
requests do not get an automatic `Accept-Encoding`: a HEAD response's
`Content-Length` therefore describes the identity representation, not the
compressed one a GET may receive. Partial representations (206 or
`Content-Range`) preserve encoded bytes and coding headers. A fragment of a
gzip stream is not independently decompressible. If a server ignores `Range`
and returns a complete 200 response, supported compression is decoded normally.

Raw `client.Do` reads need application-owned bounds. Use `ReadAtMost` for a
bounded complete body, or process a stream with your own limits. Optional
typed-helper limits apply after decompression. Compression negotiation does
not automatically compress request bodies; `CompressionTransport.Compress`
is available when the upstream explicitly accepts a compressed request.

## Optional typed representation codecs

Compression is about wire encoding (`Content-Encoding`). Codecs are about
the representation (`Content-Type`). You can read bytes, stream a response,
or use `encoding/json` with any of the transports above; a codec registry is
only needed when you choose httpx's encoding/decoding helpers.

JSON (`application/json`) and XML (`application/xml`) are built in. Typed
helpers send `Accept` from the registered codecs when the request has none,
and choose the response decoder by the `Content-Type` media type: type and
subtype case-insensitively, parameters ignored. A `+json` or `+xml` type
without a codec of its own decodes as JSON or XML, as do `text/json` and
`text/xml`. Select the codecs an endpoint uses with `WithResponseCodecs`, or
set an explicit `Accept`, when the API must return a format the destination
type can decode; see
[choose the response codecs](requests.md#choose-the-response-codecs).

| Format | Module | When to use |
|---|---|---|
| JSON | Core | Ordinary REST APIs and Go structs |
| XML | Core | XML APIs that match `encoding/xml`'s model |
| MessagePack | [codec/msgpack](../codec/msgpack/README.md) | A server that carries the API's JSON data model in MessagePack |
| Protobuf | [codec/proto](../codec/proto/README.md) | Generated protobuf messages and an agreed schema; decode with `Do[*pb.Message]` |

Blank-import an optional module to register it. Use a named import when
calling its codec with `EncodeRequest`. A codec is registered under the media
type its `ContentType` names, lowercase and without parameters, and that is
the form `Accept` lists. Registration replaces the same media type in any
spelling globally and is concurrency-safe; register at startup so content
negotiation stays predictable. `RegisterCodec` panics on a nil codec and on a
content type that is not a concrete, well-formed `type/subtype`.

MessagePack's default `Codec` follows `encoding/json`: `json` tags, hidden
fields, embedded-field selection, omission rules and custom JSON marshalers
are shared with the JSON API. Byte slices use base64 strings and time/UUID
types use their JSON representations. `NativeCodec` is an explicit opt-in
for `msgpack` tags, binary values, timestamp extensions and native marshalers;
it does not enforce `json:"-"`. Use it directly or register it at startup only
when both endpoints agree on that native model. Switching to it changes the
representation for all typed MessagePack responses in that process.
To decode native MessagePack that does not arrive over HTTP, import
[`codec/msgpack/native`](../codec/msgpack/README.md#which-package-to-import),
which registers no codec.

A vendor type such as `application/vnd.api+json` needs no codec of its own:
the typed helpers decode it with the `application/json` one. Register a codec
for the exact type to decode it differently; the exact type wins. `GetCodec`
and `HasCodec` answer for the exact type only. `DecodeResponse` decodes the
body you supply; the caller decides whether that response/status has a
representation.
Problem-details decoding has its own explicit media-type policy; see
[problem details](requests.md#problem-details).

See [compression options](reference.md#compression), [decode options](reference.md#decoding-helpers)
and the runnable optional-module examples.
