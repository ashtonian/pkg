# httpx/metrics/prometheus

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/metrics/prometheus.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/metrics/prometheus) · [Changelog](CHANGELOG.md)

Prometheus metrics for an [httpx](../../README.md) client, over
[`github.com/prometheus/client_golang`](https://github.com/prometheus/client_golang).
Use it when the service already exposes a Prometheus registry and its
outbound HTTP calls should be on it.

- **One hook, every layer.** A `Hook` is a `metrics.Hook`. Given to
  `httpx.WithMetrics`, it receives requests and responses, retries, cache
  results, breaker changes, limiter waits, rate-limit waits and refusals,
  hedges and the resends a retry budget refused.
- **Bounded labels.** Every label value comes from a fixed set. A URL, path,
  query or header never becomes a label, and the origin does only through a
  function that maps it to a set you bound.
- **Your registry.** `New` registers on the `Registerer` it is given and
  nowhere else. The hook is one Prometheus `Collector`, so the same
  `Registerer` can unregister it.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/metrics/prometheus
```

## Quick start

Build the hook once, on the registry the service scrapes, and give it to the
client. The lines are the start of [`Example`](example_test.go).

The package is named `prometheus`, as the client library it wraps is, and a
caller needs both. Import the library under another name; the examples here use
`prom`:

```go
"github.com/ashtonian/pkg/httpx"
"github.com/ashtonian/pkg/httpx/metrics/prometheus"
"github.com/ashtonian/pkg/httpx/origin"
prom "github.com/prometheus/client_golang/prometheus"
```

`registry` is the `prom.Registerer` the service scrapes, here a
`prom.NewRegistry()`:

```go
hook, err := prometheus.New(registry, "billing")
if err != nil {
	return err
}
client, err := httpx.NewClient(
	httpx.WithMetrics(hook),
	httpx.WithRetry(),
	httpx.WithTimeout(10*time.Second))
if err != nil {
	return err
}
defer client.CloseIdleConnections()
```

`"billing"` is the value of the `client` label on every metric.

## Usage

### Name each client

The client name tells one client's metrics from another's on the same
registry. Give each client its own hook and name, or give one hook to
several clients that should be counted together. Two hooks with the same
name on one registry are refused: build the hook where the registry is
built, and keep it for the life of the process.

A stack built from the transport constructors has no `WithMetrics`: pass the
hook to `metrics.New` and to each layer's own option (`retry.WithHook`,
`cache.WithHook`, `breaker.WithHook`, `limit.WithConcurrencyHook`,
`limit.WithRateHook`, `retry.WithHedgingHook`).

### Label by origin

Without an option there is no `origin` label, because the hosts a client
calls are not a bounded set. `WithOriginLabel` adds one from a function that
names the origins the service knows and gives every other one a single
value. The lines are the start of
[`ExampleWithOriginLabel`](example_test.go).

```go
billing, err := origin.Parse("https://billing.example.com")
if err != nil {
	return err
}
originLabel := func(o origin.Origin) string {
	if o == billing {
		return "billing"
	}
	return "other"
}
hook, err := prometheus.New(registry, "payments", prometheus.WithOriginLabel(originLabel))
if err != nil {
	return err
}
```

The function must return the same value for the same origin. The hook keeps
the label of the first 256 scheme and host pairs its requests name, each of
264 bytes at most, and calls the function once for each; for any other
request and for every circuit metric it calls the function on each event, so
keep it to a comparison or a map lookup. A request without an http or https
URL has the zero `origin.Origin`. Every hook on one registry must make the
same choice, with or without the label.

### Query the metrics

```promql
# Share of requests that returned an error, by client.
sum by (client) (rate(httpx_request_errors_total[5m]))
  / sum by (client) (rate(httpx_request_duration_seconds_count[5m]))

# 99th percentile duration of the wrapped round trip, including errors.
histogram_quantile(0.99, sum by (client, le) (rate(httpx_request_duration_seconds_bucket[5m])))

# Origins whose breaker is not closed right now.
sum by (client, state) (httpx_circuit_breakers_tripped) > 0

# Share of cache lookups answered from storage.
sum by (client) (rate(httpx_cache_requests_total{result!="miss"}[5m]))
  / sum by (client) (rate(httpx_cache_requests_total[5m]))

# Retries per request.
sum by (client) (rate(httpx_retries_total[5m]))
  / sum by (client) (rate(httpx_request_duration_seconds_count[5m]))

# 99th percentile duration of one attempt: an origin that is slow, where the
# request duration also grows with every retry.
histogram_quantile(0.99, sum by (client, le) (rate(httpx_attempt_duration_seconds_bucket[5m])))

# Seconds of waiting for a rate limiter token, per second of running.
sum by (client) (rate(httpx_rate_wait_seconds_sum[5m]))
```

## Metrics

Every metric has the `client` label, and the `origin` label when
`WithOriginLabel` is set. "Series" is the most one client name can export,
before the `origin` label multiplies it by the number of values its function
returns.

| Metric | Type | Labels | Series | Meaning |
|---|---|---|---|---|
| `httpx_requests_in_flight` | gauge | — | 1 | Round trips in progress |
| `httpx_request_duration_seconds` | histogram | `method`, `status_class` | 77 histograms | Time until the wrapped RoundTrip returns a response or an error |
| `httpx_attempt_duration_seconds` | histogram | `method`, `status_class` | 77 histograms | Time until each attempt the retry layer sent returned a response or an error; needs `httpx` v0.16.0 |
| `httpx_request_errors_total` | counter | `method`, `reason` | 110 | Round trips that returned an error and no response |
| `httpx_retries_total` | counter | `method`, `cause` | 44 | Retries scheduled before backoff, even if the wait is canceled |
| `httpx_cache_requests_total` | counter | `result` | 3 | Requests the cache answered from storage, or could not |
| `httpx_circuit_transitions_total` | counter | `from`, `to` | 5 | Circuit breaker state changes |
| `httpx_circuit_breakers_tripped` | gauge | `state` | 2 | Origins whose breaker is open or half-open |
| `httpx_limiter_blocked_total` | counter | — | 1 | Requests that waited for a concurrency slot |
| `httpx_rate_limited_total` | counter | — | 1 | Requests the rate limiter refused |
| `httpx_rate_wait_seconds` | histogram | — | 1 histogram | How long requests that found no rate limiter token free had to wait for one |
| `httpx_hedges_total` | counter | — | 1 | Hedge attempts sent |
| `httpx_hedges_won_total` | counter | — | 1 | Responses that came from a hedge and not from the first attempt |
| `httpx_budget_exhausted_total` | counter | `kind` | 2 | Retries and hedges the retry budget did not allow |

A histogram exports one series per bucket and three more: 14 with the
duration's default buckets, 16 with the rate wait's.

| Label | Values |
|---|---|
| `client` | The name given to `New` |
| `origin` | What the `WithOriginLabel` function returns, with any bytes that are not UTF-8 replaced by U+FFFD |
| `method` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `CONNECT`, `OPTIONS`, `TRACE`, `QUERY`; any other method is `other` |
| `status_class` | `1xx`, `2xx`, `3xx`, `4xx`, `5xx`; `other` for a status outside 100 to 599; `error` when the round trip returned an error |
| `reason` | `circuit_open`, `rate_limited`, `limiter_timeout`, `attempt_timeout`, `destination_refused`, `auth_refresh`, `canceled`, `deadline_exceeded`, `timeout`, `other` |
| `cause` | `status`, `network`, `timeout`, `unknown` |
| `result` | `fresh`, `stale`, `miss` |
| `from`, `to` | `closed`, `open`, `half-open` |
| `state` | `open`, `half-open` |
| `kind` | `retry`, `hedge` |

What the request metrics measure:

- **A request is one call to the wrapped `RoundTrip`.** With `WithMetrics`
  the timer includes retries, backoff, hedges, limiter waits and cache work,
  including any body buffering before return. It excludes body reads by
  the caller after return.
- **A retry is counted when scheduled.** Canceling during backoff can leave
  one retry on the counter with just the initial attempt sent.
- **A cache hit is a request**, under the stored response's status class
  and with a short duration.
- **`status_class="error"`** counts a round trip with no response; its
  reason is on `httpx_request_errors_total`. An HTTP failure status is a
  response and counts under `4xx` or `5xx`.
- **A request the open breaker refuses** is an error with reason
  `circuit_open`. The breaker reports only its state changes.
- **A request held for a rate limiter token** under `limit.WithWait` is
  observed in `httpx_rate_wait_seconds` when its wait begins, with the time
  to its token. One whose context ends during the wait is still counted
  with that time. One that a 429 holds longer under `limit.WithServerPause`
  is observed again with the added time, so the sum stays the time waited
  and the count can exceed the requests. A request that finds a token free
  is not observed, and one whose wait would pass its deadline is counted in
  `httpx_rate_limited_total` instead.
- **A request the client's `WithTimeout` ends** has reason
  `deadline_exceeded`, like one that runs past its caller's deadline. The
  reason comes from the error and, when the error names neither a
  cancellation nor a deadline, from the request's context.

Without the `origin` label, the series that have no `method` label are
exported at zero from the start, so a rate or an alert on them has a first
sample. With it, and for the series that have a `method` label, a series
appears at its first event.

## Documentation

- [Metrics](../../docs/observability.md#metrics): the events a
  `metrics.Hook` receives and what each means.
- [Resilience](../../docs/resilience.md): the retry, breaker, limiter and
  hedging layers the metrics describe.
- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/metrics/prometheus#pkg-examples):
  the examples with their servers.

## Configuration

| Setting | Type | Default | Description |
|---|---|---|---|
| `New(reg, client, opts...)` | the Prometheus client's `Registerer`, `string` | — | Registers the metrics on `reg` under the client name `client`; both are required |
| `WithOriginLabel(fn)` | `func(origin.Origin) string` | no `origin` label | Adds an `origin` label with the value `fn` returns; `fn` must return values from a bounded set, and the same value for the same origin: the hook keeps the labels of up to 256 scheme and host pairs |
| `WithDurationBuckets(bounds...)` | `...float64` | the Prometheus client's `DefBuckets`: 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10 | Upper bounds, in seconds, of the buckets of the request and attempt duration histograms: at least one, each larger than the one before |
| `WithRateWaitBuckets(bounds...)` | `...float64` | `DefBuckets`, then 30 and 60 | Upper bounds, in seconds, of the rate wait histogram's buckets: at least one, each larger than the one before |

The metric names and the `httpx_` prefix are fixed.

## Operations

The hook holds no connections or goroutines. Each event looks up one to
three series by their label values and updates each atomically, on the
goroutine that reports the event; nothing is logged.

- **`New` returns the Prometheus client's `AlreadyRegisteredError`.** Two hooks have the
  same client name on one registry. Build the hook once and give it to each
  client, or name the clients differently. A rebuilt client reuses its hook;
  to replace the hook, `Unregister` the old one first.
- **`New` returns "has different label names or a different help string".**
  The hooks on one registry differ in `WithOriginLabel`, or the program
  links two versions of this module. Check that every `New` on the registry
  passes the option or none does.
- **`New` returns `httpx.ErrInvalidConfig`.** The registerer is nil, the
  client name is empty, `WithOriginLabel` was given nil, or the buckets do
  not increase. The message names which.
- **The series count keeps growing.** The `WithOriginLabel` function returns
  an unbounded set, usually the host itself. Run
  `count by (origin) (httpx_requests_in_flight)`: if it lists hosts the
  service does not name, map them to one value.
- **Retry, cache or breaker metrics stay at zero.** Check that the client
  has that layer, and that the hook went to `httpx.WithMetrics`. A stack
  built from constructors needs the hook on each layer's own option.
- **`httpx_requests_in_flight` stays high.** Requests are waiting for
  headers, a concurrency slot, a rate limiter token or a retry's backoff.
  Compare `httpx_limiter_blocked_total`, `httpx_rate_wait_seconds` and
  `httpx_retries_total` over the same window, then the upstream's latency.
- **Requests are slow and nothing fails.** A client built with
  `limit.WithWait` holds requests to its rate. Read
  `rate(httpx_rate_wait_seconds_sum[5m])`: near the number of concurrent
  callers, they spend their time waiting for tokens, and the rate is set
  below what they send.
- **`status_class="error"` rises.** Group `httpx_request_errors_total` by
  `reason`:

| Reason | The request | Check |
|---|---|---|
| `circuit_open` | Was refused by an open breaker | `httpx_circuit_transitions_total{to="open"}` and the upstream's failures before it |
| `rate_limited` | Was refused by the client's rate limiter | The `WithRateLimit` rate against the request rate |
| `limiter_timeout` | Waited for a concurrency slot past `WithAcquireTimeout` | `httpx_requests_in_flight` against the limiter's size |
| `attempt_timeout` | Had its last attempt outlast `WithAttemptTimeout` | The upstream's latency against the attempt timeout |
| `destination_refused` | Was stopped by the egress policy | The address the host resolved to against the policy's prefixes |
| `auth_refresh` | Could not get a token | The token endpoint and the token source's own errors |
| `canceled` | Was cancelled by its caller | Whether callers gave up because the upstream was slow |
| `deadline_exceeded` | Ran past the caller's deadline or the client's timeout | `WithTimeout` and the callers' deadlines against the duration histogram |
| `timeout` | Hit a network timeout: dial, TLS handshake or response headers | The base transport's timeouts and the upstream's health |
| `other` | Failed some other way: a refused or reset connection, a name that did not resolve, a TLS handshake that failed | The client's logs, where the error text is |

## Security

- **What the hook reads.** The request's method, the origin of its URL and
  whether its context has ended; the response's status code; and which
  sentinel an error matches, or whether it is a network timeout. It never
  reads a header, a body, a path, a query or an error's text, so none of
  them can reach a label.
- **What a scrape reveals.** The client names, and the origin labels when
  `WithOriginLabel` is set. Choose names that may be shown to whoever can
  read the metrics endpoint.
- **The origin function is the one place a label can become unbounded.** A
  function that returns the host of every request lets whoever controls the
  URLs create series without limit, which is a memory cost in the process
  and in Prometheus. Return a fixed value for every origin the service does
  not name.

## Dependencies

- `github.com/ashtonian/pkg/httpx`: the `metrics.Hook` interface and the
  events, at the version `go.mod` requires.
- `github.com/prometheus/client_golang` v1.25.0: the collectors and the
  registry interface.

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
| `prometheus.go` | `Hook`, its options, its metrics and the label values |
| `example_test.go` | The examples the README quotes |
| `gather_test.go` | Scrapes a registry into series for the tests |
| `prometheus_test.go` | Unit tests: each event's series, the label sets, configuration and registration |
| `prometheus_integration_test.go` | A client with a retry, a cache and a breaker against a loopback server, then a scrape |

## License

[MIT](LICENSE).
