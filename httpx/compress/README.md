# httpx/compress

Optional compressors for the [httpx](../README.md) compression layer,
`CompressionTransport`. Each lives in its own Go module, so a program pulls
only the algorithms it uses; the core module depends on none of them. gzip
and deflate are built into the core.

| Module | Content coding | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/compress/brotli`](brotli/README.md) | `br` | `github.com/andybalholm/brotli` |

Importing a compressor module registers it for the whole program: every
compression layer then offers it in `Accept-Encoding`. See [compression and
codecs](../docs/codecs-compression.md).
