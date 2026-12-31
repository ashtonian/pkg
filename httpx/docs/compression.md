# Compression

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#compression)

## Negotiate and decode compressed responses

Go's transport negotiates and decodes gzip when a request names no
`Accept-Encoding`, and so does httpx's base transport: a client from
`NewClient` without the compression layer gets gzip as a
plain `http.Client` does. Use `compress.Transport` when you want an
explicit, composable policy: gzip and deflate support, Brotli from its own
module, configurable accepted encodings, or a custom compressor. Your requests and
responses still use `net/http`:

```go
transport, err := compress.New(http.DefaultTransport,
	compress.WithEncodings("gzip", "deflate"),
)
if err != nil {
	return err
}
client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
// Read the decoded bytes from the response returned by client.Do(req).
```

gzip and deflate are built in. Any other encoding is a compressor one
transport is given: `compress.WithCompressor(compress.EncodingBrotli, brotli.New())` adds
Brotli from [compress/brotli](../compress/brotli/README.md). Nothing is
shared between transports, and importing a module changes none, so two clients
in one program can accept different encodings.

Without an explicit `compress.WithEncodings`, the layer advertises the encodings given
with `compress.WithCompressor`, in option order, then `gzip` and `deflate`. It sends no
quality weights; the server chooses an accepted encoding. `compress.WithEncodings` sets
the advertised list exactly, in the order given; it selects which encodings
are advertised, not how they are implemented. `compress.WithCompressor` and the level
options give one transport its own implementation of an encoding, which is
used whether they come before or after `compress.WithEncodings`; for one encoding the
last of them wins. Every listed encoding is `gzip`, `deflate` or one
`compress.WithCompressor` supplies, or construction fails. Encoding names compare
case-insensitively, as content codings do (RFC 9110 §8.4.1). `NewClient` and `NewStandard` take the same options
through `WithCompression`.

The layer supplies `Accept-Encoding` when it is absent and decodes supported
response `Content-Encoding` values. An explicit request header is preserved,
and the response is decoded all the same. That differs from `net/http`, which
leaves the body encoded once the caller has set the header. To receive the
encoded bytes, to store or forward them, make the request with
`compress.WithoutDecoding`:

```go
encoded := compress.WithoutDecoding(ctx)
req, err := http.NewRequestWithContext(encoded, http.MethodGet, endpoint, nil)
```

The response keeps its `Content-Encoding` and `Content-Length`. Such a request
passes the cache by in both directions, since the cache holds decoded bodies.

`compress.WithEncodings()` with no names sends `Accept-Encoding: identity`, so the
origin sends no coding. The layer alone decides what the origin sees, whatever
base it wraps: a base with its own gzip negotiation, such as
`http.DefaultTransport`, never adds or decodes a coding behind it.
Unknown or stacked content codings pass through unchanged for the caller.
HTTP deflate uses zlib framing (RFC 9110 §8.4.1.2); the decoder also accepts
raw DEFLATE for interoperability. Decoding starts on the first body read, so malformed data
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
not automatically compress request bodies; `compress.Transport.Compress`
is available when the upstream explicitly accepts a compressed request, and
the caller sets that request's `Content-Encoding`.
