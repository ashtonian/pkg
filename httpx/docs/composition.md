# Composition

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md)

## Add a behavior to an existing client

Each layer's constructor, such as `retry.New` or `cache.New`, accepts an
`http.RoundTripper` and returns one. You can use one layer without adopting a client builder or typed
request API. For example, add retry/backoff to a configured client:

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

Configure the client before using it; do not change its fields while requests
are running. This copy shares the original transport's connection pool and
cookie jar. Your transport still controls proxies, TLS, dialing and HTTP
versions. Closing idle connections through either client affects that shared
pool. Set an overall client timeout or request-context deadline appropriate
for the work, including any retry waits and response reads.

## Compose several behaviors

A constructor returns a transport, not a new request API, and the result of
one is the base of the next. The first one built is innermost; the last sees
the request first:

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

The request travels through cache → retry → compression → your transport.
A fresh hit skips the network; revalidation passes through retry and
compression; the cache retains the decoded response. Keeping the cache
handle makes `caching.Close()` explicit at shutdown.

`NewClient` with `WithTransport` and no layer options puts the stack on a new
client as it is: it sets the timeout, 30 seconds unless `WithTimeout` says
otherwise, and installs `CheckQueryRedirect` unless `WithCheckRedirect` sets
another policy. To keep an existing client's
settings, assign the stack to a copy of that client as the first section
shows. A client you make yourself needs
`CheckRedirect: httpx.CheckQueryRedirect` for [QUERY redirects](requests.md#query-redirects).

Your own decorator goes between two constructors, or [at a position](#a-layer-of-your-own)
of the stack `NewClient` builds: any `http.RoundTripper`
that wraps the one before it. A constructor refuses a base that is nil, or
an interface holding a nil pointer, with `ErrInvalidConfig` naming the
layer, before any request. A wrapper that returns a nil `*T` is caught there
rather than at the first request.

## Layer order

Order controls behavior. This is the order used by the optional `NewClient`
and `NewStandard` builders, regardless of option order. Every layer is
optional; the table lists enabled layers in request order, outer to inner.

| Layer | What it observes |
|---|---|
| Logging | Redacted snapshots of the logical request and response |
| Metrics | Logical round-trip latency; retry/cache events are also forwarded |
| Auth | Destination before static credential injection |
| Token auth | Bound bearer token; shared refresh and one replay after 401 |
| Cache | Credential-bearing request, before origin admission |
| Hedging | Logical slow request; may run more than one retry sequence |
| Retry | Each sequential attempt and its status/error |
| Rate limit | Each attempted outbound request, by origin |
| Concurrency limiter | Each attempt through its response-body lifetime |
| Circuit breaker | Each admitted attempt's upstream outcome |
| Compression | Wire content coding and lazy response decoding |
| Base transport | Dialing, TLS, HTTP/1.1 or HTTP/2, pools and socket I/O |

This order makes cached hits available while an origin's breaker is open,
protects cache revalidation with the same budgets, and avoids counting local
admission refusal as an upstream failure. Both auth layers precede cache identity.
A token source's [refresh function](authentication.md#construct-and-own-a-source)
uses its own bounded client; do not route that client through the same token
source.

| Ordering change | Consequence |
|---|---|
| Breaker outside retry | Counts one logical outcome instead of each attempt |
| Rate/concurrency limit outside retry or hedge | Budgets calls rather than actual attempts |
| Breaker outside local admission | Can count local refusals as upstream failures |
| Cache inside breaker | An open breaker can block a usable hit |
| Cache outside auth | Identity can be captured before credentials are applied |
| Hedging outside cache | On a miss the hedge [waits for the request](caching.md#concurrent-requests) it should race |

## A layer of your own

`WithLayer` puts a transport of yours into the stack `NewClient` or `NewStandard`
builds, so the builder still orders its own layers, hands them the metrics hook,
keys the cache by the API key header and registers what it makes with your
`Lifecycle`:

```go
client, err := httpx.NewClient(
	httpx.WithRetry(),
	httpx.WithCompression(),
	httpx.WithLayer(httpx.InsideCompression, func(next http.RoundTripper) (http.RoundTripper, error) {
		layer := &signing{next: next}
		return layer, nil
	}),
)
```

A position names the built-in layer directly outside it, and is the same place
whether the client enables that layer or not. From the caller to the network:

| Position | What a layer there sees |
|---|---|
| `Outermost` | Every call, before logging |
| `InsideMetrics` | Every call, before it has credentials |
| `InsideAuth` | Every call with its credentials, cache hits included; what it changes reaches the cache |
| `InsideCache` | One request for each miss or revalidation |
| `InsideRetry` | Every attempt, before the limits and the breaker count it by its origin |
| `InsideBreaker` | Every admitted attempt with its decoded body; the breaker and the retry judge what it returns |
| `InsideCompression` | Every attempt as it is sent, and its encoded body |

- **Order.** Of several layers at one position, the first given is the innermost.
- **Another host.** Inside `InsideAuth` the request already has the credentials of
  the origin it was made for. A layer that sends it elsewhere removes them first.
- **Errors.** An error from the function fails the build, and `errors.Is` finds it.
- **Ownership.** What the layer holds is yours to release. Give it `Unwrap` and
  `CloseIdleConnections` methods that forward, so that `TransportStack` and
  `client.CloseIdleConnections()` reach what is beneath it.

## Optional builders and lifecycle

With `NewClient` or `NewStandard`, `WithTransport(rt)` replaces the base while
retaining the configured outer layers. It overrides `WithBaseTransport`;
the injected transport owns its pool/TLS/proxy behavior. Combining it with a
base `transport.WithEgressPolicy` is rejected because that policy cannot protect an
unrelated transport. Construct a guarded base first, then inject it. These constructors
create a new client; use the pattern above to preserve an existing client's
settings.

Every built-in decorator forwards `CloseIdleConnections` and exposes
`Unwrap`. A cache also needs closing to stop background refreshes; closing
idle connections alone does not stop them. A builder owns what it constructs
and registers it with a `Lifecycle` you supply: `WithLifecycle(&life)` for
`NewClient`, `NewStandard` and `MustNewStandard`. `life.Close()` releases it
at shutdown:

| Resource | Owner | Released by |
|---|---|---|
| Cache from `WithCache` | The build | `Lifecycle.Close`: cancels its refreshes and waits for them |
| Base the builder constructs (no `WithTransport`) | The build | `Lifecycle.Close`: closes its idle connections, after the cache |
| Base passed to `WithTransport` | Caller | Caller; `client.CloseIdleConnections()` still reaches it |
| `cache.Store` passed to `WithCache` | Caller | Caller |
| `auth.TokenSource` or `auth.Provider` | Caller (borrowed) | Its owner, for example `auth.RefreshingTokenSource.Close()` |
| A transport from a layer's constructor, `cache.New` included, or from `WithLayer` | Caller | Its own `Close`, if it has one |

Ownership follows construction, not reachability: a `Lifecycle` never closes a
layer it can only reach through `Unwrap`. One `Lifecycle` can own several
clients. `Close` is idempotent and safe for concurrent use; it stops builds
newest first, every call returns once they have stopped, and a later build
given the closed `Lifecycle` fails with `ErrInvalidConfig`. Close it after the
clients' callers stop: the clients still answer requests, but their caches no
longer refresh in the background.

`Close` waits for as long as a store or a transport of yours takes to notice that
its work was cancelled. `Shutdown` waits no longer than its context:

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
err = background.Shutdown(ctx)
```

An error that wraps the context's says that work is still running. It has been
cancelled in every build, and what is left is released once it stops; a later
`Close` or `Shutdown` waits for that. `cache.Transport` and
`auth.RefreshingTokenSource` have the same pair of methods.

Token transports borrow sources: their owner calls
`auth.RefreshingTokenSource.Close()` once after stopping callers, including when
several clients share the source. Custom decorators should forward idle close
too, respect context cancellation, close request bodies on rejection, and
preserve response body interfaces when supporting protocol upgrades. A
transport that ignores cancellation can prevent background cleanup from
finishing, which only `Shutdown` bounds.

`TransportStack(client)` inspects layers outermost first. `NewClient`
hands a configured metrics hook to every layer it builds; a stack built from
constructors passes the hook to each layer's own option, such as
`retry.WithHook` and `cache.WithHook`. Per-layer hooks override client-wide
forwarding.
