# Development

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md)

## Test lanes

The httpx tests are tagged, except the examples in each package's
`example_test.go`, which carry none so that pkg.go.dev shows them: plain
`go test ./...` runs only the examples. In the core module, use:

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
GOWORK=off go test -tags=unit,integration -run '^$' -bench=. -benchmem ./
cd internal/bench
GOWORK=off go test -tags=integration -run '^$' -bench=. -benchmem ./
```

Three benchmarks run over a transport that answers from memory, so what they
report is the client's own cost. `BenchmarkLayer` sends a request through one
layer alone; its `none` case is the same request with no layer.
`BenchmarkStack` sends it through the stacks a client builds, and
`BenchmarkHelper` through the typed helpers.

The [comparison suite](../internal/bench/README.md) compares equivalent
operations with resty, go-retryablehttp and gobreaker. Report the toolchain,
machine, payload and configured layers with results; a local benchmark is
not an application throughput guarantee.

## Package layout

The root package builds clients and makes typed calls. Each layer is a
package under it, and each optional dependency is a module of its own.

- **The root is above the layers.** It holds `NewClient`, `NewStandard` and
  their options, the typed helpers, the codecs, problem details and QUERY. It
  imports every layer and builds each through its exported constructor. No
  layer imports the root.
- **A layer package holds one layer.** Its transport, options, hook and
  errors: `auth`, `breaker`, `cache`, `compress`, `limit`, `logging`,
  `metrics`, `retry` and `transport`. A caller who configures a layer imports
  its package: `httpx.WithRetry(retry.WithMaxAttempts(3))`.
- **A layer declares the hook it calls.** `retry.Hook`, `cache.Hook`,
  `breaker.Hook` and the others each list one layer's events. `metrics.Hook`
  embeds them all, so the one value given to `WithMetrics` serves every
  layer, and `metrics` imports each layer whose hook it embeds.
- **What the layers share is below them.** `origin` is the exported key of
  the per-origin layers. The rest is `internal`: `cfgerr` (configuration
  errors), `httpbody` (cloning, draining, bounded reads, release when a body
  is done), `replay` (a fresh body per attempt and the replay-safe
  declaration), `originstate` (the bounded per-origin registry), `semantics`
  (safe methods, header folding, media type keys), `credname` (which names
  hold a credential) and `httpxtest` (test fixtures).
- **Two rules cross between layers, through exported names.** A refused
  destination is never retried or counted by the breaker, so `retry` and
  `breaker` import `transport` for `transport.ErrDestinationRefused`; an
  attempt timeout is a circuit failure, so `breaker` imports `retry` for
  `retry.ErrAttemptTimeout`.
- **What gets a module.** An implementation that brings a dependency: the
  CBOR, MessagePack and Protobuf codecs, the Brotli compressor, the OAuth2
  token source and the Prometheus hook. The circuit breaker and the rate limiter
  stay in this module. `github.com/sony/gobreaker/v2` and
  `golang.org/x/time/rate` import only the standard library, and `NewClient`
  builds both layers, which it could not do for a module that imports
  `httpx`.

## Code map

| File | Responsibility |
|------|----------------|
| `doc.go` | Package documentation: the build order and the layer packages |
| `client.go` | `NewClient`, `NewStandard`, `Option` and every option but `WithLifecycle` and `WithLayer`, the fixed layer order, `TransportStack` |
| `layer.go` | `WithLayer`, `Position`: the places in the stack for a transport of the caller's |
| `lifecycle.go` | `Lifecycle`, `WithLifecycle`: what a build owns and how it is released |
| `request.go` | `Get` / `Post` / `Put` / `Patch` / `Delete` / `Do[T]`, `Body`, `NewBody`, `NewFormBody` |
| `query.go` | `MethodQuery`, `Query[T]`, `CheckQueryRedirect`, `ParseAcceptQuery` |
| `decode.go` | `DecodeOption`, `WithMaxResponseBytes`, `WithResponseCodecs`, the bounded read, `DecodeError` |
| `status.go` | `StatusError`, `CheckStatus`, `WithAcceptedStatus` |
| `problem.go` | `Problem`, `DecodeProblem`, `WithProblemErrors` |
| `codec.go` | `Codec`, the JSON and XML codecs, `EncodeRequest`, `DecodeResponse`, media type matching |
| `body.go` | `DrainAndClose`, `ReadAtMost` |
| `example_test.go` | Untagged examples of the builders and helpers, which pkg.go.dev shows and the guides quote |
| `transport/transport.go` | `transport.New` and its options: pool and timeout defaults |
| `transport/egress.go` | `transport.EgressPolicy`, `transport.WithEgressPolicy`, resolved-address enforcement; its address table follows the IANA registries in `transport/testdata`, which `make egress-registry-check` compares with IANA |
| `transport/proxy.go` | `transport.WithEgressProxy`: a tunnel through a proxy to an address the policy permits |
| `retry/retry.go` | `retry.Transport`: the safe-replay gate, backoff, `Retry-After`, the attempt timeout |
| `retry/hedging.go` | `retry.HedgingTransport`, `retry.AdaptiveHedgingTransport` |
| `retry/budget.go` | `retry.Budget`: the per-origin window that caps retries and hedges |
| `retry/resend.go` | `retry.ResendCount`: the number each retry and hedge of a request carries |
| `cache/cache.go` | `cache.Transport`: lookup, storage, revalidation, invalidation, `Cache-Status` |
| `cache/policy.go` | `Cache-Control` parsing, corrected age, freshness |
| `cache/key.go` | The cache's partition: which request headers are in the key, how the URL's credentials are hidden in it, what an unsafe request invalidates, and `cache.WithQuery`'s keys |
| `cache/variants.go` | `Vary` variants: the index under a key, the choice of a variant, and its bound |
| `cache/flight.go` | Coalescing: the one origin request per key that others wait for |
| `cache/recovery.go` | The pause of a stripe after a store change that may or may not have happened, and what counts as missing afterwards |
| `cache/store.go` | `cache.Store`, `cache.Response`, `cache.Error`, and `cache.Memory`, the bounded LRU store |
| `cache/cachetest/cachetest.go` | The conformance suite's entry points and options, for a custom store's own tests |
| `cache/cachetest/checks.go` | What the suite checks, one requirement of `cache.Store` or `cache.QueryStore` each |
| `compress/compress.go` | `compress.Transport`, lazy decoding, the gzip and deflate compressors |
| `compress/decoder.go` | The pooled gzip, zlib and raw DEFLATE decoders, each lent to one response until its body is closed |
| `compress/pool.go` | `compress.BufferPool` |
| `auth/auth.go` | `auth.Transport`, `auth.Binding` and the providers |
| `auth/format.go` | How the providers and the token source print: without their credential |
| `auth/token.go` | `auth.RefreshingTokenSource` and `auth.TokenTransport`: shared refresh, origin-bound tokens and one replay after a 401 |
| `breaker/breaker.go` | `breaker.Transport`, `breaker.State`, a gobreaker breaker per origin |
| `breaker/window.go` | The outcomes a failure ratio is judged on, by when each request completed |
| `limit/concurrency.go` | `limit.ConcurrencyTransport` |
| `limit/rate.go` | `limit.RateTransport`, a token bucket per origin |
| `logging/logging.go` | `logging.Transport`, redaction, `logging.StructuredHook`, `logging.Entry` |
| `logging/slog.go` | `logging.NewSlogHook`: the snapshots as `log/slog` entries |
| `logging/urlheader.go` | The headers whose URLs are redacted, and the `Link` and `Refresh` forms |
| `metrics/hook.go` | `metrics.Hook`, `metrics.BaseHook` |
| `metrics/metrics.go` | `metrics.Transport`, `metrics.CountingHook`, `metrics.LatencyHook`, `metrics.MultiHook` |
| `origin/origin.go` | `origin.Origin`, `origin.Parse`, `origin.Of`, and the origin a request's authority names |
| `internal/cfgerr/cfgerr.go` | The error every invalid configuration wraps, `ErrInvalidConfig` |
| `internal/credname/credname.go` | Which header and query parameter names are a credential's: the word rule, the exact lists, the bounded memory of header names already judged, and the marker that stands in for a credential |
| `internal/httpbody/httpbody.go` | Request cloning, drain-and-close, the bounded read, body-lifetime release and `CloseIdleConnections` forwarding |
| `internal/originstate/originstate.go` | The bounded per-origin LRU registry behind the breaker, the rate limiter and the retry budget |
| `internal/replay/replay.go` | A request body replayed per attempt (GetBody, or recorded as the first attempt sends it) and the replay-safe declaration |
| `internal/semantics/semantics.go` | Safe methods, a header's values under any spelling of its name, media type keys, and the QUERY content headers |
| `internal/shutdown/shutdown.go` | The wait for background work that ends with a context |
| `internal/httpxtest/` | Fixtures the packages' tests share |
