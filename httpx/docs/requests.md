# Requests and responses

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md)

## Use standard requests and responses

Transport composition does not change the request API. Create requests with
`http.NewRequestWithContext`, set normal headers, and call `client.Do`:

```go
req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
if err != nil {
	return err
}
resp, err := client.Do(req)
if err != nil {
	return err
}
defer func() { _ = resp.Body.Close() }()
if resp.StatusCode != http.StatusOK {
	err = fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
	return err
}
body, err := httpx.ReadAtMost(resp.Body, 1<<20)
```

A nil error does not mean HTTP success. Handle the status codes your
application accepts, then read bytes, call your own decoder, or stream the
body. `ReadAtMost` is an optional bounded reader: it returns
`ErrResponseTooLarge` rather than treating a prefix as a complete value.
Transport layers do not impose a general response-read limit for you.
See the [complete quick start](../examples/quickstart/main.go). To decode a
bounded value into a Go type in one call, use the
[typed helpers](typed-calls.md).

Close each response body. Read it to EOF when appropriate for connection
reuse, but do not drain an unbounded stream just to reuse a connection.
Closing also releases a concurrency limiter slot or hedge winner's context.
A response httpx discards for a retry, a hedge or a revalidation is read for at
most 8 KiB more, then closed; `net/http` decides whether its connection is
reused.

## Bounded response cleanup

`DrainAndClose(ctx, body, maxDrainBytes)` is an explicit cleanup operation after
the caller finishes inspecting a body or makes its protocol decision. It reads
at most the supplied budget from the body's current position and attempts
`Close` once, including after a read error, invalid budget or cancellation.
Replace an existing drain/close sequence with this operation; do not retain a
second deferred `Close`, call it repeatedly or use the body concurrently.
It does not close the client or its transport.

```go
result := httpx.DrainAndClose(ctx, resp.Body, 64<<10)
err = errors.Join(result.DrainErr, result.CloseErr)
```

The result has `BytesDrained`, `EOF`, `DrainErr` and `CloseErr` fields. The budget
counts bytes exposed by that body, including the prefix `DecodeResponse` puts
back in front of an oversized one; it does not count earlier reads. Zero is close-only.
A negative budget or nil context records `ErrInvalidConfig` in `DrainErr`
without reading. Nil and typed-nil bodies are absent, and `http.NoBody` is known
empty; these report `EOF=true`. Other bodies report completion only when a read
returns `io.EOF`. A body exactly as long as the budget can leave `EOF=false`:
cleanup never reads an extra byte merely to prove completion. Exhausting the
budget alone is not a drain error. Repeated empty reads stop with
`io.ErrNoProgress`.

Cancellation is checked before and between reads. A context parameter cannot
interrupt an arbitrary blocking `Read` or `Close`; keep the original request
or client deadline and use a body that cooperates with cancellation. Cleanup
starts no goroutine and does not cancel the request's context.

Decide whether the response is accepted first, from its status and the
decoding the caller requires; a failure that happens only in cleanup cannot
reverse a response already accepted. `CleanupResult` is an
observation value, not an error return. Keep its read and close errors separate
from delivery control flow. They preserve their underlying identities for
`errors.Is`, but may contain private diagnostics: log bounded classifications
or error-presence flags under the application's observation policy instead of
formatting arbitrary error strings.

## Streaming and request bodies

Pass an `io.Reader` to `http.NewRequestWithContext` for uploads, and set the
representation's `Content-Type` yourself. For small JSON payloads,
`json.Marshal` plus `bytes.NewReader` works with standard Go request-body
replay. Retry needs `GetBody` or a complete body recorded within its replay
bound; see [resilience](resilience.md).

For SSE, downloads and long polling, use `client.Do`, set the appropriate
`Accept` header, process the body incrementally, and cancel/close when the
consumer stops. Leave cache and hedging off for an unbounded stream and
manage reconnection at the application layer.

