# Troubleshooting

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md)

Find the symptom, then check what it names. [Errors](reference.md#errors)
lists every sentinel with what returns it, and
[failure handling](resilience.md#failure-handling-and-failover) says what
each layer does with a failure.

## A request was refused before it was sent

- **`breaker.ErrOpen`.** Check the origin's state with
  `breaker.Transport.State`, the recent failure classifications and the
  `OnCircuitStateChange` events. See
  [circuit breakers](resilience.md#circuit-breakers).
- **`limit.ErrRateLimited`.** Check the attempt rate, retries and hedges
  included, against the burst, and whether `limit.WithWait` should queue
  instead of refuse. Under `limit.WithServerPause` the error can also come
  from a [429's pause](resilience.md#waiting-out-a-429): its text says how long
  the pause or the wait still runs.
- **`limit.ErrAcquireTimeout`.** Check that callers close response bodies:
  an open body holds its slot. Then check the slot acquisition deadline.
- **`transport.ErrDestinationRefused`.** The egress policy refused the
  resolved address. Check the destination and the operator's trusted
  prefixes; it is never retried and never counts against the breaker. See
  [egress policy](egress.md#failures-and-limits).

## A request was not retried

- **`retry.ErrAttemptTimeout`.** Check the origin's latency and upload time
  against `retry.WithAttemptTimeout`, which `NewStandard` sets to 9 s unless
  `WithTimeout` is over 30 s. Time spent waiting for a limiter slot or rate
  token counts too.
- **A stalled origin was not retried.** Check that
  `retry.WithAttemptTimeout` is set and leaves room for every attempt within
  the client timeout. `NewStandard` sets none when `WithTimeout` is over 30 s.
- **A POST or PATCH did not retry.** Check for a server-supported idempotency
  key, the safe replay policy and whether the body can be replayed. See
  [retries](resilience.md#retries).
- **A failed request was not retried with attempts left.** Check
  `OnRetryBudgetExhausted`, or `metrics.CountingHook.RetryBudgetExhausted`:
  the origin's [retry budget](resilience.md#retry-budgets) is spent. If the
  origin is failing, that is the budget working. If it is healthy and the
  client sends little, raise `minPerSecond`.

## A response was not what the caller expected

- **Unexpected cached value.** Check the effective authority, every identity
  dimension, `Vary`, freshness and the `Cache-Status` header. See
  [diagnose a result](caching.md#diagnose-a-result).
- **`ErrResponseTooLarge`.** Check the decoded response size; set a
  deliberately larger bound or stream the body.
- **`ErrNoCodec`.** Check the response's content type, which may be missing
  or malformed, and the codecs the call passes with `WithResponseCodecs`:
  without it, JSON and XML. See [codecs](typed-calls.md#codecs).
- **`ErrDecode`.** The body is malformed, or does not fit the type the call
  decodes into. The error names the status, the media type and the codec's
  reason; read `resp.Body`, which replays the whole body, to see what was sent.

## Shutdown waits

Check for open response bodies and the cache's background refreshes. Cancel
the work, then close the cache or the builder's `Lifecycle` before the idle
connections. See
[builders and lifecycle](composition.md#optional-builders-and-lifecycle).
