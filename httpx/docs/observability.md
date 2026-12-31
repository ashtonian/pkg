# Logging, metrics and tracing

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#metrics-and-logging)

## Logging and redaction

`logging.New` hands a `logging.Hook` detached, bodiless snapshots.
The client-builder equivalent is `WithLogging`. Default
redaction covers headers and query parameters [named like a
credential](#credential-names), URL userinfo and fragments. The URLs in
`Referer`, `Location`, `Content-Location`, `Link` and `Refresh` receive the same
URL redaction, as do request URLs, `url.Error` URLs and HTTP(S) URLs found in
error text. Request redirect objects, response bodies and TLS state are
excluded. Hooks receive a detached sanitized error with no original cause
available through `errors.Unwrap` or `errors.As`.

In a `Link` header the URLs are each link's target and its `anchor`. The text
around a URL stays, so `rel="next"` and a `Refresh` header's seconds are
readable. A `Link` or `Refresh` value that does not fit its header's form is
replaced whole with `[REDACTED]`, as is a URL that cannot be parsed.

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
writes nothing, and a round trip that would write nothing builds no snapshot. The logging layer is outermost in `NewClient`, so there is one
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
  headers this rule matches, and hides the values of the query parameters it
  matches from its store ([identity](caching.md#identity-and-authority)). The
  logging options don't change that: name a missed header with
  `cache.WithIdentityHeaders` and a missed parameter with
  `cache.WithSensitiveQueryParams` as well.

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
It applies to request URLs, the URLs in request and response headers, and URLs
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

## Metrics

`metrics.New` reports round-trip events, and one `metrics.Hook`
receives every other layer's events as well:

- **`OnAttempt`**: an attempt the retry layer sent, the first of a request
  included, with its number, its response or error and how long it took. It
  tells a slow origin from a request that was retried, which the request's own
  duration does not. A cache hit has none. The time includes waits in the
  layers beneath retry: the rate limiter, the concurrency limiter and any
  transport of yours.
- **`OnRetry`**: a retry scheduled before the cancellable backoff and its
  cause, one of `status`, `network`, `timeout` and `unknown`.
- **`OnCacheHit`, `OnCacheMiss`**: what the cache answered.
- **`OnCircuitStateChange`**: an origin's breaker opening, probing or
  closing. Delivery is serialized and can run on another caller. See
  [circuit breakers](resilience.md#circuit-breakers) for queue limits.
- **`OnLimiterBlocked`**: a request that waits for a concurrency slot.
- **`OnRateLimited`**: a request refused with `limit.ErrRateLimited`.
- **`OnRateWait`**: a request that waits for a rate limiter token under
  `limit.WithWait`, with the time to its token, reported before the wait
  and only when no token is free. `OnLimiterBlocked` is the same report for
  a concurrency slot, and carries no length. `OnRateLimited` is for the
  requests the rate limiter turns away: without `limit.WithWait` every
  request over the limit, and with it a request whose wait would pass its
  deadline, which is refused at once and reports no wait. A 429 that
  [pauses the origin](resilience.md#waiting-out-a-429) while a request waits
  adds to its wait: `OnRateWait` reports the request again, with the added time.
- **`OnHedge`, `OnHedgeWon`**: a hedge sent, and a hedge whose response was
  the one returned.
- **`OnRetryBudgetExhausted`, `OnHedgeBudgetExhausted`**: a retry or a hedge
  that the origin's [retry budget](resilience.md#retry-budgets) did not
  allow, so it was not sent.

A metrics hook receives live requests, from every layer. Use it to count
bounded categories; do not dump their headers, URLs or errors to logs. Use
the dedicated logging hook for redacted request/response records.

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

```go
hook := &metrics.LatencyHook{}
client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
```

For Prometheus, the [metrics/prometheus](../metrics/prometheus/README.md)
module is that export: a `metrics.Hook` that registers counters, gauges and
histograms of request durations, attempt durations and waits for a rate
limiter token,
all named `httpx_…`, on a registry you give it. Every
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
- **No span for a request that is not sent.** A cache hit, an open circuit and a
  refused rate limit all answer above the base. A spent retry budget
  suppresses the next attempt. The first attempt keeps its span.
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
