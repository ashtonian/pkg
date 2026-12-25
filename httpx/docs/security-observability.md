# Credentials, logging and operations

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md)

## Origin-bound credentials

`auth.New(base, auth.Binding{URL: originURL, Provider: provider})`
binds a provider to scheme, host and port; the path is ignored. Pass more
bindings for additional origins. The client-builder equivalent is
`WithAuth(originURL, provider)`. Redirects to another
origin or from HTTPS to HTTP do not receive that provider's credentials.
An overridden HTTP `Host` must also match the binding; a gateway socket URL
does not authorize credentials for every virtual host it can route to.

Providers support bearer tokens, basic auth, API-key headers and your own
`auth.Provider`. The built-in providers send the credential they were built
with and never refresh it. For a bearer token that expires, use `auth.NewTokenSource` with
`auth.NewTokenTransport` or `WithTokenAuth`: it refreshes before expiry and after
a 401. The
[authentication guide](authentication.md) covers cancellation, replay and
source ownership.
Prefer these providers for credentials instead of a custom decorator that
re-adds secrets on every redirect.

Bindings govern credentials the provider adds. Headers the caller already
put on a request, cookies managed by `http.Client`, and a custom transport's
identity remain separate concerns. Use TLS for credentials. For untrusted
destination URLs, enable `transport.WithEgressPolicy(transport.NewEgressPolicy(...))` on the base
transport. It checks resolved addresses before connecting, including redirect
connections, and disables proxies. The [egress guide](egress.md) explains trusted
network exceptions, custom dialers and the policy's limits.

