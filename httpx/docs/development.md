# Development

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md)

## Test lanes

The httpx tests are tagged, except the examples in `example_test.go` and
`example_guides_test.go`, which carry none so that pkg.go.dev shows them:
plain `go test ./...` runs only the examples. In the core module, use:

```sh
GOWORK=off go build ./...
GOWORK=off go vet -tags=unit,integration ./...
GOWORK=off go test -tags=unit -race -count=1 ./...
GOWORK=off go test -tags=integration -race -count=1 ./...
```

Unit tests use scripted transports and `testing/synctest` for time-based
contracts. `TestDecodeProblemReadsTheErrorBodies` replays
`testdata/error_bodies.json`, the error answers `DecodeProblem` must read as a
problem or refuse. Integration tests exercise real HTTP/TLS servers, redirects,
body lifetime, cache/retry composition and compression. The quick start is
compiled as part of the module and tested against a real local API.

The quick start is `examples/quickstart/main.go` verbatim, and every other
Go block in the README and these guides is an excerpt of the module's code:
`make docs-check`, from the repository root, fails when a block is not a run
of whole lines of one of its Go files, so edit the example and copy the
lines. A block that declares a type quotes the package source verbatim.

Run optional modules in the repository workspace, or against released
parent versions with `GOWORK=off`. Each optional module keeps untagged
examples in its `example_test.go`, and `make docs-check` holds its README's
Go blocks to the same excerpt rule. Those examples may use only
the httpx API in the version the module's `go.mod` requires, since the
release check builds them against it. See [Gin](../examples/gin/README.md)
for the complete server/client demonstration and its integration tests, and
[tracing](../examples/tracing/README.md) for OpenTelemetry under an httpx
client.

