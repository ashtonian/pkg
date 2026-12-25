# httpx

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx)

HTTP standards and resilience patterns as composable `http.RoundTripper`
layers for Go's standard `http.Client`.

Keep your client, requests and responses. Add one transport or combine layers
around your existing transport; it keeps control of connections, proxies and
TLS. [Wrapping an existing client](docs/composition.md) also preserves its
cookie jar, redirect policy and timeout.

- **Resilience:** retries with backoff and `Retry-After`, circuit breaking,
  hedging, and rate and concurrency limits.
- **HTTP caching:** freshness, ETag and Last-Modified revalidation,
  `stale-if-error` and `stale-while-revalidate`, partitioned by credential.
- **Content:** gzip and deflate decoding with optional Brotli; JSON and XML
  codecs with optional MessagePack and protobuf; RFC 9457 problem details.
- **Credentials:** bearer, basic and API-key providers bound to one origin,
  and a shared bearer refresh on expiry or 401.
- **Safety:** replay only when it is safe, bounded reads, and an outbound
  destination policy enforced at dial time.
- **Visibility:** metrics hooks and redacted request logging.

Requires **Go 1.26 or later**. APIs may change between minor releases while at `v0`.

```sh
go get github.com/ashtonian/pkg/httpx
```

## Quick Start

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/ashtonian/pkg/httpx"
)

// page is the part of the reply the program prints. httpbin answers with
// the URL it was asked for.
type page struct {
	URL string `json:"url"`
}

