# OpenTelemetry tracing example

Put OpenTelemetry's HTTP client instrumentation under an `httpx` client, so that every request the client sends is one client span, retries and hedges included.

## Overview

httpx starts no spans. `otelhttp.NewTransport` does, and where it sits in the stack decides what a span means:

- **Under every layer, as the base transport.** One client span for each request that goes on the wire. A retry and a hedge are spans of their own, each with its own `traceparent`, so an origin's server span hangs off the attempt it answered. A request that is never sent has no span: a cache hit, an open circuit, a refused rate limit, a spent retry budget.
- **Over every layer.** One span for the whole call. The attempts are invisible, and every attempt carries the same `traceparent`.

The [HTTP semantic conventions](https://opentelemetry.io/docs/specs/semconv/http/http-spans/#http-client-span) ask for the first: a span for each attempt, none around them, and `http.request.resend_count` on each resend. `otelhttp` cannot tell a resend from a first send. httpx can: `httpx.ResendCount(ctx)` is 0 for the first send of a request and the next number for each retry and hedge. [tracing.go](tracing.go) puts a transport of a few lines under `otelhttp` that copies that number to the span.

## Use it

Copy the transport from [tracing.go](tracing.go):

```go
// NewTransport returns base traced by otelhttp, for httpx.WithTransport.
// opts are otelhttp's; without its WithTracerProvider and WithPropagators it
// uses the global ones.
func NewTransport(base http.RoundTripper, opts ...otelhttp.Option) (http.RoundTripper, error) {
	if base == nil {
		return nil, ErrNilBase
	}
	counted := resendCount{base: base}
	traced := otelhttp.NewTransport(counted, opts...)
	return traced, nil
}

// resendCount sets http.request.resend_count on the span of a retry or a
// hedge. otelhttp cannot tell those from a first send; httpx can. It sits
// under otelhttp, where the request's context holds the span otelhttp
// started for this send.
type resendCount struct {
	base http.RoundTripper
}

func (t resendCount) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	count := httpx.ResendCount(ctx)
	if count > 0 {
		span := trace.SpanFromContext(ctx)
		span.SetAttributes(semconv.HTTPRequestResendCount(count))
	}
	resp, err := t.base.RoundTrip(req)
	return resp, err
}
```

Hand it to `httpx.WithTransport`, and keep the base to close it:

```go
base, err := httpx.NewBaseTransport()
if err != nil {
	return err
}
defer base.CloseIdleConnections()
traced, err := tracing.NewTransport(base,
	otelhttp.WithTracerProvider(provider),
	otelhttp.WithPropagators(propagation.TraceContext{}))
if err != nil {
	return err
}
client, err := httpx.NewClient(
	httpx.WithTransport(traced),
	httpx.WithRetry(httpx.WithMaxAttempts(3), httpx.WithBackoff(time.Millisecond, time.Millisecond, 1)),
)
if err != nil {
	return err
}
```

A GET whose first attempt is answered 503 then exports two client spans, which [example_test.go](example_test.go) prints:

```text
client http.response.status_code=503
client http.request.resend_count=1 http.response.status_code=200
```

## API

| Name | Behaviour |
|---|---|
| `NewTransport(base, opts...) (http.RoundTripper, error)` | `base` traced by `otelhttp`, with the resend count set on the span of each retry and hedge. `opts` are `otelhttp`'s |
| `ErrNilBase` | What `NewTransport` returns for a nil `base` |

## Configuration

The example has no settings of its own. These `otelhttp` options, passed to `NewTransport`, decide what it does:

| Option | Default | Effect |
|---|---|---|
| `otelhttp.WithTracerProvider(p)` | The global provider, which records nothing until the program sets one | Where the spans go |
| `otelhttp.WithPropagators(p)` | The global propagator, which sends nothing until the program sets one | Which headers carry the trace context. `propagation.TraceContext{}` sends `traceparent` |
| `otelhttp.WithFilter(f)` | Every request is traced | A request `f` rejects is sent without a span or trace headers |
| `otelhttp.WithMeterProvider(p)` | The global provider | Where `otelhttp`'s client metrics go, one measurement per attempt |

Pass the provider and the propagator explicitly, as the example does, instead of relying on the globals.

## Dependencies

| Module | Version | Used for |
|---|---|---|
| `github.com/ashtonian/pkg/httpx` | This checkout, through `replace` | The client and `ResendCount` |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.73.0 | The client spans and trace headers |
| `go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/trace` | v1.48.0 | The span API and the semantic conventions (v1.45.0) |
| `go.opentelemetry.io/otel/sdk` | v1.48.0 | The in-memory exporter the tests and the example read |

No external service: the tests and the example run against local `httptest` servers.

## Operations

- **A span ends with its response body.** `otelhttp` ends a span when the body is read to the end or closed. A body left open is a span that is never exported.
- **Spans count sends, not calls.** A call that is retried twice is three spans. Count resends with `http.request.resend_count`, and calls with a span of your own around the request.
- **Close the base yourself.** `otelhttp`'s transport does not forward `CloseIdleConnections`, so `client.CloseIdleConnections()` stops there. Keep the base and close its idle connections at shutdown, as the example does.
- **Health and metrics.** The example runs no server and exports no metrics of its own; `otelhttp` records its client metrics through the meter provider it is given.

| Symptom | Check |
|---|---|
| No spans at all | The tracer provider: without `otelhttp.WithTracerProvider`, the global one records nothing until the program sets it |
| A span is missing | Whether that response's body was read to the end or closed |
| One span for a retried call | Where the traced transport sits: it is the base handed to `httpx.WithTransport`, never a wrapper around the client's transport |
| No `traceparent` at the origin | `otelhttp.WithPropagators`: the global propagator sends nothing until the program sets one |
| A resend has no `http.request.resend_count` | Whether the base is the transport `NewTransport` returns, and not `otelhttp.NewTransport` alone |
| No span for a call that returned 200 | Whether it was a cache hit: `Cache-Status` on the response says so |

## Security

- **Trace headers go to every origin the client calls.** `traceparent` holds a trace id and a span id. `baggage`, when the propagator sends it, holds whatever the program put in it. For third-party origins, pass a propagator without baggage, or leave them untraced with `otelhttp.WithFilter`.
- **The URL is recorded.** `otelhttp` v0.73.0 writes `url.full` on each span. It removes userinfo and replaces the values of `X-Amz-Signature`, `X-Amz-Credential`, `X-Amz-Security-Token`, `sig` and `X-Goog-Signature`. Every other query parameter is recorded as sent, so a credential in `?api_key=` or `?access_token=` reaches the trace backend. httpx's log redaction does not apply to spans. Send credentials in headers, which `otelhttp` does not record.

## Checks

The repository workspace excludes this module, so the command sets `GOWORK=off`. The module's `go.mod` replaces httpx with this checkout's.

```sh
GOWORK=off go test -tags=integration -race ./...
```

The example runs in every lane. The integration lane sends a GET that is retried twice and asserts three client spans, each the child of the caller's span, each with the `traceparent` the origin received for that attempt, and resend counts 1 and 2 on the resends. It also asserts that a cache hit makes no span.

`make httpx-release-check` at the repository root runs the module against the candidate httpx archive instead of the checkout; see [maintaining](../../../MAINTAINING.md#module-archives).

## Code map

| Path | Responsibility |
|---|---|
| `tracing.go` | `NewTransport` and the transport that sets the resend count |
| `example_test.go` | The wiring, as a runnable example |
| `tracing_integration_test.go` | The spans and the wire headers of a retried request and of a cache hit |

See the [httpx guide to tracing](../../docs/security-observability.md#tracing) for the same reasoning beside the metrics and logging hooks.