Release archives and the release process are maintainer work; see
[maintaining](../../MAINTAINING.md#module-archives).

## Benchmarks

```sh
GOWORK=off go test -tags=integration -run '^$' -bench=. -benchmem ./
cd internal/bench
GOWORK=off go test -tags=integration -run '^$' -bench=. -benchmem ./
```

The [comparison suite](../internal/bench/README.md) compares equivalent
operations with resty, go-retryablehttp and gobreaker. Report the toolchain,
machine, payload and configured layers with results; a local benchmark is
not an application throughput guarantee.

## Package layout

`httpx` is one package, and each optional dependency is a module of its own.

- **Why one package.** `httpx` is on both sides of its layers. Below them it
  holds what they share: `Origin`, `MetricsHook`, `CacheStore`, the sentinel
  errors, body replay and release. Above them it holds `NewClient`, which
  builds them in a fixed order. No package can be on both sides of another, so
  a layer in a package of its own would take either `NewClient` or the shared
  types out of `httpx` with it, and a caller would import a package for each
  layer it configures to write one `NewClient` call.
- **How the files are layered.** The shared files (`transport.go`,
  `origin.go`, `originstate.go`, `errors.go`, `helpers.go`, `body.go`,
  `cleanup.go`) hold what more than one layer needs. A layer's files use
  those and each other. `client.go`, `standard.go` and `lifecycle.go` hold
  every `NewClient` option and build each layer through its exported
  constructor. A helper that two layers need goes in a shared file. A rule
  that one layer owns and another follows stays with its owner: a token
  refresh clears the retry layer's replay-safe declaration, and the cache's
  QUERY support reads the typed helpers' media type key and content header
  names.
- **What gets a module.** An implementation that brings a dependency: the
  MessagePack and Protobuf codecs, the Brotli compressor and the OAuth2 token
  source. The circuit breaker and the rate limiter stay in this module.
  `github.com/sony/gobreaker/v2` and `golang.org/x/time/rate` import only the
  standard library, and `NewClient` builds both layers, which it could not do
  for a module that imports `httpx`.

## Code map

| File | Responsibility |
|------|----------------|
| `client.go` | `NewClient`, `Option` and every option but `WithLifecycle`, and the fixed layer order |
| `standard.go` | `NewStandard`, `MustNewStandard` |
| `lifecycle.go` | `Lifecycle`, `WithLifecycle`: what a build owns and how it is released |
| `egress.go` | `EgressPolicy`, `WithEgressPolicy`, resolved-address enforcement |
| `base.go` | `NewBaseTransport` and `BaseOption`s (timeout matrix, pooling) |
| `transport.go` | Shared interfaces (`CacheStore`, `CachedResponse`, `MetricsHook`, `LoggingHook`, `AuthProvider`), `BaseMetricsHook`, content types, `RetryCause` |
| `origin.go` | `Origin`, `ParseOrigin`, `OriginOf`, and the origin a request's authority names |
| `originstate.go` | Bounded per-origin LRU registry behind the breaker and rate limiter |
| `compression.go` | `CompressionTransport`, lazy decoding, gzip and zlib-deflate compressors |
| `cache.go` | `CacheTransport`: keys, storage, revalidation, invalidation, `Cache-Status` |
| `cache_store.go` | `CacheError`, storage observer and cancellable stripe admission |
| `cachepolicy.go` | `Cache-Control` parsing, corrected age, freshness |
| `memcache.go` | `MemoryCache`, the bounded LRU `CacheStore` |
| `circuitbreaker.go` | `CircuitTransport`, `State`, per-origin gobreaker breakers |
| `retry.go` | `RetryTransport`: safe-replay gate, backoff, `Retry-After` |
| `hedging.go` | `HedgingTransport`, `AdaptiveHedgingTransport` |
| `budget.go` | `RetryBudget`: the per-origin window that caps retries and hedges |
| `resend.go` | `ResendCount`: the number each retry and hedge of a request carries |
| `limiter.go` | `LimiterTransport` |
| `ratelimit.go` | `RateLimitTransport` |
| `token.go` | `TokenSource`, `RefreshingTokenSource`, shared refresh and shutdown |
| `token_transport.go` | `TokenTransport`, origin-bound credentials and one 401 replay |
| `auth.go` | `AuthTransport`, `AuthBinding` and the providers |
| `metrics.go` | `MetricsTransport`, `CountingHook`, `LatencyHook`, `MultiHook` |
| `logging.go` | `LoggingTransport`, redaction, `StructuredLoggingHook`, `LogEntry` |
| `logging_slog.go` | `NewSlogLoggingHook`: the snapshots as `log/slog` entries |
| `cache_flight.go` | Coalescing: the one origin request per key that others wait for, and the keys nobody waits for |
| `cache_identity.go` | The cache's partition: which request headers are in the key, the keys an unsafe request invalidates, and `Set-Cookie` removal |
| `cache_variants.go` | `Vary` variants: the index under a key, the choice of a variant, and its bound |
| `credential_names.go` | Which header and query parameter names are a credential's: the word rule, the exact lists, and the bounded memory of header names already judged |
| `query.go` | `MethodQuery`, `Query[T]` and `CheckQueryRedirect` |
| `query_cache.go` | `WithQueryCache`, `QueryCacheStore`, bounded request snapshots and query keys |
| `accept_query.go` | `ParseAcceptQuery` and the Structured Field grammar for `QueryMediaRange` |
| `request.go` | `Get` / `Post` / `Put` / `Patch` / `Delete` / `Do[T]` |
| `request_body.go` | `Body`, `NewBody`, `NewFormBody` and the encoding of a helper's body by its type |
| `status.go` | `StatusError`, `WithAcceptedStatus` |
| `decode.go` | `DecodeOption`, `WithMaxResponseBytes`, bounded read, pointer-aware target |
| `codec.go` | `Codec`, JSON and XML codecs, `EncodeRequest`, `DecodeResponse` |
| `mediatype.go` | Media type keys: how a codec and a `Content-Type` are matched |
| `body.go` | Body-lifetime release and `CloseIdleConnections` forwarding |
| `helpers.go` | Request cloning, body replay (GetBody, or recorded as the first attempt sends it), drain-and-close, the bounded read, safe methods, and a header's values under any spelling of its name |
| `pool.go` | `BufferPool` |
| `errors.go` | Sentinels and `ErrInvalidConfig` wrapping |
| `doc.go` | Package documentation |
| `example_test.go` | Untagged examples of the constructors and helpers, shown on pkg.go.dev |
| `example_guides_test.go` | Untagged examples whose lines the guides' Go blocks quote |
