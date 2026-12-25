# Reference

[httpx](../README.md) · [Guides](../README.md#guides)

On this page: [constructors](#transport-constructors) · options for the
[client](#client), [base transport](#base-transport),
[compression](#compression), [cache](#cache), [retry](#retry),
[circuit breaker](#circuit-breaker), [retry budget](#retry-budget),
[hedging](#hedging), [concurrency limiter](#concurrency-limiter),
[rate limit](#rate-limit), [auth](#auth),
[bearer refresh](#automatic-bearer-refresh),
[metrics and logging](#metrics-and-logging),
[decoding helpers](#decoding-helpers) and
[response cleanup](#response-cleanup) · [errors](#errors) ·
[API](#api-reference)

## Transport constructors

All decorators accept a base `http.RoundTripper`, return a transport plus an
error, and work as `http.Client.Transport`. They do not require a new request
or response type. Use one, or nest several: the result of one is the base of
the next, so the first built is innermost.

| Constructor | Behavior | Options |
|---|---|---|
| `cache.New(base, store, opts...)` | HTTP freshness and conditional revalidation; nil store uses bounded memory | `cache.Option` |
| `compress.New(base, opts...)` | Content-encoding negotiation and lazy decoding | `compress.Option` |
| `retry.New(base, opts...)` | Safe replay with backoff and `Retry-After` | `retry.Option` |
| `breaker.New(base, opts...)` | Per-origin circuit breaker | `breaker.Option` |
| `limit.NewRate(base, rps, burst, opts...)` | Per-origin attempt rate | `limit.RateOption` |
| `limit.NewConcurrency(base, n, opts...)` | In-flight requests through response-body lifetime | `limit.ConcurrencyOption` |
| `retry.NewHedging(base, delay, opts...)` | Overlapping attempts for slow requests | `retry.HedgingOption` |
| `retry.NewAdaptiveHedging(base, percentile, opts...)` | Hedge delay from observed latency | `retry.HedgingOption` |
| `auth.New(base, bindings...)` | Origin-bound credentials | `auth.Binding` values |
| `auth.NewTokenTransport(base, bindings...)` | Origin-bound bearer token and one 401 replay | `auth.TokenBinding` values |
| `logging.New(base, hook, opts...)` | Redacted request/response snapshots | `logging.Option` |
| `metrics.New(base, hook)` | Round-trip metrics | `metrics.Hook` |

`transport.New(opts...)` creates a tuned `*http.Transport`; pass your own
base to retain its connection settings. `NewClient(opts...)` and
`NewStandard(opts...)` optionally build a new `*http.Client` with fixed layer
order. Their `WithCache`, `WithRetry` and other options delegate to the same
transports. See [composition](composition.md) for ordering and shutdown.

## Configuration

Constructors validate durations, counts, levels, thresholds and required providers, returning errors that wrap `ErrInvalidConfig`. Transport constructors reject a base that is nil or an interface holding a nil pointer; `NewClient` and `NewStandard` construct the default base transport when `WithTransport` is not given. Logging and metrics hooks may be nil to disable their output. `MustNewStandard` panics instead and is meant only for literal options.

### Client

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithTimeout(d)` | `time.Duration` | `DefaultTimeout` (30 s) | `http.Client.Timeout`; 0 disables it for long-poll / SSE |
| `WithBaseTransport(opts...)` | `...transport.Option` | `transport.New()` defaults | Tunes the base `*http.Transport`; repeated calls apply options in order |
| `WithTransport(rt)` | `http.RoundTripper` | none | Replaces the base transport; other base settings do not apply and combining with a base egress policy is rejected |
| `WithJar(jar)` | `http.CookieJar` | nil | Cookie jar of the client |
| `WithLifecycle(l)` | `*Lifecycle` | none | Registers the caches and base transport the builder constructs with `l`; `l.Close()` releases them. Nil or closed is rejected |
| `WithCompression(opts...)` | `...compress.Option` | off (`NewStandard`: on) | Adds response compression negotiation and decoding |
| `WithCache(store, opts...)` | `cache.Store`, `...cache.Option` | off | Adds `cache.Transport`; a nil store uses `cache.NewMemory()` |
| `WithCircuitBreaker(opts...)` | `...breaker.Option` | off | Adds `breaker.Transport` |
| `WithRetry(opts...)` | `...retry.Option` | off (`NewStandard`: 3 attempts, 9 s each) | Adds `retry.Transport` |
| `WithHedging(delay, opts...)` | `time.Duration`, `...retry.HedgingOption` | off | Adds `retry.HedgingTransport`; `delay > 0` |
| `WithBudget(budget)` | `*retry.Budget` | none | Makes retries and hedges spend from one [retry budget](#retry-budget); needs `WithRetry` or `WithHedging` |
| `WithConcurrencyLimit(n, opts...)` | `int`, `...limit.ConcurrencyOption` | off | Adds `limit.ConcurrencyTransport`; `n >= 1` in-flight requests |
| `WithRateLimit(rps, burst, opts...)` | `float64`, `int`, `...limit.RateOption` | off | Adds `limit.RateTransport`; `rps > 0`, `burst >= 1` per origin |
| `WithAuth(originURL, provider)` | `string`, `auth.Provider` | none | Binds credentials to one origin; repeat for more origins |
| `WithTokenAuth(originURL, source)` | `string`, `auth.TokenSource` | none | Binds automatic bearer authentication before cache; repeat for distinct origins |
| `WithMetrics(hook)` | `metrics.Hook` | off | Adds `metrics.Transport` and hands the hook to every other layer the client builds |
| `WithLogging(hook, opts...)` | `logging.Hook`, `...logging.Option` | off | Adds `logging.Transport` |

Repeated layer options in `NewClient` and `NewStandard` apply their nested
options in call order. For example, `WithRetry(retry.WithMaxAttempts(1))` followed
by `WithRetry(retry.WithRetryOn(503))` keeps the one-attempt limit. To change that
limit, pass `retry.WithMaxAttempts` again. The last positional argument wins for
the cache store, logging or metrics hook, limiter size, rate and burst, or
hedging delay. Origin-specific authentication bindings still accumulate.

A second call never clears the first call's nested options: an empty
`WithRetry()`, for example, keeps the earlier retry options. To start over,
leave the first call out or set each option again.

### Base transport

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `transport.WithMaxIdleConns(n)` | `int` | 100 | Idle connections across all hosts |
| `transport.WithMaxIdleConnsPerHost(n)` | `int` | 10 | Idle connections per host |
| `transport.WithMaxConnsPerHost(n)` | `int` | 0 (unlimited) | Total connections per host |
| `transport.WithIdleConnTimeout(d)` | `time.Duration` | 90 s | How long an idle connection stays open |
| `transport.WithTLSHandshakeTimeout(d)` | `time.Duration` | 10 s | TLS handshake deadline |
| `transport.WithResponseHeaderTimeout(d)` | `time.Duration` | 30 s | Wait for response headers after the request is written |
| `transport.WithExpectContinueTimeout(d)` | `time.Duration` | 1 s | Wait for `100 Continue` |
| `transport.WithDialer(d)` | `*net.Dialer` | 30 s dial timeout, 30 s keep-alive | Connection dialer; nil is rejected |
| `transport.WithEgressPolicy(policy)` | `*transport.EgressPolicy` | off | Checks every resolved address before connecting and disables all proxies; nil is rejected |
| `transport.WithTransportSettings(fn)` | `func(*http.Transport)` | none | Configures standard fields; guarded bases reject alternate dial functions |
| `transport.WithTLSConfig(cfg)` | `*tls.Config` | nil (Go defaults) | Client TLS settings |
| `transport.WithHTTP2()` / `transport.WithDisableHTTP2()` | — | HTTP/2 attempted | Enable or disable HTTP/2 |
| `transport.WithDisableKeepAlives()` | — | keep-alives on | One request per connection |
| `transport.WithWriteBufferSize(n)` / `transport.WithReadBufferSize(n)` | `int` | 0 (4 KiB) | Connection buffer sizes |

The base transport honors `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` unless
`transport.WithEgressPolicy` disables proxies. Like `http.DefaultTransport`, it asks for
and decodes gzip when a request names no `Accept-Encoding`; with
`WithCompression`, `compress.Transport` owns negotiation: it names one on
every request but a HEAD or Range request, which neither adds one to.
`transport.Option` is opaque: use named options or `transport.WithTransportSettings`, including
for arbitrary standard-library fields. `transport.WithDialer` copies the dialer at
construction and composes its resolver/control hook with the egress policy
regardless of option order. See [egress policy](egress.md).

### Compression

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `compress.WithEncodings(names...)` | `...string` | `compress.WithCompressor` encodings in option order, then `gzip`, `deflate` | Advertised encoding list in this order, without quality weights; the last one wins; an empty list sends `identity`. Selects advertisement only, never an implementation. Each name is `gzip`, `deflate` or one `compress.WithCompressor` gave this transport; any other, an empty or a repeated name is rejected |
| `compress.WithGzipLevel(level)` | `int` | `gzip.DefaultCompression` | Level for `Compress`, within [-2, 9]; this transport's gzip implementation |
| `compress.WithDeflateLevel(level)` | `int` | `flate.DefaultCompression` | Level for `deflate` (zlib), within [-2, 9]; this transport's deflate implementation |
| `compress.WithCompressor(name, c)` | `string`, `compress.Compressor` | none | This transport's implementation of an encoding: one it does not have built in, such as `compress/brotli`'s for `br`, or its own in place of gzip or deflate; nil is rejected. Advertised ahead of gzip and deflate unless `compress.WithEncodings` sets the list |
| `compress.WithPool(pool)` | `*compress.BufferPool` | a pool of this transport's own, of 32 KiB buffers | Buffers for `compress.Transport.Compress`; give several transports one pool to share it. Nil is rejected |

The options compose in any order. A transport's own implementation (`compress.WithCompressor` or a level option; for one encoding the last of these wins) is used wherever `compress.WithEncodings` appears. Encoding names compare case-insensitively, as content codings do (RFC 9110 §8.4.1). `deflate` is the zlib format (RFC 9110 §8.4.1.2); a body without a zlib header decodes as raw DEFLATE. Decoding starts on the first body read; HEAD, 1xx, 204, 205 and 304 responses pass through untouched. Range requests receive no automatic `Accept-Encoding`; 206 or `Content-Range` responses preserve encoded bytes and headers. A complete 200 response to a range request is decoded normally. Request bodies are compressed only when the caller explicitly uses `Compress` and sets the corresponding request headers.

### Cache

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `cache.WithQuery(maxRequestBytes)` | `int64` | 0 (off) | Nonnegative [QUERY body limit](caching.md#query-responses) in bytes. Enabling requires `cache.QueryStore`. |
| `cache.WithIdentityHeaders(names...)` | `...string` | none ([credential headers](caching.md#identity-and-authority) always partition) | Extra headers included in the cache key: those that identify the caller without a credential word in their name, such as `X-Tenant` |
| `cache.WithSetCookieReplay()` | none | off | Store a response's `Set-Cookie` and [replay it on every hit](caching.md#cookies-a-response-sets) |
| `cache.WithStaleIfError(d)` | `time.Duration` | 0 (off) | Serve stale after an inner transport error (including local refusal) or 5xx, within the request's `max-age` / `min-fresh`; caller cancellation/deadlines remain errors |
| `cache.WithStaleWhileRevalidate(d)` | `time.Duration` | 0 (off) | Serve stale for up to `d` while revalidating in the background, within the request's `max-age` / `min-fresh` |
| `cache.WithMaxBodyBytes(n)` | `int64` | `cache.DefaultMaxBodyBytes` (1 MiB) | Largest stored body; larger responses stream through unstored |
| `cache.WithMaxRetention(d)` | `time.Duration` | `cache.DefaultMaxRetention` (24 h) | Longest an entry is kept, including entries kept only to revalidate |
| `cache.WithRevalidation(timeout, n)` | `time.Duration`, `int` | `cache.DefaultRevalidateTimeout` (30 s), `cache.DefaultMaxConcurrentRevalidates` (8) | Timeout and concurrency of background revalidations; `cache.Transport.Close`, or the builder's `Lifecycle.Close`, stops them |
| `cache.WithMaxVaryVariants(n)` | `int` | `cache.DefaultMaxVaryVariants` (8) | Most [`Vary` variants](caching.md#supported-http-policy) kept per key; the least recently stored makes room |
| `cache.WithCoalesceTimeout(d)` | `time.Duration` | `cache.DefaultCoalesceTimeout` (2 s) | Longest a request waits for [another's fetch of the same key](caching.md#concurrent-requests) before it sends its own; 0 turns waiting off |
| `cache.WithHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnCacheHit` / `OnCacheMiss` |
| `cache.WithOnError(fn)` | `func(context.Context, *cache.Error)` | nil | Synchronous bounded storage-failure event; must be quick, concurrent-safe and non-reentrant |
| `cache.WithMaxEntries(n)` (`cache.NewMemory`) | `int` | `cache.DefaultMemoryMaxEntries` (1024) | Entry cap; least recently used evicted first |
| `cache.WithMaxBytes(n)` (`cache.NewMemory`) | `int64` | `cache.DefaultMemoryMaxBytes` (64 MiB) | Byte cap over bodies, headers and keys |

Cache keys use the effective URL without its fragment (including `Request.Host`), plus hashed
credential headers, found by the [words of their names](observability.md#credential-names),
and configured identity headers. Invalidation applies within the
[caller's partitions](caching.md#invalidation); coalescing and invalidation coordination are local to one
`cache.Transport` instance.

The cache keeps `Vary` variants side by side for GET and opt-in QUERY.
`only-if-cached` returns a usable entry or 504 without contacting the origin.
See [HTTP policy](caching.md#supported-http-policy) for eligibility, freshness
and invalidation.
`cache.Store` receives context and returns errors on every operation. Failed
storage maintenance preserves received responses; uncertain mutations disable
the affected coordination stripe. See [storage failures](caching.md#storage-failures).

### Retry

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `retry.WithMaxAttempts(n)` | `int` | 3 | Attempts including the first |
| `retry.WithBackoff(initial, max, mult)` | `time.Duration`, `time.Duration`, `float64` | 100 ms, 10 s, 2.0 | Exponential backoff. A server's `Retry-After` is a floor under it; one above `max` is not retried |
| `retry.WithJitter(j)` | `float64` | 0.1 | Fractional variation above/below exponential backoff, within [0, 1], capped by max wait; only added on top of a `Retry-After` that sets the wait, where the cap does not apply |
| `retry.WithAttemptTimeout(d)` | `time.Duration` | 0 (no bound but the base transport's); `NewStandard`: 9 s | Most time an attempt may take to return response headers, the request body's upload and waits in the layers inside the retry included; the response body is not bounded. Applies to requests sent only once too. [Attempt timeouts](resilience.md#attempt-timeouts) |
| `retry.WithRetryOn(codes...)` | `...int` | 429, 502, 503, 504 | Statuses that retry, replacing the default set; transient network errors still retry. An alternative to `retry.WithRetryIf`: the last of the two applies |
| `retry.WithRetryIf(fn)` | `func(*http.Response, error) bool` | the status set, plus connection reset / refused / aborted, broken pipe, EOF and timeouts (dial, TLS handshake, response header, attempt) | Full retry predicate. An alternative to `retry.WithRetryOn`: the last of the two applies |
| `retry.WithNonIdempotent()` | — | off | Also replay POST / PATCH without `Idempotency-Key` |
| `retry.WithMaxReplayBytes(n)` | `int64` | `retry.DefaultMaxReplayBytes` (1 MiB) | Most of a body without `GetBody` recorded, as the first attempt sends it, for replay; a larger body is sent once |
| `retry.WithHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnRetry`, with the retry's cause, and `OnRetryBudgetExhausted` |
| `retry.WithBudget(budget)` | `*retry.Budget` | the `WithBudget` budget, else none | Every retry spends from the [retry budget](#retry-budget); one it does not allow is not sent |

[Replay](resilience.md#retries) requires a replayable body and an idempotent method
(GET, HEAD, OPTIONS, TRACE, QUERY, PUT, DELETE), `Idempotency-Key`,
`retry.WithReplaySafe(ctx)` or `retry.WithNonIdempotent`. The server must deduplicate
writes. `retry.WithMaxReplayBytes` limits recording only. `GetBody` supplies fresh
bodies independently. Cancellation requires a context-aware transport.

With rate/concurrency layers inside retry, an attempt can fail admission with `limit.ErrRateLimited` / `limit.ErrAcquireTimeout`; neither is retried by the default predicate. `limit.WithWait` permits rate-token waiting; the concurrency limiter already waits, bounded by context and optional `limit.WithAcquireTimeout`. A `Retry-After` longer than the max wait, or a wait past the request deadline, returns the last result unretried. Caller cancellation, deadlines and `transport.ErrDestinationRefused` are never retried,
even when a custom predicate requests replay.

### Circuit breaker

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `breaker.WithFailureThreshold(n)` | `int` | `breaker.DefaultFailureThreshold` (5) | Consecutive failures that open an origin's circuit; 1 through `math.MaxUint32` |
| `breaker.WithSuccessThreshold(n)` | `int` | `breaker.DefaultSuccessThreshold` (2) | Probes a half-open circuit admits, and consecutive successes that close it; 1 through `math.MaxUint32` |
| `breaker.WithOpenTimeout(d)` | `time.Duration` | `breaker.DefaultOpenTimeout` (30 s) | Time open before admitting probes |
| `breaker.WithIsFailure(fn)` | `func(*http.Response, error) bool` | any inner Go error, nil response or 5xx | Classifies an outcome; caller cancellation and egress refusal are excluded first; deadline errors count |
| `breaker.WithMaxBreakers(n)` | `int` | `breaker.DefaultMaxBreakers` (1024) | Origins that keep a breaker; the least recently used is dropped and restarts closed. A request the dropped breaker admitted still completes but reports no transitions, so the cap bounds origins retained, not requests in flight |
| `breaker.WithHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnCircuitStateChange` for each transition, also for `Reset` and dropping a non-closed breaker. Changes arrive in order, after the change and outside the breaker's lock, so the hook may call `breaker.State` and `Reset` |

One `gobreaker` two-step breaker per origin (scheme, host, port): an outcome admitted under an earlier state is ignored, a caller deadline expiring counts as a failure, and `breaker.State(origin)` / `Reset(origin)` inspect and clear it.

### Retry budget

`retry.NewBudget(ratio, minPerSecond, opts...)` allows each origin, over the
window, `retries + hedges <= ratio × requests + minPerSecond × window`. See
[retry budgets](resilience.md#retry-budgets).

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `ratio` (argument) | `float64` | — (required) | Retries and hedges allowed per request: 0, or within [0.001, 1000] |
| `minPerSecond` (argument) | `float64` | — (required) | Retries and hedges allowed whatever the traffic: 0, or enough for one per window. Not 0 together with `ratio` |
| `retry.WithBudgetWindow(d)` | `time.Duration` | `retry.DefaultBudgetWindow` (10 s) | Window the budget counts over, >= 1 s |
| `retry.WithBudgetMaxOrigins(n)` | `int` | `retry.DefaultBudgetMaxOrigins` (1024) | Origins that keep a count; the least recently used is dropped and restarts with its minimum |
| `retry.WithBudgetClock(now)` | `func() time.Time` | `time.Now` | Clock the window is measured with |

### Hedging

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `delay` (argument) | `time.Duration` | — (required, > 0) | Wait before each further attempt |
| `retry.WithMaxHedgedRequests(n)` | `int` | 2 | Total attempts this hedge call may launch, including the first, >= 2 |
| `retry.WithHedgeIf(fn)` | `func(*http.Request) bool` | GET only | Which requests are hedged; a custom predicate owns replay safety |
| `retry.WithHedgingHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnHedge` for each hedge sent, `OnHedgeWon` when a hedge's response is the one returned, and `OnHedgeBudgetExhausted` |
| `retry.WithHedgingBudget(budget)` | `*retry.Budget` | the `WithBudget` budget, else none | Every hedge spends from the [retry budget](#retry-budget); one it does not allow is not sent |
| `percentile` (adaptive argument) | `float64` | — (required, in (0, 1]) | Percentile of the latencies of the last 1000 hedged requests that got a response: the sample at 0-based index ⌊percentile·n⌋ of the n sorted, the largest at 1. Starts at 100 ms; from the tenth sample it is recomputed with each sample up to the 64th, then every 64 |

The first response wins and keeps its context until its body is done; the other attempts are cancelled and their bodies drained and closed. A hedge runs beside the first attempt, so it needs its own copy of the body: a request body without `GetBody` is sent once, unhedged.

### Concurrency limiter

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `maxConcurrent` (argument) | `int` | — (required, >= 1) | In-flight requests through this transport instance; clients sharing it share its slots |
| `limit.WithAcquireTimeout(d)` | `time.Duration` | 0 (wait for the request context) | Fail with `limit.ErrAcquireTimeout` after `d` without a slot |
| `limit.WithConcurrencyHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnLimiterBlocked` when a request has to wait for a slot |

A slot is held until the response body reaches EOF, returns a read error or is closed. The cap applies to this transport instance; close bodies to free slots.

### Rate limit

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `rps`, `burst` (arguments) | `float64`, `int` | — (required, `rps > 0`, `burst >= 1`) | Token bucket per origin |
| `limit.WithWait()` | — | off (fail with `limit.ErrRateLimited`) | Wait for a token under the request context; a wait past the deadline fails at once |
| `limit.WithMaxBuckets(n)` | `int` | `limit.DefaultMaxBuckets` (1024) | Origins that keep a bucket; the least recently used is dropped and restarts full |
| `limit.WithRateHook(h)` | `metrics.Hook` | the `WithMetrics` hook, else none | Receives `OnRateLimited` for each request refused with `limit.ErrRateLimited` |

### Auth

| Provider | Sends |
|----------|-------|
| `auth.NewBearer(token)` | `Authorization: Bearer <token>`, a fixed token; one that expires goes in a [token source](#automatic-bearer-refresh) |
| `auth.NewBasic(user, password)` | `Authorization: Basic …` |
| `auth.NewAPIKey(key)` / `auth.NewAPIKeyWithHeader(key, header)` | `X-API-Key: <key>` or a custom header |
| `auth.NewQueryParam(name, value)` | A query parameter |
| `auth.NewChain(providers...)` | Every provider in order |
| `auth.ProviderFunc(fn)` | Whatever `fn` sets |

A provider runs only when both the request URL's origin and its effective `Host` match the binding (scheme, host and port). Caller-supplied URLs at that origin receive credentials; other origins, including redirect destinations, do not receive that provider's additions. Existing caller headers are passed through, not scrubbed. Bindings do not authorize destinations or implement token refresh on 401. `origin.Parse` rejects URLs with userinfo, non-HTTP schemes and relative URLs. See [credential boundaries](authentication.md#origin-bound-credentials).

### Automatic bearer refresh

`auth.NewTokenSource(token, expiry, refresh, opts...)` returns a
`*auth.RefreshingTokenSource`. Empty tokens acquire on first use by default; zero expiry is
unknown. The callback receives a bounded context and must honor cancellation.
`auth.TokenTransport` borrows its sources; their owner calls `Close`.

| Option | Type | Default | Description |
|---|---|---|---|
| `auth.WithDeferredAcquisition()` | none | disabled | An empty initial token waits for explicit refresh or a 401; active refreshes are still joined |
| `auth.WithRefreshMargin(d)` | `time.Duration` | `auth.DefaultRefreshMargin` (30 s) | Nonnegative early refresh margin, capped at 10% of remaining lifetime on installation; zero disables early refresh |
| `auth.WithRefreshTimeout(d)` | `time.Duration` | `auth.DefaultRefreshTimeout` (30 s) | Positive timeout for shared refresh work, independent of caller wait deadlines |
| `auth.WithTokenClock(now)` | `func() time.Time` | `time.Now` | Clock for expiry and margin; nil is rejected |
| `auth.WithOnRefresh(fn)` | `func(context.Context, error)` | nil | Observe each completed callback before waiters resume; quick and non-reentrant; error text excludes secrets |

`auth.RefreshFunc` returns `(token string, expiry time.Time, err error)`. A nonempty
token returned with an error is retained, while the error reaches the current
waiters; this preserves rotated credentials after persistence failure.
`auth.TokenSource` requires concurrent, context-aware `Token` and `Refresh` methods.
`Token` may return empty before acquisition; successful `Refresh` must be nonempty.
`auth.TokenBinding.InitialAuth` optionally supplies a borrowed concurrent `auth.Provider`
while `Token` returns empty without error. Its credentials obey origin/authority
binding and are excluded from bearer replay.
The supplied source serializes callbacks and cancels shared work when every
waiter leaves. See [authentication](authentication.md) for replay and ownership.

### Metrics and logging

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithMetrics(hook)` | `metrics.Hook` | off | Request and response events, and every other layer's events unless that layer's own hook option (`retry.WithHook`, `cache.WithHook`, `breaker.WithHook`, `limit.WithConcurrencyHook`, `limit.WithRateHook`, `retry.WithHedgingHook`) sets another |
| `metrics.NewLatencyHook(window)` | `int` | a zero `metrics.LatencyHook` keeps `metrics.DefaultLatencyWindow` (1024) | Running count / sum / avg / min / max plus the last `window` samples (`Recent()`) |
| `metrics.NewMultiHook(hooks...)` | `...metrics.Hook` | — | Fans every event out, in the order given; nil hooks are skipped |
| `logging.NewSlogHook(logger)` | `*slog.Logger` | a nil logger logs nothing | A `logging.Hook` that writes the snapshots as [`log/slog` entries](observability.md#logging-and-redaction): one per response at `Info`, `Warn` for an error or a 5xx status, and the request and both sets of headers at `Debug` |
| `WithLogging(hook, opts...)` | `logging.Hook` | off | Detached, allowlisted request / response snapshots — no body, redirect response or TLS state — with headers and query parameters [named like a credential](observability.md#credential-names), URL userinfo and fragments redacted, in the request URL and in `Referer` / `Location` / `Content-Location`; `LogResponse` receives detached error text with request URLs, `url.Error` URLs and HTTP(S) URLs redacted (the caller receives the original, [query string included](observability.md#logging-and-redaction)). Other layers' hooks (`metrics.Hook`, `retry.Hook`, the cache hook) get the live request: do not log from them |
| `logging.WithSensitiveHeaders(names...)` | `...string` | `Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, `X-Api-Key`, `X-Auth-Token`, `X-Access-Token`, `X-Refresh-Token`, `X-Csrf-Token`, `X-Amz-Security-Token` | Headers always redacted to `logging.Redacted`, whatever `logging.WithLoggedHeaders` names, in addition to those named like a credential |
| `logging.WithLoggedHeaders(names...)` | `...string` | `Idempotency-Key`, `Access-Control-Allow-Credentials` | Headers shown although their name has a credential word; one that is always redacted stays so |
| `logging.WithSensitiveQueryParams(names...)` | `...string` | `access_token`, `id_token`, `refresh_token`, `token`, `code`, `client_secret`, `api_key`, `apikey`, `key`, `password`, `secret`, `sig`, `signature`, `x-amz-signature`, `x-amz-credential`, `x-amz-security-token`, `x-goog-signature`, `x-goog-credential` | Query parameters always redacted, whatever `logging.WithLoggedQueryParams` names, in addition to those named like a credential; an unparseable query is redacted whole |
| `logging.WithLoggedQueryParams(names...)` | `...string` | none | Query parameters shown although their name has a credential word; one that is always redacted stays so |
| `logging.WithURLRedactor(fn)` | `func(url.URL) (url.URL, error)` | none (paths visible) | Detached URL policy for request/header/error URLs; edit `Path`, with `RawPath` discarded and credential redaction enforced before/after. Error, panic, opaque input or invalid output redacts the whole URL; explicit nil is invalid |

For a stack built from the transport constructors, pass each layer its own hook option: only `NewClient` hands the client hook to the layers.

The [metrics/prometheus](../metrics/prometheus/README.md) module supplies a `metrics.Hook` that exports every event to a Prometheus registry: `prometheus.New(registerer, clientName, opts...)`. Its README has the option, metric and label tables.

### Decoding helpers

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `WithMaxResponseBytes(n)` | `int64` | `DefaultMaxResponseBytes` (10 MiB) | Largest body `Get` / `Query` / `Post` / `Put` / `Patch` / `Do` / `Delete` / `DecodeResponse` / `DecodeProblem` read; must be >= 1 |
| `WithAcceptedStatus(codes...)` | `...int` | none | Statuses outside 2xx that a typed request helper or `Delete` returns with zero `T` and a nil error in place of a `*StatusError`. Repeated options add; a code below 300 or above 999 is `ErrInvalidConfig`. `DecodeResponse` and `DecodeProblem` ignore it |
| `WithProblemErrors()` | — | off | The `*StatusError` of a typed request helper or `Delete` wraps the `*Problem` its response holds; for HEAD and other media types it wraps nothing |
| `WithProblemMediaTypes(types...)` | `...string` | `application/problem+json` always accepted | Additional exact JSON media types for problem decoding; no wildcards or parameters; does not itself enable typed problem errors. A `+json` type is a problem type; an `application/json` document is a problem only when its `type` is an absolute URI or its `title` is a string beside an integer HTTP `status`, else `ErrNotProblem` with the body replayable |
| `WithResponseCodecs(codecs...)` | `...Codec` | JSON and XML | The codecs a typed request helper advertises in its automatic `Accept`, in this order, and may decode a success with, `+json` and `+xml` types included; other media types return `ErrNoCodec`. Repeated options add; empty, nil or duplicate media types are `ErrInvalidConfig`. `DecodeResponse` and `DecodeProblem` ignore it |

Typed request helpers decode a 2xx representation; HEAD, 204 and 205 return zero `T` and a nil error. Any other status is a `*StatusError` returned with the response, unless `WithAcceptedStatus` names it. The helpers and `Delete` read the body up to `WithMaxResponseBytes` and close it whatever the outcome; `resp.Body` replays what was read, ending in `ErrResponseTooLarge` after a larger body and in the read's own error after a failed read. `DecodeResponse` instead decodes the supplied body with the supplied codec regardless of status or content type; the caller chooses when to call it, and after `ErrResponseTooLarge` the response still reads the whole body and must be closed. `T` decodes through a `*T`, as `DecodeResponse(resp, codec, &v)` does: JSON `null` leaves a pointer `T` nil, and the protobuf codec allocates the message for `Do[*pb.Msg]`. Response media types match case-insensitively, ignoring parameters; one without a codec of its own decodes with the `application/json` codec when it is a `+json` type or `text/json`, and with the `application/xml` codec when it is a `+xml` type or `text/xml`. The automatic `Accept` is set on a copy of the request, never on the caller's. `Post` / `Put` / `Patch` encode an ordinary value as JSON, `url.Values` or `NewFormBody(values)` as a form, and send a `NewBody(contentType, reader)` body as is with that `Content-Type` and any other `io.Reader` as is without one; nil or a nil pointer sends no body, and a `[]byte` is `ErrInvalidConfig` (see [request bodies](typed-calls.md#request-bodies)).

`DecodeProblem` accepts selected problem media types regardless of status and
uses the same bounded body read. `Problem` contains the five RFC 9457 members
and raw JSON `Extensions`; its `Extension(name, target)` method decodes a member
explicitly. `Status` never overrides `resp.StatusCode`. Use `errors.As` to
reach the problem a `*StatusError` wraps. See [problem details](typed-calls.md#problem-details)
for media selection, URI resolution, body ownership and privacy.

### Response cleanup

`DrainAndClose(ctx context.Context, body io.ReadCloser, maxDrainBytes int64) CleanupResult`
explicitly transfers one body's cleanup ownership. The byte budget has no
default: zero closes without reading; negative values record `ErrInvalidConfig`
and still close. The budget applies only to bytes currently exposed by the
body. `CleanupResult` contains `BytesDrained int64`, `EOF bool`, `DrainErr error`
and `CloseErr error`; reaching the budget without an `io.EOF` read does not prove
completion. Nil/typed-nil bodies and `http.NoBody` are known empty. The result
does not implement `error` or decide protocol acceptance. See
[bounded response cleanup](requests.md#bounded-response-cleanup) for error,
cancellation, privacy and single-owner lifecycle semantics.

## Errors

httpx defines sentinels, not E-codes; match them with `errors.Is`.

| Sentinel | Returned by | Caller action |
|----------|-------------|---------------|
| `ErrInvalidConfig` | constructors and helpers that validate options | Fix the configuration |
| `breaker.ErrOpen` | `breaker.Transport` | Allow recovery time; later requests may be admitted as probes |
| `limit.ErrRateLimited` | `limit.RateTransport` | Respect the rate budget; consider `limit.WithWait` |
| `retry.ErrAttemptTimeout` | `retry.Transport` with `retry.WithAttemptTimeout` | Check the origin's latency; raise the bound for an endpoint that legitimately takes longer to send its headers |
| `limit.ErrAcquireTimeout` | `limit.ConcurrencyTransport` | Release open bodies, reduce concurrency or revise the acquisition budget |
| `ErrResponseTooLarge` | `Get`, `Query`, `Post`, `Put`, `Patch`, `Do`, `Delete`, `DecodeResponse`, `DecodeProblem`, `ReadAtMost` | Use a deliberate larger bound or stream the body |
| `ErrNoCodec` | typed request helpers | Select the response media type's codec with `WithResponseCodecs`, or decode explicitly; a malformed `Content-Type`, or a body without one, also returns it |
| `transport.ErrDestinationRefused` | `transport.EgressPolicy` and guarded dialing | Review destination and trusted network configuration; never retried or counted as a circuit failure |
| `auth.ErrRefresh` | token acquisition and refresh | Classify the wrapped cause; repair credentials or persistence; error text excludes callback details |
| `auth.ErrTokenSourceClosed` | a closed token source | Stop using the source or construct an owned replacement |
| `cache.ErrCapacity` | `cache.Memory.Set` | Increase the deliberate storage limit or reduce entry size |
| `cache.ErrDisabled` | cache observer after uncertain storage mutation | Repair and purge/switch the durable namespace before replacing the transport |
| `ErrNotProblem` | `DecodeProblem` | Inspect the body using the API's own error format: untouched for an unselected media type, replaying the bytes read for an `application/json` document that is no problem |
| `ErrProblemExtensionNotFound` | `Problem.Extension` | Handle an absent optional member |
| `ErrInvalidAcceptQuery` | `ParseAcceptQuery` | The server's `Accept-Query` field is malformed; fall back to the query formats its documentation names |

None of these sentinels is retried by the default retry predicate. A later
application request may succeed after a circuit or local budget recovers;
that is separate from retrying the current call.

## API reference

### Constructors

- `NewClient(opts...) (*http.Client, error)` — the fixed decorator stack
- `NewStandard(opts...) (*http.Client, error)` / `MustNewStandard(opts...)` — defaults plus overrides
- `WithLifecycle(l)` — registers what `NewClient` or `NewStandard` constructs with a `Lifecycle`; `(*Lifecycle).Close() error` releases it (see [lifecycle](composition.md#optional-builders-and-lifecycle))
- `transport.New(opts...) (*http.Transport, error)`
- `compress.New`, `cache.New`, `breaker.New`, `retry.New`, `retry.NewHedging`, `retry.NewAdaptiveHedging`, `limit.NewConcurrency`, `limit.NewRate`, `auth.New`, `auth.NewTokenTransport`, `metrics.New`, `logging.New` — one decorator each, `(base, ...) (*T, error)`; nest them for an order of your own
- `auth.NewTokenSource(token, expiry, refresh, opts...) (*auth.RefreshingTokenSource, error)` — shared context-aware refresh
- `transport.NewEgressPolicy(allow ...netip.Prefix) *transport.EgressPolicy` — immutable address policy; `Permits` and `CheckURL` inspect inputs
- `cache.NewMemory(opts...) (*cache.Memory, error)` — bounded `cache.Store`
- `metrics.NewLatencyHook(window) (*metrics.LatencyHook, error)`, `metrics.NewMultiHook(hooks...)`
- `retry.NewBudget(ratio, minPerSecond, opts...) (*retry.Budget, error)` — per-origin cap on retries and hedges
- `logging.NewSlogHook(logger) logging.Hook` — redacted snapshots as `log/slog` entries

### Helpers

- `MethodQuery`, `Query[T]`, `CheckQueryRedirect` — [HTTP QUERY and redirect behavior](requests.md#http-query)
- `ParseAcceptQuery(h) ([]QueryMediaRange, error)` — supported query formats or `ErrInvalidAcceptQuery`
- `Get[T]`, `Post[T]`, `Put[T]`, `Patch[T]`, `Do[T]` — request and decode; `Delete` — request only
- `StatusError` — the error those return for a status outside 2xx: `Method`, `StatusCode`, `Status` and `Header`; `Unwrap` returns the `*Problem` or the body error behind it
- `NewBody(contentType, reader) Body` — a `Post` / `Put` / `Patch` body sent unencoded with its `Content-Type`; `NewFormBody(values) Body` — a URL-encoded form
- `DecodeResponse(resp, codec, v, opts...) error`, `EncodeRequest(req, codec, v) error` — sets `Body`, `GetBody` and `ContentLength` together and closes the body it replaces
- `DecodeProblem(resp, opts...) (*Problem, error)` — bounded problem-details decoding with raw extensions; `(*Problem).Extension(name, v) error` — typed extension access
- `DrainAndClose(ctx, body, maxDrainBytes) CleanupResult` — bounded remaining-body cleanup and separate drain/close observations
- `retry.WithReplaySafe(ctx) context.Context` — declares the requests made with the context safe for `retry.Transport` to replay whatever their method (see [retry](#retry))
- `retry.ResendCount(ctx) int` — which resend of its request a context belongs to: 0 for the first send, then the next number for each retry and hedge. For a transport below those layers; see [tracing](observability.md#tracing)
- `origin.Parse(url) (origin.Origin, error)`, `origin.Of(*url.URL) origin.Origin`
- `TransportStack(client) []http.RoundTripper` — the layers, outer to inner
- `compress.NewBufferPool(size) (*compress.BufferPool, error)` — a buffer pool for `compress.WithPool`

### Runtime state

- `breaker.Transport.State(origin) breaker.State` — `breaker.StateClosed`, `breaker.StateOpen` or `breaker.StateHalfOpen`, printed by `breaker.State.String`; `breaker.Transport.Reset(origin)` closes one origin's circuit
- `limit.ConcurrencyTransport.Available()`, `InFlight()`, `Capacity()` — its slots, for a gauge
- `cache.Memory.Len()`, `Bytes()` — entries and bytes held
- `metrics.LatencyHook.Count()`, `Sum()`, `Avg()`, `Min()`, `Max()`, `Recent()`, `Reset()`; `metrics.CountingHook` exposes atomic counters as fields
- `origin.Origin.IsZero()`, `origin.Origin.String()`
- `compress.BufferPool.Get()`, `Put(buf)`, `Size()`
- `Problem` marshals and unmarshals with its extensions as top-level members

### Constants

- Content codings: `compress.EncodingGzip`, `compress.EncodingDeflate`, `compress.EncodingBrotli`, `compress.EncodingZstd`, `compress.EncodingIdentity`
- Media types: `ContentTypeJSON`, `ContentTypeXML`, `ContentTypeMsgpack`, `ContentTypeProtobuf`, `ContentTypeFormURL`, `ContentTypeOctetStream`, `ContentTypeProblemJSON`
- `retry.IdempotencyKeyHeader` — the header that makes a POST or PATCH replayable
- `cache.OpRead`, `cache.OpWrite`, `cache.OpDelete` — the `cache.Operation` a `cache.Error` reports
- `retry.CauseStatus`, `retry.CauseNetwork`, `retry.CauseTimeout`, `retry.CauseUnknown` — the causes `OnRetry` receives
- Defaults the tables above cite: `DefaultTimeout`, `DefaultMaxResponseBytes`, `retry.DefaultMaxReplayBytes`, `breaker.DefaultFailureThreshold`, `breaker.DefaultSuccessThreshold`, `breaker.DefaultOpenTimeout`, `breaker.DefaultMaxBreakers`, `limit.DefaultMaxBuckets`, `retry.DefaultBudgetMaxOrigins`, `retry.DefaultBudgetWindow`, `cache.DefaultMaxBodyBytes`, `cache.DefaultMaxRetention`, `cache.DefaultRevalidateTimeout`, `cache.DefaultMaxConcurrentRevalidates`, `cache.DefaultMaxVaryVariants`, `cache.DefaultCoalesceTimeout`, `cache.DefaultMemoryMaxEntries`, `cache.DefaultMemoryMaxBytes`, `metrics.DefaultLatencyWindow`, `auth.DefaultRefreshMargin`, `auth.DefaultRefreshTimeout`

### Interfaces

| Interface | Methods | Implement to |
|-----------|---------|--------------|
| `cache.Store` | `Get(ctx, key) (*cache.Response, bool, error)`, `Set(ctx, key, value, ttl) error`, `Delete(ctx, key) error` | Back the cache with context-aware storage; values are immutable |
| `cache.QueryStore` | `cache.Store` plus `SetQuery(ctx, target, key, value, ttl) error` and `DeleteEntry(ctx, key) error` | [Revalidate one entry or invalidate a target](caching.md#query-responses) |
| `auth.TokenSource` | `Token(ctx) (string, time.Time, error)`, `Refresh(ctx, stale) (string, time.Time, error)` | Supply and coalesce bearer credentials with cancellable waits |
| `compress.Compressor` | `Compress`, `Decompress` | Add an encoding (zstd, …) |
| `Codec` | `ContentType`, `Encode`, `Decode` | Add a content type |
| `auth.Provider` | `AddAuth(*http.Request) error` | Add a credential scheme |
| `metrics.Hook` | `OnRequest`, `OnResponse`, `OnRetry(req, attempt, cause, err)`, `OnCacheHit`, `OnCacheMiss`, `OnCircuitStateChange(origin, from, to)`, `OnLimiterBlocked`, `OnRateLimited`, `OnHedge(req, attempt)`, `OnHedgeWon(req, attempt)`, `OnRetryBudgetExhausted`, `OnHedgeBudgetExhausted` | Export metrics. Methods may be added: embed `metrics.BaseHook`, whose methods do nothing, and define the events wanted |
| `logging.Hook` | `LogRequest(req)`, `LogResponse(req, resp, duration, err)` | Log redacted snapshots; `logging.NewSlogHook(logger)` writes them to a `*slog.Logger`, and `logging.StructuredHook` adapts to a `func(logging.Entry)` |
