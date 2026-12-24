# httpx/compress

Optional compressors for the [httpx](../README.md) compression layer,
`CompressionTransport`. Each lives in its own Go module, so a program pulls
only the algorithms it uses; the core module depends on none of them. gzip
and deflate are built into the core.

| Module | Content coding | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/compress/brotli`](brotli/README.md) | `br` | `github.com/andybalholm/brotli` |

Importing a compressor module changes no client. A compression layer offers
a module's coding in `Accept-Encoding`, and decodes it, when the layer is
given the compressor with `httpx.WithCompressor`. See [compression and
codecs](../docs/codecs-compression.md).
