# httpx/compress/brotli

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/compress/brotli.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/compress/brotli)

Brotli for the [httpx](../../README.md) compression layer, over
[`github.com/andybalholm/brotli`](https://github.com/andybalholm/brotli).
Use it when the APIs you call answer in `br`, or when you send large
compressible request bodies.

- **Import to enable.** Importing the package registers `br`: every
  `CompressionTransport` in the program then offers it in `Accept-Encoding`,
  first, and decodes brotli responses.
- **Request bodies.** `CompressionTransport.Compress` encodes a body at the
  level `httpx.WithBrotliLevel` sets for that transport.
- **Standalone use.** A `Compressor` compresses and decompresses outside any
  transport.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/compress/brotli
```

## Quick start

Import the package for its side effect and add the compression layer. This
is [`Example`](example_test.go) without its local server.

```go
// import _ "github.com/ashtonian/pkg/httpx/compress/brotli"
client, err := httpx.NewClient(httpx.WithCompression(), httpx.WithTimeout(10*time.Second))
if err != nil {
	return err
}
defer client.CloseIdleConnections()
```

A brotli response reaches the caller decoded, with `resp.Uncompressed` set
and its `Content-Encoding` and `Content-Length` removed. Decoding starts on
the first body read.

## Usage

### Compress a request body

`WithBrotliLevel` gives one transport its own brotli level, from 0 (fastest)
to 11 (smallest); `Compress` uses it. Set `Content-Encoding` yourself, and
send compressed bodies only to servers that accept them.

```go
transport, err := httpx.NewCompressionTransport(http.DefaultTransport,
	httpx.WithBrotliLevel(11),
)
if err != nil {
	return err
}
client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()

compressed, err := transport.Compress(payload, httpx.EncodingBrotli)
if err != nil {
	return err
}
req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(compressed))
if err != nil {
	return err
}
req.Header.Set("Content-Type", "application/json")
req.Header.Set("Content-Encoding", httpx.EncodingBrotli)
```

`httpx.WithCompressor(httpx.EncodingBrotli, brotli.NewWithLevel(level))` does
the same; the last of the two options applies.

### Use a compressor directly

```go
var buf bytes.Buffer
compressed, err := brotli.NewWithLevel(6).Compress(original, &buf)
if err != nil {
	return err
}
reader, err := brotli.New().Decompress(bytes.NewReader(compressed))
if err != nil {
	return err
}
restored, err := httpx.ReadAtMost(reader, 1<<20)
```

`Compress` returns a slice of `buf`; copy it before reusing the buffer.

## Documentation

- [Compression and codecs](../../docs/codecs-compression.md): negotiation,
  range requests and the compressor registry.
- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/compress/brotli#pkg-examples):
  the examples with their servers.

## Configuration

| Setting | Type | Default | Description |
|---|---|---|---|
| Import | — | registers `br` | `httpx.RegisterCompressor(httpx.EncodingBrotli, …)` with a level-4 compressor |
| `httpx.WithBrotliLevel(level)` | `int` | `DefaultLevel` (4) | One transport's level, 0 to 11; out of range, or the package not imported, is `httpx.ErrInvalidConfig` |
| `New()` | — | `DefaultLevel` (4) | A compressor at the default level |
| `NewWithLevel(level)` | `int` | — | A compressor at `level`; the upstream encoder clamps a level outside 0 to 11 |

The level affects only compression; decoding does not depend on it.

## Operations

The package holds no connections, goroutines or metrics. Each `Compressor`
pools its encoders, so repeated `Compress` calls reuse encoder state; the pool
empties under garbage collection.

- **`br` missing from `Accept-Encoding`.** Check that the binary imports this
  package and that the transport's `WithEncodings` list includes `br`. The
  layer adds no `Accept-Encoding` when the request already sets one, or to a
  HEAD or Range request.
- **A read error starting `brotli:`.** The body is not a valid brotli stream.
  Decoding is lazy, so this surfaces on the first body read, not from
  `client.Do`. To capture the encoded bytes, repeat the request through a
  transport without the compression layer.
- **`httpx.ErrInvalidConfig`** from `NewCompressionTransport`, or from
  `httpx.NewClient` through `WithCompression`. `WithBrotliLevel` got a level
  outside 0 to 11, or the package is not imported.

## Security

Brotli compresses redundant data by large ratios, so a small response can
decode to a very large body. Typed helpers apply `WithMaxResponseBytes`
(10 MiB by default) after decompression; a raw `client.Do` read needs its own
bound, such as `httpx.ReadAtMost`. The decoder sizes its ring buffer from the
stream's declared window, at most 16 MiB under RFC 7932, and rejects streams
that use the large-window extension (RFC 9841).

## Dependencies

- `github.com/ashtonian/pkg/httpx`: the compressor interface, registry and
  compression transport, at the version `go.mod` requires.
- `github.com/andybalholm/brotli` v1.3.0: the pure-Go encoder and decoder.

## Build and test

```sh
go test -race .
go test -tags=unit -race .
go test -tags=integration -race .
```

The first runs the examples; the unit lane also checks that each README
snippet is an excerpt of one. [Development](../../docs/development.md) covers
the test lanes.

## Code map

| File | Responsibility |
|---|---|
| `brotli.go` | `Compressor`, its encoder pool, and registration on import |
| `example_test.go` | The examples the README quotes |
| `readme_test.go` | Fails when a README snippet is not an excerpt of an example |
| `brotli_test.go`, `brotli_integration_test.go` | Unit tests, and loopback servers through the compression transport |

## License

[MIT](LICENSE).