func main() {
	err := run(context.Background(), os.Getenv("API_URL"), os.Stdout)
	if err != nil {
		slog.Error("request", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, endpoint string, out io.Writer) (err error) {
	if endpoint == "" {
		endpoint = "https://httpbin.org/etag/httpx-demo"
	}
	// Compression, safe retries and timeouts, plus an opt-in cache whose
	// background work the Lifecycle stops.
	var background httpx.Lifecycle
	defer func() { err = errors.Join(err, background.Close()) }()
	client, err := httpx.NewStandard(httpx.WithCache(nil), httpx.WithLifecycle(&background))
	if err != nil {
		return err
	}

	for range 2 { // The server's cache headers decide: fresh hit or revalidation.
		var got page
		var resp *http.Response
		// A status outside 2xx is an error; the body is decoded and closed.
		got, resp, err = httpx.Get[page](ctx, client, endpoint)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "HTTP %d; %s\n%s\n", resp.StatusCode, resp.Header.Get("Cache-Status"), got.URL)
		if err != nil {
			return err
		}
	}
	return nil
}
```

Run `go run ./examples/quickstart` from this module. It fetches httpbin's ETag
endpoint twice; set `API_URL` to use another complete URL that answers with a
JSON object. Cache headers decide whether the second GET is a fresh hit, a
conditional revalidation or a new fetch. The
[integration tests](examples/quickstart/main_integration_test.go) exercise
retries, gzip, ETags and 304 reuse against a local HTTP server.

## Features

Every layer is a package under `github.com/ashtonian/pkg/httpx` whose
constructor takes the transport to wrap and returns an `http.RoundTripper`:
`retry`, `cache`, `compress`, `auth`, `breaker`, `limit`, `logging`, `metrics`
and `transport`, the base. A layer's options come from its package, so a
snippet that names `retry.WithMaxAttempts` imports
`github.com/ashtonian/pkg/httpx/retry`.

The snippets below are excerpts of the packages' examples, which run as tests
and appear with their setup on
[pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx#pkg-examples).

### Wrap the client you have

Copy the client and swap its transport: its timeout, redirect policy and
cookie jar stay as they were.

```go
base := existing.Transport
if base == nil {
	base = http.DefaultTransport
}
retrying, err := retry.New(base,
	retry.WithMaxAttempts(3),
	retry.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
)
if err != nil {
	return err
}
client := *existing
client.Transport = retrying
// client.Do(req) keeps existing.Timeout, CheckRedirect and Jar.
```

See [composition](docs/composition.md) for custom transports and layer order.

### Build a client in one call

`NewStandard` returns a client with compression, safe retries, 9 seconds for
each attempt to be answered and a 30-second timeout; options add layers in a
fixed order. `NewClient` adds only the layers you name. A client with a cache
owns background revalidation: give the build a `Lifecycle` and close it at
shutdown.

```go
var background httpx.Lifecycle
client, err := httpx.NewStandard(
	httpx.WithCache(nil, cache.WithStaleWhileRevalidate(time.Minute)),
	httpx.WithLifecycle(&background),
)
if err != nil {
	return err
}
defer func() { err = errors.Join(err, background.Close()) }()
```

The [client options](docs/reference.md#client) list every layer and its
default.

### Order layers yourself

Each constructor wraps the transport before it, so nesting them gives any
order. Here the cache is outermost, so a cache hit skips retry and
compression. `NewClient` with `WithTransport` puts the stack on a client with
a timeout and the [QUERY redirect check](docs/requests.md#query-redirects).

```go
compressed, err := compress.New(http.DefaultTransport)
if err != nil {
	return err
}
retrying, err := retry.New(compressed, retry.WithMaxAttempts(3))
if err != nil {
	return err
}
caching, err := cache.New(retrying, nil)
if err != nil {
	return err
}
// The cache is this code's to close: a Lifecycle owns only what
// NewClient builds.
defer func() { err = errors.Join(err, caching.Close()) }()
client, err := httpx.NewClient(
	httpx.WithTransport(caching),
	httpx.WithTimeout(10*time.Second),
)
```

### Retry safely

`retry.Transport` retries HTTP 429, 502, 503 and 504 and transient network
errors, three attempts in all by default, with exponential backoff, jitter and
`Retry-After`. It replays GET, HEAD, OPTIONS, TRACE, QUERY, PUT and DELETE. A
POST or PATCH is replayed only with an `Idempotency-Key` header, a context
from `retry.WithReplaySafe`, or `retry.WithNonIdempotent`. The caller's cancellation,
its deadline and the client's timeout are never retried.

```go
transport, err := retry.New(http.DefaultTransport,
	retry.WithMaxAttempts(3),
	retry.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
)
```

```go
req, err := http.NewRequestWithContext(retry.WithReplaySafe(ctx), http.MethodPost, searchURL, body)
```

Dial, TLS handshake and response header timeouts are retried when the client
timeout leaves room. `retry.WithAttemptTimeout` makes that room: it bounds each
attempt until its response headers arrive, so that one a server never answers
leaves time for the next. `NewStandard` sets it to 9 seconds, for three attempts
within 30. It covers uploading the body and applies to a POST that is sent only
once. For an endpoint that needs longer, raise both timeouts:

```go
client, err := httpx.NewStandard(
	httpx.WithTimeout(90*time.Second),
	httpx.WithRetry(retry.WithAttemptTimeout(25*time.Second)),
)
```

The attempt limit bounds one request. A `retry.Budget` bounds the client: it
caps retries, and hedges, at a share of the requests sent to each origin, so
one that starts failing is not sent three times its load. It is off by
default.

```go
budget, err := retry.NewBudget(0.2, 10)
if err != nil {
	return err
}
client, err := httpx.NewClient(
	httpx.WithRetry(),
	httpx.WithHedging(200*time.Millisecond),
	httpx.WithBudget(budget),
)
```

`0.2, 10` allows one retry or hedge for every five requests, and ten a second
whatever the traffic.

See [retries](docs/resilience.md#retries) for the replay and body rules,
[attempt timeouts](docs/resilience.md#attempt-timeouts) for what the bound covers
and [retry budgets](docs/resilience.md#retry-budgets) for what a budget counts.

### Fail fast and hedge

After `breaker.WithFailureThreshold` consecutive failures an origin's breaker opens:
requests fail with `breaker.ErrOpen` without being sent until
`breaker.WithOpenTimeout` passes and probes are admitted. Each scheme, host and port
has its own breaker.

```go
transport, err := breaker.New(http.DefaultTransport,
	breaker.WithFailureThreshold(2),
	breaker.WithOpenTimeout(time.Minute),
)
```

```go
resp, err = client.Do(req)
if errors.Is(err, breaker.ErrOpen) {
	fmt.Println("refused: the circuit is open")
	continue
}
```

A hedged GET that is still unanswered after the delay gets a second attempt;
the first response wins and the other attempt is cancelled.

```go
transport, err := retry.NewHedging(http.DefaultTransport, 10*time.Millisecond)
```

See [circuit breakers](docs/resilience.md#circuit-breakers) and
[hedging](docs/resilience.md#hedging).

### Limit rate and concurrency

A rate limit is a token bucket per origin: over budget a request fails with
`limit.ErrRateLimited`, or waits with `limit.WithWait`. A limiter caps the requests in
flight through it and holds each slot until the response body is closed;
`limit.WithAcquireTimeout` bounds the wait with `limit.ErrAcquireTimeout`.

```go
// One request a minute per origin, with a burst of one.
limited, err := limit.NewRate(http.DefaultTransport, 1.0/60, 1)
```

```go
limiter, err := limit.NewConcurrency(http.DefaultTransport, 1,
	limit.WithAcquireTimeout(10*time.Millisecond),
)
```

See [rate versus concurrency](docs/resilience.md#rate-versus-concurrency).

### Cache and revalidate

`cache.Transport` stores what the origin marks cacheable, serves it while
fresh, revalidates it with ETag or Last-Modified, and marks its responses with
a `Cache-Status` header. Keys include the effective URL, every request header
that holds a credential by its name, such as `Authorization`, `Cookie` and
`X-Api-Key`, and the headers named by `cache.WithIdentityHeaders`. A
`Set-Cookie` reaches only the caller whose request went to the origin.
Concurrent requests for one key share one origin request. A nil store uses a
bounded `cache.Memory`, and `Close` stops background revalidation.

```go
caching, err := cache.New(http.DefaultTransport, nil)
if err != nil {
	return err
}
client := &http.Client{Transport: caching, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
defer func() { err = errors.Join(err, caching.Close()) }()
```

See [caching](docs/caching.md) for freshness, stale responses, partitions and
storage failures.

### Negotiate compression

`compress.Transport` advertises the encodings it can decode, decodes
complete responses as they are read, and leaves partial (206) responses
encoded. gzip and deflate are built in;
[compress/brotli](compress/brotli/README.md) supplies Brotli through `compress.WithCompressor`.
Without the layer, a client keeps net/http's own gzip handling.

```go
transport, err := compress.New(http.DefaultTransport,
	compress.WithEncodings("gzip", "deflate"),
)
```

See [compression and codecs](docs/codecs-compression.md).

### Refresh bearer tokens

`auth.NewTokenSource` shares one refresh among concurrent requests. It refreshes
before expiry and after a 401, and the request is replayed once with the new
token. `WithTokenAuth` binds the source to one origin.

```go
source, err := auth.NewTokenSource(initialToken, expiresAt, refresh,
	auth.WithRefreshMargin(30*time.Second),
	auth.WithRefreshTimeout(10*time.Second),
)
if err != nil {
	return err
}
client, err := httpx.NewClient(httpx.WithTokenAuth(originURL, source))
if err != nil {
	err = errors.Join(err, source.Close())
	return err
}
// Defers run in reverse: the source closes before the connections.
defer client.CloseIdleConnections()
defer func() { err = errors.Join(err, source.Close()) }()
```

See [authentication](docs/authentication.md); the
[OAuth2 module](oauth2/README.md) adapts `golang.org/x/oauth2` grants.

### Bind credentials to an origin

`auth.Transport` adds a provider's credential only when the request's URL and
effective `Host` match the bound origin, so a request to another origin, a
redirect included, goes without it.

```go
// The token is bound to the api server's origin only.
transport, err := auth.New(
	api.Client().Transport,
	auth.Binding{URL: api.URL, Provider: auth.NewBearer("my-secret-token")},
)
```

See [origin-bound credentials](docs/security-observability.md#origin-bound-credentials).

### Restrict outbound destinations

An `transport.EgressPolicy` checks every resolved address at dial time and refuses
loopback, private, link-local and other addresses that are not globally
reachable, unless a prefix you pass allows them. A refused request fails with
`transport.ErrDestinationRefused` and is never retried.

```go
policy := transport.NewEgressPolicy()
base, err := transport.New(transport.WithEgressPolicy(policy))
```

See [egress policy](docs/egress.md).

### Send and decode typed bodies

`Get`, `Post`, `Put`, `Patch` and `Do` decode a 2xx response with the codec
its media type names, within `DefaultMaxResponseBytes` (10 MiB) unless
`WithMaxResponseBytes` sets another bound. Any other status is a
`*StatusError`, unless `WithAcceptedStatus` names it. The helper has read and
closed the body when it returns, and `resp.Body` replays it, so there is
nothing to close. `Post`, `Put` and `Patch` send a struct, map or string as
JSON and `url.Values` as a form. `NewBody` sends a reader's bytes with the
media type you name; a bare `[]byte` is refused, since nothing names its type.

```go
upload := httpx.NewBody("text/csv", strings.NewReader("id,name\n1,Alice\n"))
result, _, err := httpx.Put[ImportResult](ctx, client, importURL, upload)
if err != nil {
	err = fmt.Errorf("importing rows: %w", err)
	return err
}
```

`NewFormBody` spells out a form, which can be sent more than once.

```go
form := httpx.NewFormBody(url.Values{
	"grant_type": {"client_credentials"},
	"scope":      {"orders:read"},
})
token, _, err := httpx.Post[Token](ctx, client, tokenURL, form)
if err != nil {
	err = fmt.Errorf("requesting a token: %w", err)
	return err
}
```

`WithProblemErrors` decodes a failed response's RFC 9457 problem details into
a `*Problem` the error wraps, with its extension members readable by name.

```go
item, _, err := httpx.Get[Item](ctx, client, endpoint,
	httpx.WithProblemErrors(), httpx.WithMaxResponseBytes(1<<20))
problem, isProblem := errors.AsType[*httpx.Problem](err)
if isProblem {
	var code string
	decodeErr := problem.Extension("code", &code)
	if decodeErr != nil {
		return decodeErr
	}
	err = fmt.Errorf("getting item: %s (code %s): %w", problem.Title, code, err)
	return err
}
```

See [requests and responses](docs/requests.md).

### Query with a body

`Query` sends an HTTP QUERY with a JSON body and decodes the answer.
`CheckQueryRedirect` replays a query across a redirect only within its
origin, and `cache.WithQuery` lets the cache store the answers.

```go
items, _, err := httpx.Query[[]Item](ctx, client, endpoint, map[string]string{"status": "active"})
```

See [HTTP QUERY](docs/requests.md#http-query) and
[query responses](docs/caching.md#query-responses).

### Read within bounds

A plain `client.Do` leaves the body a stream. `ReadAtMost` buffers a complete
body up to a limit and fails with `ErrResponseTooLarge` past it, rather than
return a prefix.

```go
defer func() { _ = resp.Body.Close() }()
if resp.StatusCode != http.StatusOK {
	err = fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
	return err
}
body, err := httpx.ReadAtMost(resp.Body, 1<<20)
if err != nil {
	return err
}
```

`DrainAndClose` reads a bounded remainder before closing, so the connection
can be reused, and reports what happened.

```go
result := httpx.DrainAndClose(ctx, resp.Body, 64<<10)
err = errors.Join(result.DrainErr, result.CloseErr)
```

See [bounded response cleanup](docs/requests.md#bounded-response-cleanup).

### Observe and redact

`WithMetrics` feeds one `metrics.Hook` from every layer the client builds;
`metrics.CountingHook`, `metrics.LatencyHook` and `metrics.MultiHook` are ready to use, and
[metrics/prometheus](metrics/prometheus/README.md) exports the events to a
Prometheus registry. For your own, embed `metrics.BaseHook` and define the
events to count.

```go
hook := &metrics.LatencyHook{}
client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
```

A `logging.Hook` receives detached snapshots. A header or query parameter with a
credential word in its name, such as `X-Vault-Token` or `?jwt=`, is redacted;
`logging.WithSensitiveHeaders` hides more and `logging.WithLoggedHeaders` shows an ordinary name
the rule catches. `logging.WithURLRedactor` also rewrites what the logged URL shows.
`logging.NewSlogHook(logger)` writes the snapshots to a `log/slog` logger: one
entry per response at `Info`, or at `Warn` for an error or a 5xx status.

```go
transport, err := logging.New(base, hook,
	logging.WithURLRedactor(func(u url.URL) (url.URL, error) {
		u.Path = "/private-endpoint"
		return u, nil
	}),
)
```

The error your code gets back is net/http's and prints the URL with its query
string: log the hook's record, not that error. See
[security and observability](docs/security-observability.md#logging-and-redaction).

## Failure handling and failover

After retries are exhausted, callers receive the final HTTP response or Go
error. Check `StatusCode`: a 4xx/5xx response is not automatically a Go error.
Use `errors.Is` / `errors.As` for underlying errors and local refusals such as
`breaker.ErrOpen`, `limit.ErrRateLimited` and `limit.ErrAcquireTimeout`. Close response bodies.

**Failover to another host or region is application-owned.** Retries and
hedges repeat the same target through your transport; httpx does not select a
backup endpoint. Circuit breaking limits calls to a failing origin; stale-cache
fallback can keep permitted reads available. See [failure behavior and failover
boundaries](docs/resilience.md#failure-handling-and-failover).

## Documentation

| Need | Read |
|---|---|
| Choose which behaviors to add and when | [Use cases](docs/use-cases.md) |
| Wrap an existing client, order layers, or use a custom transport | [Composition](docs/composition.md) |
| Use ETags, freshness, stale responses and cache partition keys | [Caching](docs/caching.md) |
| Negotiate compression, preserve ranges, or add a codec | [Compression and codecs](docs/codecs-compression.md) |
| Tune retry/backoff, circuit breakers and request budgets | [Resilience](docs/resilience.md) |
| Handle statuses, stream bodies, or use optional typed helpers | [Requests and responses](docs/requests.md) |
| Manage automatic bearer refresh, cancellation and replay | [Authentication](docs/authentication.md) |
| Protect untrusted outbound destinations | [Egress policy](docs/egress.md) |
| Bind credentials, redact logs and export metrics | [Security and observability](docs/security-observability.md) |
| Look up every constructor, option, default and error | [Reference](docs/reference.md) |
| Run tests and benchmarks | [Development](docs/development.md) |

Optional modules: [OAuth2 grants](oauth2/README.md),
[Brotli](compress/brotli/README.md), [MessagePack](codec/msgpack/README.md),
[protobuf](codec/proto/README.md),
[Prometheus metrics](metrics/prometheus/README.md).
The [Gin example](examples/gin/README.md) demonstrates a complete API and client.
The [tracing example](examples/tracing/README.md) puts OpenTelemetry's HTTP
instrumentation under an httpx client.

## Configuration

httpx is a library: it reads no environment or files, and every setting is a
constructor argument or option with a default. Constructors validate them and
return errors wrapping `ErrInvalidConfig`. The
[reference](docs/reference.md#configuration) holds every option; the headline
defaults are:

| Setting | Default |
|---|---|
| Client timeout | 30 s (`DefaultTimeout`) |
| Retry attempts | 3 in all |
| Retry backoff | 100 ms to 10 s, ×2, jitter 0.1 |
| Attempt timeout | none; `NewStandard`: 9 s |
| Replayable body | 1 MiB (`retry.DefaultMaxReplayBytes`) |
| Breaker opens after | 5 consecutive failures |
| Breaker stays open | 30 s |
| Breaker closes after | 2 successful probes |
| Hedged attempts | 2 per call |
| Retry budget | off; counts over 10 s (`retry.DefaultBudgetWindow`) |
| Cached body | 1 MiB (`cache.DefaultMaxBodyBytes`) |
| Cache retention | 24 h |
| Background revalidation | 8 at once, 30 s each |
| `cache.Memory` | 1024 entries, 64 MiB |
| Typed decode | 10 MiB (`DefaultMaxResponseBytes`) |
| Token refresh | 30 s before expiry, 30 s timeout |
| Origins with a breaker, a rate budget or a retry budget | 1024 (`breaker.DefaultMaxBreakers`, `limit.DefaultMaxBuckets`, `retry.DefaultBudgetMaxOrigins`) |

## Operations

- **Runtime state.** `breaker.Transport.State(origin)` reports an origin's
  breaker; `limit.ConcurrencyTransport.InFlight` and `Capacity` and `cache.Memory.Len`
  and `Bytes` suit gauges.
- **Metrics.** One `metrics.Hook` receives requests, responses, retries with
  their cause, cache hits and misses, breaker state changes, waits for a
  concurrency slot, rate-limit refusals, hedges, and the retries and hedges
  a retry budget did not allow. Keep labels bounded: no raw URLs, credentials
  or user IDs. The [metrics/prometheus](metrics/prometheus/README.md) module
  is a hook that does, for a Prometheus registry.
- **Tracing.** httpx starts no spans. OpenTelemetry's HTTP instrumentation
  goes under every layer, as the base transport, so each attempt is one
  client span; `retry.ResendCount` numbers the retries and hedges for it. See
  [tracing](docs/security-observability.md#tracing).
- **Cache storage failures.** `cache.WithOnError` receives each `cache.Error`.
  A store failure on a write or an invalidation disables that key's
  coordination stripe, though a write refused with `cache.ErrCapacity` does
  not; the response still reaches the caller.
- **Local refusals.** `breaker.ErrOpen`, `limit.ErrRateLimited`, `limit.ErrAcquireTimeout`
  and `transport.ErrDestinationRefused` mean the request was not sent; the
  [troubleshooting table](docs/security-observability.md#troubleshooting) says
  what to check for each.
- **Shutdown.** Close response bodies, then the cache or the build's
  `Lifecycle`, then the client's idle connections. An open body holds its
  connection and any limiter slot.

## Security

- **Credentials** go only to the origin they are bound to.
- **Cache partitions** follow the request headers whose names say they hold a
  credential, and the identity headers you configure. An identity the transport
  carries, such as an mTLS certificate, needs a store of its own.
- **Untrusted URLs** belong behind an `transport.EgressPolicy`, which checks the
  resolved address rather than the name.
- **Logs** get redacted copies through `logging.Hook`, and
  `logging.NewSlogHook` writes them to `log/slog`. Other hooks receive the
  live request: do not log from them.
- **Replay** of a POST or PATCH needs an explicit signal, since an opt-in does
  not make the server deduplicate.
- **Reads** are bounded wherever httpx buffers: typed decoding, problem
  details, replay and the cache.

## Dependencies

- `github.com/sony/gobreaker/v2` v2.4.0: the circuit breaker's state machine.
- `golang.org/x/time` v0.16.0: the rate limiter's token bucket.

The optional modules carry their own: `golang.org/x/oauth2` (oauth2),
`github.com/vmihailenco/msgpack/v5` (codec/msgpack),
`google.golang.org/protobuf` (codec/proto), `github.com/andybalholm/brotli`
(compress/brotli) and `github.com/prometheus/client_golang`
(metrics/prometheus).

## Build and test

Tests are tagged, except the examples, so plain `go test ./...` runs only the
examples. From this module:

```sh
GOWORK=off go vet -tags=unit,integration ./...
GOWORK=off go test -tags=unit -race -count=1 ./...
GOWORK=off go test -tags=integration -race -count=1 ./...
```

[Development](docs/development.md) covers the test lanes and benchmarks.

## Code map

- Package root: the builders (`client.go`), the typed helpers and the codecs.
- `transport/`, `retry/`, `cache/`, `compress/`, `auth/`, `breaker/`, `limit/`,
  `logging/`, `metrics/`, `origin/`: one package per layer.
  [Development](docs/development.md#code-map) lists every file.
- `internal/`: what the layers share.
- `docs/`: the guides and the reference.
- `examples/quickstart`, `examples/gin`: runnable programs with integration tests.
- `examples/tracing`: OpenTelemetry's HTTP instrumentation as the base
  transport, with an integration test.
- `codec/`, `compress/`, `metrics/`, `oauth2/`: the optional modules.
- `internal/bench`: the comparison benchmarks.

## License

[MIT](LICENSE).