## Timeouts and cancellation

An ordinary `http.Client` keeps the timeout you configure. Request-context
deadlines and cancellation propagate through the transports, including
retry/backoff waits and rate-limit admission. Choose a total budget that
includes connection setup, redirects, attempts and response-body reads.

The optional `NewClient` and `NewStandard` builders default to a 30-second
overall timeout. `transport.New` separately bounds dialing, TLS
handshakes and response headers (30 seconds), and `WithRetry(retry.WithAttemptTimeout(d))`
bounds [each attempt](resilience.md#attempt-timeouts): 9 seconds in `NewStandard`,
uploads and requests that are sent once included.

For an endpoint that takes longer, raise `WithTimeout`. A timeout over 30 seconds
is also how long the server may take to answer: the header timeout becomes as
long, and `NewStandard` bounds no attempt, unless you set either yourself.
`WithTimeout(0)` disables the client-wide timeout and neither of those bounds, so
a stalled server still fails. A long poll without a client timeout also needs
`WithBaseTransport(transport.WithResponseHeaderTimeout(d))` and, with `NewStandard`,
`WithRetry(retry.WithAttemptTimeout(0))` or `WithoutRetry()`. When wrapping your own
base transport, its connection settings remain in effect.

## HTTP QUERY

`Query[T]` sends a read request with a JSON body. Check that the origin
and proxies support [QUERY](https://www.rfc-editor.org/rfc/rfc10008.html).

```go
items, _, err := httpx.Query[[]Item](ctx, client, endpoint, map[string]string{"status": "active"})
if err != nil {
	err = fmt.Errorf("querying active items: %w", err)
	return err
}
```

A nil body returns `ErrInvalidConfig`. A reader must hold encoded JSON. For
another format pass a [`NewBody` or a form](typed-calls.md#request-bodies), or use
`MethodQuery`, `EncodeRequest` and `Do[T]`.
[Retries](resilience.md#retries) require replayable content.
Hedging defaults to GET. [QUERY caching](caching.md#query-responses) is opt-in.

`ParseAcceptQuery(resp.Header)` parses all `Accept-Query` lines as one
[Structured Field](https://www.rfc-editor.org/rfc/rfc9651.html) list.
An absent field returns `nil, nil`. Any malformed item returns
`ErrInvalidAcceptQuery` without partial results.

### QUERY redirects

Builders install `CheckQueryRedirect` unless `WithCheckRedirect` sets another
policy, which can call it for the redirects it follows. For QUERY, typed helpers use it
unless the client supplies a policy. Transport wrappers leave redirects
to the client. On a client you build yourself, set
`client.CheckRedirect = httpx.CheckQueryRedirect` before first use. Without a
policy, `net/http` follows the redirect to any origin, and what it sends after a
301 or 302 depends on the Go that builds the program:

- **Before Go 1.28**, a GET without the body, so the query is lost.
- **From Go 1.28**, the QUERY and its body, as every Go does after a 307 or 308.

With the check, every Go behaves the same: 301, 302, 307 and 308 replay QUERY
only within the same origin and authority.
Trailers or missing `GetBody` stop replay. A 303 selects GET without content.
Replay errors propagate. The limit is ten requests.

## Errors

Use `errors.Is(err, httpx.ErrResponseTooLarge)` and the other
[sentinels](reference.md#errors), or `errors.As` for an underlying network
error. Logging snapshots redact error details; the caller's original error
chain is preserved. Use the returned error for control flow and the logging
hook for records with the [documented redaction](observability.md#logging-and-redaction).
A successful HTTP status can still contain an application-level error that
your code must interpret.

An error while reading, decompressing or decoding a body can occur after
`client.Do` succeeds. Handle that error, and close the body unless a typed
helper read it; the retry layer does not restart a response once body
consumption has begun. See
[failure handling and failover](resilience.md#failure-handling-and-failover)
for retry exhaustion, local admission errors and fallback behavior.
