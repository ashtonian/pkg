# httpx/compress/brotli

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/compress/brotli.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/compress/brotli) · [Changelog](CHANGELOG.md)

Brotli for the [httpx](../../README.md) compression layer, over
[`github.com/andybalholm/brotli`](https://github.com/andybalholm/brotli).
Use it when the APIs you call answer in `br`, or when you send large
compressible request bodies.

- **One transport at a time.** A `compress.Transport` given the compressor
  offers `br` in `Accept-Encoding`, first, and decodes brotli responses.
  Importing the package changes no transport.
- **Request bodies.** `compress.Transport.Compress` encodes a body at the
  level of the compressor that transport was given.
- **Standalone use.** A `Compressor` compresses and decompresses outside any
  transport.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/compress/brotli
```

## Quick start

Give the compression layer the compressor. This is
[`Example`](example_test.go) without its local server.

```go
client, err := httpx.NewClient(
	httpx.WithCompression(compress.WithCompressor(compress.EncodingBrotli, brotli.New())),
	httpx.WithTimeout(10*time.Second))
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

`NewWithLevel` makes a compressor at a level from 0 (fastest) to 11
(smallest); the transport's `Compress` uses the one it was given. Set
`Content-Encoding` yourself, and send compressed bodies only to servers that
accept them.

```go
transport, err := compress.New(http.DefaultTransport,
	compress.WithCompressor(compress.EncodingBrotli, brotli.NewWithLevel(11)),
)
if err != nil {
	return err
}
client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()

compressed, err := transport.Compress(payload, compress.EncodingBrotli)
if err != nil {
	return err
}
req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(compressed))
if err != nil {
	return err
}
req.Header.Set("Content-Type", "application/json")
req.Header.Set("Content-Encoding", compress.EncodingBrotli)
```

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

The reader `Decompress` returns is also an `io.Closer`. Closing it, once the
last byte is read, hands its buffers to a later call.

## Documentation

- [Compression](../../docs/compression.md): negotiation,
  range requests and a transport's own compressors.
- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/compress/brotli#pkg-examples):
  the examples with their servers.

## Configuration

| Setting | Type | Default | Description |
|---|---|---|---|
| `compress.WithCompressor(compress.EncodingBrotli, c)` | `compress.Compressor` | not set | Gives one transport `br`, advertised ahead of gzip and deflate; without it the transport neither offers nor decodes brotli |
| `New()` | — | `DefaultLevel` (4) | A compressor at the default level |
| `NewWithLevel(level)` | `int` | — | A compressor at `level`; the upstream encoder clamps a level outside 0 to 11 |

The level affects only compression; decoding does not depend on it.

## Operations

The package holds no connections, goroutines or metrics. Each `Compressor`
pools its encoders, so repeated `Compress` calls reuse encoder state; the pool
empties under garbage collection.

- **`br` missing from `Accept-Encoding`.** Check that the transport was built
  with `compress.WithCompressor(compress.EncodingBrotli, …)` and that its
  `compress.WithEncodings` list, if it has one, includes `br`. The layer adds no
  `Accept-Encoding` when the request already sets one, or to a HEAD or Range
  request.
- **A read error starting `brotli:`.** The body is not a valid brotli stream.
  Decoding is lazy, so this surfaces on the first body read, not from
  `client.Do`. To capture the encoded bytes, repeat the request through a
  transport without the compression layer.
- **`httpx.ErrInvalidConfig`** from `compress.New`, or from
  `httpx.NewClient` through `httpx.WithCompression`. `compress.WithEncodings`
  lists `br` and no `compress.WithCompressor` supplies it.

## Security

Brotli compresses redundant data by large ratios, so a small response can
decode to a very large body. Typed helpers apply `WithMaxResponseBytes`
(10 MiB by default) after decompression; a raw `client.Do` read needs its own
bound, such as `httpx.ReadAtMost`. The decoder sizes its ring buffer from the
stream's declared window, at most 16 MiB under RFC 7932, and rejects streams
that use the large-window extension (RFC 9841).

## Dependencies

- `github.com/ashtonian/pkg/httpx`: the compressor interface and the
  compression transport, at the version `go.mod` requires.
- `github.com/andybalholm/brotli` v1.3.0: the pure-Go encoder and decoder.

## Build and test

```sh
go test -race .
go test -tags=unit -race .
go test -tags=integration -race .
```

The first runs the examples. `make docs-check`, from the repository root,
holds each README snippet to them: a block that is not a run of whole lines
of an example fails it. [Development](../../docs/development.md) covers the
test lanes.

## Code map

| File | Responsibility |
|---|---|
| `brotli.go` | `Compressor` and its encoder and decoder pools |
| `example_test.go` | The examples the README quotes |
| `brotli_test.go`, `brotli_integration_test.go` | Unit tests, and loopback servers through the compression transport |

## License

[MIT](LICENSE).