When combining auth with caching, follow the [cache partitioning
rules](caching.md#identity-and-authority). Headers that hold a
[credential by their name](#credential-names) are included automatically; other
identity headers need explicit configuration. These transports do not establish application authorization
or tenant boundaries.

## Logging and redaction

`logging.New` hands a `logging.Hook` detached, bodiless snapshots.
The client-builder equivalent is `WithLogging`. Default
redaction covers headers and query parameters [named like a
credential](#credential-names), URL userinfo and fragments. `Referer`, `Location`
and `Content-Location` receive URL redaction too, as do request URLs,
`url.Error` URLs and HTTP(S) URLs found in error text. Request redirect objects,
response bodies and TLS state are excluded. Hooks receive a detached sanitized
error with no original cause available through `errors.Unwrap` or `errors.As`.

`logging.NewSlogHook(logger)` is the hook for a service that logs through
`log/slog`. It writes those snapshots and nothing else, with the request's
context, so a handler that adds ids from the context adds them here too:

```go
client, err := httpx.NewClient(
	httpx.WithLogging(logging.NewSlogHook(logger)),
)
```

| Entry | Level | Attributes |
|---|---|---|
| `outbound http response` | `Info`; `Warn` for an error or a 5xx status | `method`, `url`, `duration`, `status` when there is a response, `error` when there is one |
| `outbound http request` | `Debug` | `method`, `url`, `headers` |

With `Debug` enabled the response entry also has the response's `headers`.
The messages are fixed strings. At a logger's `Warn` level a healthy client
writes nothing. The logging layer is outermost in `NewClient`, so there is one
response entry per call whatever the retries beneath it did. A nil logger logs
nothing; the hook never falls back to `slog.Default()`.

**The caller's error is not redacted.** The caller receives the original
transport error for programmatic inspection. From an `http.Client` that is a
`*url.Error`, whose text holds the request URL with its whole query string, so
logging `err` after a failed request logs `?token=…`. Log the hook's record of
the failure instead. To log the error itself, drop the URL first: take the
`*url.Error` with `errors.AsType` or `errors.As` and log its `Err` field. That
can still quote a redirect's `Location` when net/http could not parse it.

### Credential names

A header or query parameter is redacted when one of the words of its name is a
credential word or its plural: `X-Vault-Token`, `Api-Key`, `clientSecret`,
`?jwt=`. The credential words are `password`, `passwd`, `pwd`, `pass`,
`passphrase`, `secret`, `token`, `key`, `apikey`, `accesskey`, `secretkey`,
`privatekey`, `credential`, `cred`, `auth`, `authorization`, `private`, `dsn`,
`jwt`, `bearer`, `webhook`, `signature`, `hmac`, `sas`, `salt`, `otp`, `totp`,
`passcode`, `pin`, `license`, `assertion`, `sig`, `session`, `sessionid`, `sid`
and `cookie`. The query parameter `code` is redacted too, as a whole name only:
`status_code` stays readable.

- **Words.** A name splits at every character that is neither a letter nor a
  digit, where letters meet digits, and where its case changes: `AWSAccessKeyId`
  is *aws access key id*. `monkey`, `author` and `keyspace` only contain a
  credential word, so they stay readable.
- **Names run together.** One that ends with a credential word of five letters
  or more matches (`X-Csrftoken`, `JSESSIONID`). One that ends with a shorter
  word does not. Go rewrites a header's name to `X-Authkey` however the code
  spells it, so name such a header with `logging.WithSensitiveHeaders("X-AuthKey")`.
- **Shown by default.** The rule never redacts `Idempotency-Key` and
  `Access-Control-Allow-Credentials`. The first is what traces a retry through
  the logs.
- **Hidden by mistake.** The rule leans towards redacting: a value wrongly
  hidden costs a debugging session, one wrongly shown costs a credential. Show a
  header or parameter it hides, such as `X-Cache-Key` or a `pageToken` cursor,
  with `logging.WithLoggedHeaders` or `logging.WithLoggedQueryParams`.
- **Missed.** Add an application's own names with `logging.WithSensitiveHeaders` and
  `logging.WithSensitiveQueryParams`, which win over the two options above whatever
  their order. So do the names in those options' [defaults](reference.md#metrics-and-logging),
  `Authorization` and `Cookie` among them: no option shows one.
- **The cache's key too.** `cache.Transport` keeps callers apart by the request
  headers this rule matches ([identity](caching.md#identity-and-authority)). The
  logging options don't change that: name a missed header with
  `cache.WithIdentityHeaders` as well.

### Private paths

Use `logging.WithURLRedactor` for private path components such as account IDs, download
blob IDs, notification topics or webhook tokens:

```go
transport, err := logging.New(base, hook,
	logging.WithURLRedactor(func(u url.URL) (url.URL, error) {
		u.Path = "/private-endpoint"
		return u, nil
	}),
)
```

The policy receives a detached URL value with credentials already scrubbed.
It applies to request URLs, URL-valued request and response headers, and URLs
in detached errors, including wrapped or joined `url.Error` values. Edit
`Path`; `RawPath` is cleared before and after the policy so escaped path
spelling cannot expose the original. Built-in credential redaction runs again
on the output. The live request, response and caller's original error are
unchanged.

A policy error, panic, opaque input or invalid result replaces the entire
observed URL with `[REDACTED]`; the policy's error text is never logged or
returned to the caller. The callback runs synchronously, may run concurrently
for different requests, and must return promptly. Without a policy, paths
remain visible. Arbitrary header values, context values and non-URL error
text still need application-specific handling; URL redaction cannot infer
which of that text is private.

A metrics hook receives live requests, from every layer. Use it to count
bounded categories; do not dump their headers, URLs or errors to logs. Use
the dedicated logging hook for redacted request/response records.

## Metrics

`metrics.New` reports round-trip events, and one `metrics.Hook`
receives every other layer's events as well:

- **`OnRetry`**: a retry and its cause, one of `status`, `network`, `timeout`
  and `unknown`.
- **`OnCacheHit`, `OnCacheMiss`**: what the cache answered.
- **`OnCircuitStateChange`**: an origin's breaker opening, probing or
  closing.
- **`OnLimiterBlocked`**: a request that waits for a concurrency slot.
- **`OnRateLimited`**: a request refused with `limit.ErrRateLimited`.
- **`OnHedge`, `OnHedgeWon`**: a hedge sent, and a hedge whose response was
  the one returned.
- **`OnRetryBudgetExhausted`, `OnHedgeBudgetExhausted`**: a retry or a hedge
  that the origin's [retry budget](resilience.md#retry-budgets) did not
  allow, so it was not sent.

The client builder's `WithMetrics` hands the hook to every layer. For a
stack built from constructors, pass it to each layer's own option: `retry.WithHook`,
`cache.WithHook`, `breaker.WithHook`, `limit.WithConcurrencyHook`, `limit.WithRateHook`
and `retry.WithHedgingHook`.

Methods may be added to `metrics.Hook` when a layer gains an event. Embed
`metrics.BaseHook`, whose methods do nothing, and define the ones to count,
so the implementation still compiles when that happens. `metrics.CountingHook`
tracks counts atomically; `metrics.LatencyHook` keeps running aggregates and a
bounded recent-sample window; `metrics.MultiHook` fans out. Export these to your
preferred metrics system.

For Prometheus, the [metrics/prometheus](../metrics/prometheus/README.md)
module is that export: a `metrics.Hook` that registers counters, gauges and a
duration histogram, all named `httpx_…`, on a registry you give it. Every
label value comes from a fixed set, and the origin is a label only through a
function that maps it to a set you bound. Its README lists the metrics, the
labels and what to check when one moves.

Every hook method is a plain call on the request that caused the event. A
hook that blocks holds that request, and one that panics takes it down;
nothing recovers it.

Latency measures the wrapped `RoundTrip` call. With the builder's outer
metrics layer, it includes retry/admission waits and any body buffering by
the cache. A plain network transport usually returns after headers arrive;
subsequent caller body reads and application decoding are outside the
measurement. `metrics.CountingHook.Errors` counts Go errors, so HTTP failure status
counts need explicit classification. Keep labels bounded; avoid raw URLs,
credential values, user IDs and arbitrary origin names.

## Tracing

httpx starts no spans. Put OpenTelemetry's HTTP instrumentation,
`otelhttp.NewTransport`, under every layer: wrap the base transport with it
and hand the result to `WithTransport`.

- **One client span per attempt.** The HTTP semantic conventions ask for a
  client span for each attempt to send a request, and none around them. At
  the base, a retry and a hedge are spans of their own, and each carries its
  own trace context to the origin.
- **No span for a request that is not sent.** A cache hit, an open circuit, a
  refused rate limit and a spent retry budget all answer above the base.
- **The resend count.** The conventions put `http.request.resend_count` on a
  resend, and the instrumentation cannot tell one from a first send.
  `retry.ResendCount(ctx)` can: it returns 0 for the first send of a request and
  the next number for each retry and each hedge, in one sequence when a
  request passes both layers. A transport under the instrumentation copies it
  to the span.

Around the client instead, the instrumentation makes one span for the whole
call: the attempts are invisible and every attempt carries the same trace
context. The conventions keep that for a client that cannot see its attempts.

The [tracing example](../examples/tracing/README.md) holds that wiring, its
configuration and security notes, and a test that reads the spans and the
`traceparent` each attempt carried. The transport handed to `WithTransport`
is the caller's to close.

## Troubleshooting

| Symptom | Check |
|---|---|
| `breaker.ErrOpen` | Origin state, recent failure classifications and the `OnCircuitStateChange` events |
| `limit.ErrRateLimited` | Attempt rate including retries/hedges, burst and `limit.WithWait` |
| `limit.ErrAcquireTimeout` | Whether callers close response bodies; slot acquisition deadline |
| `retry.ErrAttemptTimeout` | Origin latency and upload time against `retry.WithAttemptTimeout`, which `NewStandard` sets to 9 s and a longer `WithTimeout` does not raise; time spent waiting for a limiter slot or rate token counts too |
| A stalled origin is never retried | Whether `retry.WithAttemptTimeout` is set and leaves room for every attempt within the client timeout |
| POST/PATCH did not retry | Server-supported idempotency key, safe replay policy and body availability |
| A failed request was not retried with attempts left | `OnRetryBudgetExhausted`, or `metrics.CountingHook.RetryBudgetExhausted`: the origin's [retry budget](resilience.md#retry-budgets) is spent. If the origin is failing, that is the budget working. If it is healthy and the client sends little, raise `minPerSecond` |
| Unexpected cached value | Effective authority, all identity dimensions, `Vary`, freshness and `Cache-Status` |
| `ErrResponseTooLarge` | Decoded response size; use a deliberate larger bound or stream it |
| `ErrNoCodec` | Response content type, which may be missing or malformed, and the codecs the call passes with `WithResponseCodecs`: without it, JSON and XML |
| Shutdown waits | Open bodies and cache background refreshes; cancel work and close the cache, or the builder's `Lifecycle`, before idle connections |

See [errors](reference.md#errors), [auth options](reference.md#auth), and
[observability options](reference.md#metrics-and-logging).
