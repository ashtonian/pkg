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
for the complete server/client demonstration and its integration tests.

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

## Code map

| File | Responsibility |
|------|----------------|
| `client.go` | `NewClient`, `Option`s and the fixed layer order |
| `standard.go` | `NewStandard`, `MustNewStandard` |
| `chain.go` | `Chain`, `TransportFunc`, `With*T` layer functions, presets |
| `lifecycle.go` | `Lifecycle`, `WithLifecycle`, `Chain.BuildWithLifecycle` / `ClientWithLifecycle`: what a build owns and how it is released |
| `egress.go` | `EgressPolicy`, `WithEgressPolicy`, resolved-address enforcement |
| `base.go` | `NewBaseTransport` and `BaseOption`s (timeout matrix, pooling) |
| `transport.go` | Shared interfaces (`CacheStore`, `CachedResponse`, `MetricsHook`, `LoggingHook`, `AuthProvider`), `BaseMetricsHook`, content types, `RetryCause` |
| `origin.go` | `Origin`, `ParseOrigin`, `OriginOf` |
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
| `credential_names.go` | Which header and query parameter names are a credential's: the word rule and the exact lists |
| `query.go` | `MethodQuery`, `Query[T]` and `CheckQueryRedirect` |
| `query_cache.go` | `WithQueryCache`, `QueryCacheStore`, bounded request snapshots and query keys |
| `accept_query.go` | `ParseAcceptQuery` and the Structured Field grammar for `QueryMediaRange` |
| `request.go` | `Get` / `Post` / `Put` / `Patch` / `Delete` / `Do[T]` |
| `request_body.go` | `Body`, `NewBody`, `NewFormBody` and the encoding of a helper's body by its type |
| `status.go` | `StatusError`, `WithAcceptedStatus` |
| `decode.go` | `DecodeOption`, `WithMaxResponseBytes`, bounded read, pointer-aware target |
| `codec.go` | `Codec`, JSON and XML codecs, `EncodeRequest`, `DecodeResponse` |
| `registry.go` | Codec and compressor registries |
| `body.go` | Body-lifetime release and `CloseIdleConnections` forwarding |
| `helpers.go` | Request cloning, body replay (GetBody, or recorded as the first attempt sends it), drain-and-close |
| `pool.go` | `BufferPool` |
| `errors.go` | Sentinels and `ErrInvalidConfig` wrapping |
| `doc.go` | Package documentation |
| `example_test.go` | Untagged examples of the constructors and helpers, shown on pkg.go.dev |
| `example_guides_test.go` | Untagged examples whose lines the guides' Go blocks quote |
