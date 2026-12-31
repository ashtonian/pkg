# Resilience

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md)

## Retries

Wrap your transport to add retries to an ordinary `http.Client`:

```go
transport, err := retry.New(http.DefaultTransport,
	retry.WithMaxAttempts(3),
	retry.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
)
if err != nil {
	return err
}
client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
```

`retry.New` defaults to three total attempts. The default statuses are
429, 502, 503 and 504. Transient network errors retry too: a refused, reset or
aborted connection, a broken pipe, EOF, and a dial, TLS handshake, response
header or [attempt](#attempt-timeouts) timeout. The caller's cancellation, its
deadline and `http.Client.Timeout` stop retries, whatever the predicate
returns; ending an attempt takes a base transport that honors the request's
context, as Go's does. `retry.WithRetryOn(codes...)` and
`retry.WithRetryIf(fn)` are alternatives that set the same predicate, so the last
one given applies: `retry.WithRetryOn` replaces the default statuses and keeps
retrying transient network errors, and `retry.WithRetryIf` replaces the whole
predicate. Safe replay
and body availability still apply to either.
`transport.ErrDestinationRefused` is never retried, including with a custom predicate.

Automatic replay is allowed for GET, HEAD, OPTIONS, TRACE, QUERY, PUT and DELETE,
a request carrying `Idempotency-Key`, or a request whose context declares it
replay-safe. POST/PATCH without either are sent once unless you explicitly
select `retry.WithNonIdempotent`, which covers every request through the
transport. A key is only safe when the server actually deduplicates it;
httpx cannot make an arbitrary write idempotent.

`retry.WithReplaySafe(ctx)` declares one request safe to replay, for a POST whose
repetition the server makes harmless, such as a search or list sent as a
body because its criteria do not fit in a URL:

```go
req, err := http.NewRequestWithContext(retry.WithReplaySafe(ctx), http.MethodPost, searchURL, body)
```

The declaration is a context value, so it holds for every request made with
that context or one derived from it: derive it for the one request rather
than for a whole operation. A token refresh the request starts is a request
of its own and does not inherit it. Like a key, the declaration grants
permission to replay; it deduplicates nothing, so a write it declares runs
once per attempt.

`retry.WithRetryIf` replaces the condition for a retry. Call `retry.IsRetryable`,
the default one, to add to it:

```go
retry.WithRetryIf(func(resp *http.Response, err error) bool {
	if retry.IsRetryable(resp, err) {
		return true
	}
	failed := err == nil && resp.StatusCode == http.StatusInternalServerError
	return failed
}),
```

Requests with trailers are sent once. A body can populate trailers as it
streams, and `GetBody` cannot reproduce those updates for a retry or hedge.

`GetBody` supplies a fresh body per attempt. `EncodeRequest` sets it, as does
`http.NewRequest` for `*bytes.Buffer`, `*bytes.Reader` and `*strings.Reader`.

Otherwise retry records bytes as sent. Replay requires a clean `io.EOF` and
a match for any positive `Content-Length`. A wrapped EOF counts as a read
error. `retry.WithMaxReplayBytes` (1 MiB) limits only the recording.

Backoff is exponential with jitter above or below the computed delay, capped
by the maximum wait. A valid `Retry-After` is the least the next attempt
waits. When it is longer than the backoff it sets the wait, with jitter only on
top: at the default 0.1, `Retry-After: 10` waits 10 to 11 seconds, so the
clients a server turned away together do not return together. When it is
shorter, zero, negative or a date in the past, the backoff applies. When the
`Retry-After` itself exceeds the configured maximum, or the wait would outlast
the remaining deadline, httpx returns the last response without another
attempt. Code that waits by itself reads the header with
`retry.ParseRetryAfter`. Numeric bounds saturate instead of wrapping. Tune the attempt count,
the attempt timeout and backoff together with the overall timeout, not
independently.

### Attempt timeouts

A retry needs time left to run in. `NewStandard` gives each attempt 9 seconds to
be answered, so three attempts and their backoff fit in its 30-second client
timeout, and a server that accepts a request and never answers is retried.

`NewClient` with `WithRetry`, and `retry.New`, set no such bound. There only the base transport limits an attempt: `transport.New`
allows 30 seconds to dial, 10 for the TLS handshake and 30 for the response
headers. With a client timeout of 30 seconds, `NewClient`'s default, a stalled
server uses the whole budget on the first attempt, and only failures that come
back quickly are retried. Set `retry.WithAttemptTimeout` to give each attempt a share.

An attempt that needs longer than the bound fails, so choose it from the slowest
answer you accept. A `WithTimeout` over 30 seconds says that answers may take that
long, so `NewStandard` then sets no bound and the base's header timeout becomes as
long as the client's. A slow endpoint or a large upload needs nothing else, and a
stalled server is not retried. To retry it, give each attempt a share again:

```go
client, err := httpx.NewStandard(
	httpx.WithTimeout(90*time.Second),
	httpx.WithRetry(retry.WithAttemptTimeout(25*time.Second)),
)
```

`WithRetry(retry.WithAttemptTimeout(0))` removes `NewStandard`'s bound and keeps its
retries. `WithoutRetry()` removes both: each request is sent once.

- **What it covers.** Everything from sending the attempt until its response
  headers arrive: the connection, uploading the request body, and waits in the
  layers inside the retry for a limiter slot or a rate token under `limit.WithWait`.
  Reading the response body is not bounded.
- **Which requests.** Every attempt, including the only one of a request that
  may not be replayed.
- **When it runs out.** The attempt is cancelled and retried like any other
  timeout, reported as `retry.CauseTimeout`, and counted by a circuit breaker
  inside the retry as the origin's failure. If it was the last, the error
  matches `retry.ErrAttemptTimeout`, names the attempt, and is a `net.Error` whose
  `Timeout()` is true.

## Retry budgets

The attempt limit bounds one request. It does not bound a client: when an
origin starts failing, every request retries, and at three attempts the origin
is sent up to three times its normal load when it can least take it. A
`retry.Budget` caps what retries and hedges add, as a share of the requests
the caller makes.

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

- **What it allows.** For each origin, over a window of ten seconds
  (`retry.WithBudgetWindow`): `retries + hedges <= ratio × requests + minPerSecond ×
  window`. At `0.2, 10` that is one retry for every five requests, and a
  hundred more per window so a client that sends little can still retry.
- **What counts.** A request counts once, when the outermost layer holding
  the budget sees it, whether it is retried or not. A retry or a hedge is
  never counted as a request, in the layer that sends it or any beneath.
- **When it runs out.** The retry is not sent and the caller gets the failed
  attempt's response or error, as when the attempts run out. A hedge is not
  sent and the call goes on with the attempts already out. There is no new
  error. The metrics hook receives `OnRetryBudgetExhausted` or
  `OnHedgeBudgetExhausted`, which `metrics.CountingHook` counts.
- **What is checked first.** The attempt limit, the replay rules,
  `Retry-After` and the deadline. A retry they stop spends nothing.
- **Scope.** Each origin has its own count, so one that fails cannot spend
  what requests to the others allow. Counts are kept for 1024 origins
  (`retry.WithBudgetMaxOrigins`); beyond that the least recently used is dropped and
  starts again with its minimum. Each count is ten integers.
- **Sharing.** `WithBudget` hands one budget to the client's retry and hedging
  layers. `retry.WithBudget` and `retry.WithHedgingBudget` set it per layer, for
  separate budgets or a transport built by hand. Several clients may share
  one budget; then they share each origin's count.
- **Default.** Off with retries alone, in `NewClient` and `NewStandard`. A client
  they build with both `WithRetry` and `WithHedging` shares a budget of `0.2, 10`
  between the two, since each hedge [runs a retry sequence of its own](#hedging).
  `WithBudget(budget)` replaces it and `WithBudget(nil)` removes it.

Turn it on for a client whose traffic to an origin is large enough for its
retries to matter to that origin: a service calling another service. Leave it
off for a tool that makes a handful of requests.

A budget and a [circuit breaker](#circuit-breakers) protect differently. The
breaker opens after consecutive failures and then stops every request to the
origin. A budget never stops a request; it caps the extra ones. An origin
that fails one request in three rarely fails five in a row, so without a
[failure ratio](#circuit-breakers) the breaker stays closed while every third
request is retried. The budget is what bounds that.

## Failure handling and failover

The layers preserve `net/http`'s separation between an HTTP response and a
Go error. Retry and breaker classification are policies for handling an
attempt; they do not turn every unsuccessful HTTP status into an error. The
typed helpers above them do: a final status outside 2xx is a `*StatusError`
unless `WithAcceptedStatus` names it (see
[statuses](typed-calls.md#statuses)). "Return the response" below is what
`client.Do` gives you.

| Situation | Layer behavior and caller responsibility |
|---|---|
| Transient connection failure, or a dial, TLS handshake or response header timeout | Retry when the method/key and body permit replay. After the attempt budget, the last transport error remains available through `errors.Is` / `errors.As`. |
| Attempt outlasts `retry.WithAttemptTimeout` | Retry the same way. After the attempt budget, return `retry.ErrAttemptTimeout`. Check the origin's latency, and that the bound is longer than its slowest acceptable answer. |
| HTTP 429, 502, 503 or 504 | Retry within the attempt, backoff and deadline budgets. If the budget is exhausted or `Retry-After` is too long, return the last response; inspect its status and close its body. |
| HTTP 400, 401, 403, 404, 500 or another status outside the retry set | Return the response without retry by default. Configure `retry.WithRetryOn` / `retry.WithRetryIf` when the API's contract calls for different behavior; automatic 401 repair is available through the separate `auth.TokenTransport`; business errors stay with the application. |
| Egress refusal | Return `transport.ErrDestinationRefused` without retry or circuit failure accounting, including with custom classifiers. Review the destination and operator-owned trust prefixes. |
| Open circuit | Reject before calling the origin with `breaker.ErrOpen`; admit recovery probes after the configured interval. A cache outside the breaker can still serve usable entries. |
| Local rate or concurrency refusal | Return `limit.ErrRateLimited` or `limit.ErrAcquireTimeout`. These are not retried by default and do not count as origin failures in the recommended order. An outer cache may serve a permitted stale-if-error response instead. |
| Cancellation or expired request budget | Stop retry waits and admission waits, and return the error of the attempt it ended. Context errors retain `context.Canceled` / `context.DeadlineExceeded` for `errors.Is`. |
| Inner transport error or 5xx with a previously cached response | `stale-if-error` may serve that representation when its cache policy permits, including after an open-circuit/local admission error. Caller cancellation and expired deadlines remain errors. `Cache-Status` identifies fallback; `no-cache` and `must-revalidate` prohibit stale use, and the request's `max-age` / `min-fresh` still apply ([precedence](caching.md#request-freshness-and-stale-permissions)). |
| Failure while reading/decompressing/decoding the body | Surface it to the body reader or typed helper. Retry operates on the round trip and does not restart a response after body consumption begins. |

### Choosing a backup upstream

httpx has no built-in endpoint list, host rotation, service discovery or
cross-region failover. Retry resubmits the same target; hedging overlaps
attempts to that target; a circuit breaker records origin health but does
not choose another origin. Stale-cache fallback reuses a representation and
does not contact a backup server.

For multiple origins, select the destination in application code before
the request enters auth/cache layers, or use a load balancer behind a stable
logical origin. Carry one overall deadline across the operation, preserve
safe body replay and server idempotency, and bind credentials/cache identity
to the selected origin. The [composition guide](composition.md) explains
where your own transport fits and how layer order affects those policies.

## Circuit breakers

Add `breaker.New` for a persistently failing upstream. Each
scheme/host/port has its own breaker. Five consecutive failures open it by
default; after 30 seconds it admits two half-open probes, and two successes
close it. Go errors returned by the wrapped transport and 5xx responses are
failures by default. Caller cancellation and `transport.ErrDestinationRefused` are
excluded before any custom classifier; deadline expiration
counts as a failure. An outcome that arrives after its breaker changed state is
ignored. Rate/concurrency rejection is kept outside the breaker
by the recommended layer order; a stack built in a different order can
count local refusals as failures.

```go
transport, err := breaker.New(http.DefaultTransport,
	breaker.WithFailureThreshold(2),
	breaker.WithOpenTimeout(time.Minute),
)
```

While the breaker is open a request fails with `breaker.ErrOpen` without
being sent:

```go
resp, err = client.Do(req)
if errors.Is(err, breaker.ErrOpen) {
	fmt.Println("refused: the circuit is open")
	continue
}
```

Consecutive failures do not find an origin that fails every other request. Add a
failure ratio to open on the share that fails, over the last ten seconds
(`breaker.WithFailureWindow`) and once enough requests have completed to judge:

```go
transport, err := breaker.New(http.DefaultTransport, breaker.WithFailureRatio(0.5, 10))
```

The ratio is judged at each failure and adds to the consecutive rule; raise
`breaker.WithFailureThreshold` to open on the ratio alone. A request counts when it
completes, so a timeout longer than the window counts too. The count starts again
whenever the circuit changes state.

The bounded origin registry defaults to 1024 entries. Eviction restarts a
returning origin with a closed circuit; it is not a durable failure history
or a strict admission budget under adversarial origin churn. A single
client calling one unstable origin will not open another origin's circuit.

Use `TransportStack` to locate `*breaker.Transport` for `breaker.State(origin)` or
`Reset(origin)`. A metrics hook receives each state change through
`OnCircuitStateChange` in transition order. One caller at a time delivers
events outside the breaker lock, including changes made by other callers.
The hook can call `State` and `Reset`. Keep it short and never wait for
another request through the same transport.

At `WithMaxBreakers(n)` pending events, new requests across all origins wait
for the queue to drain below `n` or their context to end. Requests already
admitted can finish. Their outcomes, timeouts observed by `State` and
`Reset` can add events for the retained breakers while admission is paused.
The queue therefore scales with the origin cap. If requests stall, check
that the hook returns and that each request has a deadline.

Failure and success thresholds must fit an unsigned 32-bit counter, from
1 through `math.MaxUint32`.

## Rate versus concurrency

| Limit | Controls | Release/refill |
|---|---|---|
| `limit.NewRate(base, rps, burst)` | Attempts per second, per origin | Tokens refill over time; default is immediate `limit.ErrRateLimited` |
| `limit.NewRate(..., limit.WithWait())` | The same rate, with bounded waiting | Wait uses the request context; a wait past the deadline is rejected |
| `limit.NewConcurrency(base, n)` | In-flight attempts across the transport | Slot releases on response EOF, read error or Close |
| `transport.WithMaxConnsPerHost(n)` | Transport connections per host | Connections may carry several HTTP/2 requests |

```go
// One request a minute per origin, with a burst of one.
limited, err := limit.NewRate(http.DefaultTransport, 1.0/60, 1)
```

A limiter holds each slot until the response body is closed. A request waits
for one until its context ends; `limit.WithAcquireTimeout` bounds that wait
with `limit.ErrAcquireTimeout`.

```go
limiter, err := limit.NewConcurrency(http.DefaultTransport, 1,
	limit.WithAcquireTimeout(10*time.Millisecond),
)
```

Rate buckets and concurrency slots belong to each transport instance. They
do not coordinate quotas across clients or processes. The rate limiter
retains at most 1024 origins by default; an evicted origin starts with a full
bucket on its next request. Set `limit.WithMaxBuckets` for your origin count.

Put limits inside retry and hedging so each new attempt spends a token and
a slot. Put them outside the breaker so local refusal is not an upstream
failure. A hit in the cache spends neither; a background refresh goes
through the same protected network path. The optional client builders use
this order; explicit chains choose their own. See [composition](composition.md).

### Waiting out a 429

`retry.New` holds back only the request a 429 answered. The client's other
requests still go out, and some providers restart the penalty for each one. Add
`limit.WithServerPause` when several requests share a server's limit:

```go
client, err := httpx.NewClient(
	httpx.WithRetry(),
	httpx.WithRateLimit(5, 5, limit.WithWait(), limit.WithServerPause(30*time.Second)),
)
```

- **What it does.** A 429 closes its origin's bucket for as long as
  `Retry-After` asks, or for the fallback, here 30 seconds, when the header is
  missing or unreadable. Other origins are not held back. A later 429 can
  only lengthen the pause.
- **What a request does meanwhile.** With `limit.WithWait` it waits for a token
  after the pause, and one whose deadline comes first fails at once with
  `limit.ErrRateLimited`. Without `limit.WithWait` every request inside the
  pause fails that way, a retry included.
- **A request already waiting for a token** learns of the pause when that token
  comes. It then waits on, or fails if its deadline is too near.
- **After the pause** requests leave at the bucket's rate and burst.
- **Attempt timeouts.** A wait in the limiter counts against
  `retry.WithAttemptTimeout`, 9 seconds in `NewStandard`. An attempt that would
  wait longer than that fails with `limit.ErrRateLimited`, which is not retried.
- **The server sets the length.** Nothing caps the `Retry-After` of a 429, so
  give requests a deadline.
- **What can still get through.** Requests already sent when the 429 arrives,
  other clients and processes, and an origin dropped at the
  `limit.WithMaxBuckets` bound, which loses its pause.

A 503 sets no pause: the retry layer and the breaker handle it.

## Hedging

`retry.NewHedging` can improve tail latency when reads sometimes stall while spare
upstream capacity exists. Measure the tail before choosing a delay. It
starts an extra request after the delay, up to two concurrent attempts by
default. It is off by default and only GET is eligible unless you change
`retry.WithHedgeIf`. A body-bearing request needs `GetBody` so concurrent attempts
never share the same stream: one without it is sent once, unhedged.

```go
transport, err := retry.NewHedging(http.DefaultTransport, 10*time.Millisecond)
```

The first response wins, including an HTTP error status. The other attempts
are cancelled, and a response one still returns is drained and closed. The winner remains readable until
its body is finished. With retry enabled inside hedging, each hedge runs its
own retry sequence; capacity may be consumed faster than a logical-call
count suggests. A hedge is extra load of the same kind as a retry, and an
origin that slows down is hedged the most. A client built with both has a
default [retry budget](#retry-budgets); give hedging alone, or a stack built by
hand, one to cap it.

Changing `retry.WithHedgeIf` makes the application responsible for replay safety.
Hedging does not apply retry's idempotent-method/idempotency-key gate to a
custom predicate; a replayable body alone does not make a write safe.

`retry.NewAdaptiveHedging` derives the delay from a bounded latency
sample window. It is available as an individual transport; choose it only
when its observed latency distribution is appropriate for your workload.
The window holds the latencies of the requests the delay controls: those
the predicate selects and that have a replayable body, timed from the first
attempt until a response arrives, whatever its status. An eligible request
that finishes before a hedge launches still contributes its latency.
Ineligible calls and calls ending in an error, local rejection or
cancellation contribute no sample. A hedged request's latency
is its winning response's, which is at least the delay at which the hedge
launched, so hedging does not bias the percentile it is steered by. The
delay starts at 100 ms. From the tenth sample it is the sample at 0-based
index ⌊percentile·n⌋ of the last n ≤ 1000 samples sorted (the largest at
percentile 1), recomputed with each sample up to the 64th and then every 64.
Recomputations never overlap and none is dropped: one requested while
another runs follows it, so the delay trails the window by at most 64
samples plus those recorded during a computation. Recording takes no lock
and a request reads the delay with one atomic load.

All [options and defaults](reference.md#retry) are documented in the reference.
