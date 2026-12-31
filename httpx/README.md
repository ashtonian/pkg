# httpx

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx) · [Changelog](CHANGELOG.md)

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
  codecs with optional CBOR, MessagePack and protobuf; RFC 9457 problem details.
- **Credentials:** bearer, basic and API-key providers bound to one origin,
  and a shared bearer refresh on expiry or 401.
- **Safety:** replay only when it is safe, bounded reads, and an outbound
  destination policy enforced at dial time.
- **Visibility:** metrics hooks and redacted request logging.

## Install

```sh
go get github.com/ashtonian/pkg/httpx
```

Requires **Go 1.26 or later**. APIs may change between minor releases while at `v0`.

## Quick start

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

## Packages

The root package builds a client and holds the typed helpers. Every layer is a
package of its own under `github.com/ashtonian/pkg/httpx`: its constructor
takes the transport to wrap and returns an `http.RoundTripper`, so a layer
works alone on a client you already have. A layer's options come from its
package: `retry.WithMaxAttempts` is in `github.com/ashtonian/pkg/httpx/retry`.

| Package | What it adds | Guide |
|---|---|---|
| `httpx` | `NewClient`, `NewStandard` and their options | [Composition](docs/composition.md), [options](docs/reference.md#client) |
| `httpx` | Typed `Get`, `Post` and the rest; [codecs](codec/README.md); problem details | [Typed calls and codecs](docs/typed-calls.md) |
| `httpx` | Bounded reads, cleanup, QUERY | [Requests and responses](docs/requests.md) |
| `transport` | The base transport and the egress policy | [Options](docs/reference.md#base-transport), [Egress policy](docs/egress.md) |
| `retry` | Retries with backoff, attempt timeouts, retry budgets, hedging | [Resilience](docs/resilience.md) |
| `breaker` | A circuit breaker per origin | [Resilience](docs/resilience.md#circuit-breakers) |
| `limit` | Rate and concurrency limits | [Resilience](docs/resilience.md#rate-versus-concurrency) |
| `cache` | The HTTP cache and its stores | [Caching](docs/caching.md) |
| [`compress`](compress/README.md) | Compression negotiation and decoding | [Compression](docs/compression.md) |
| `auth` | Credentials bound to an origin, and bearer refresh | [Authentication](docs/authentication.md) |
| `logging` | Redacted request logging | [Logging, metrics and tracing](docs/observability.md#logging-and-redaction) |
| [`metrics`](metrics/README.md) | One hook for every layer's events | [Logging, metrics and tracing](docs/observability.md#metrics) |
| `origin` | The scheme, host and port the per-origin layers key on | [Authentication](docs/authentication.md#origin-bound-credentials), [API](docs/reference.md#helpers) |

Optional modules bring one dependency each and change no client until you pass
them in: [OAuth2 grants](oauth2/README.md), [Brotli](compress/brotli/README.md),
[CBOR](codec/cbor/README.md), [MessagePack](codec/msgpack/README.md),
[protobuf](codec/proto/README.md) and
[Prometheus metrics](metrics/prometheus/README.md).

## Guides

| Need | Read |
|---|---|
| Decide which behaviours to add, and when `net/http` is enough | [Use cases](docs/use-cases.md) |
| Wrap an existing client, order layers, own what you build | [Composition](docs/composition.md) |
| Send requests, read within bounds, stream, cancel, use QUERY | [Requests and responses](docs/requests.md) |
| Decode typed values, choose codecs, read problem details | [Typed calls and codecs](docs/typed-calls.md) |
| Tune retries, budgets, breakers, limits and hedging | [Resilience](docs/resilience.md) |
| Use ETags, freshness, stale responses and cache partitions | [Caching](docs/caching.md) |
| Negotiate compression and keep ranges intact | [Compression](docs/compression.md) |
| Bind credentials to an origin and refresh bearer tokens | [Authentication](docs/authentication.md) |
| Protect untrusted outbound destinations | [Egress policy](docs/egress.md) |
| Redact logs, export metrics, trace attempts | [Logging, metrics and tracing](docs/observability.md) |
| Find what to check for an error or a symptom | [Troubleshooting](docs/troubleshooting.md) |
| Look up every constructor, option, default and error | [Reference](docs/reference.md) |
| Run the tests and benchmarks; find a file | [Development](docs/development.md) |

Runnable examples: the [quick start](examples/quickstart/main.go), a
[Gin API and its client](examples/gin/README.md), and
[OpenTelemetry tracing](examples/tracing/README.md) under an httpx client. Every
snippet in the guides is an excerpt of an example that runs as a test and
appears with its setup on
[pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx#pkg-examples).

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
| Attempt timeout | none; `NewStandard`: 9 s, none with a `WithTimeout` over 30 s |
| Replayable body | 1 MiB (`retry.DefaultMaxReplayBytes`) |
| Breaker opens after | 5 consecutive failures; a failure ratio is off |
| Breaker stays open | 30 s |
| Breaker closes after | 2 successful probes |
| Hedged attempts | 2 per call |
| Retry budget | off; with both retry and hedging, a fifth of the requests plus 10 a second; counts over 10 s (`retry.DefaultBudgetWindow`) |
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
  concurrency slot or a rate limiter token, rate-limit refusals, hedges, and
  the retries and hedges a retry budget did not allow. Keep labels bounded:
  no raw URLs, credentials or user IDs. The
  [metrics/prometheus](metrics/prometheus/README.md) module is a hook that
  does, for a Prometheus registry.
- **Tracing.** httpx starts no spans. OpenTelemetry's HTTP instrumentation
  goes under every layer, as the base transport, so each attempt is one
  client span; `retry.ResendCount` numbers the retries and hedges for it. See
  [tracing](docs/observability.md#tracing).
- **Cache storage failures.** `cache.WithOnError` receives each `cache.Error`.
  A failed write or invalidation takes 1/256 of the keys out of the cache for
  10 seconds or more, though a write refused with `cache.ErrCapacity` does not;
  the response still reaches the caller.
- **Local refusals.** `breaker.ErrOpen`, `limit.ErrRateLimited`, `limit.ErrAcquireTimeout`
  and `transport.ErrDestinationRefused` mean the request was not sent;
  [troubleshooting](docs/troubleshooting.md) says what to check for each.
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
`github.com/fxamacker/cbor/v2` (codec/cbor),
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
- `examples/quickstart`, `examples/gin`, `examples/tracing`: runnable programs
  with integration tests.
- `codec/`, `compress/`, `metrics/`, `oauth2/`: the optional modules.
- `internal/bench`: the comparison benchmarks.

## License

[MIT](LICENSE).
