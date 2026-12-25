# httpx/compress

Package `compress` is the [httpx](../README.md) compression layer,
`compress.Transport`, with gzip and deflate built in. The optional
compressors below it each live in their own Go module, so a program pulls
only the algorithms it uses; the core module depends on none of them.

| Module | Content coding | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/compress/brotli`](brotli/README.md) | `br` | `github.com/andybalholm/brotli` |

Importing a compressor module changes no client. A compression layer offers
a module's coding in `Accept-Encoding`, and decodes it, when the layer is
given the compressor with `compress.WithCompressor`. See [compression and
codecs](../docs/codecs-compression.md).
