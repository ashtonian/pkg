# Automatic bearer authentication

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md#automatic-bearer-refresh)

`auth.NewTokenSource` supplies a bearer token and serializes refresh callbacks.
`auth.NewTokenTransport` binds sources to origins and replays an explicitly rejected
request once. `WithTokenAuth` adds the same transport through the client
builders.

Use a token source for a token that expires. `auth.NewBearer` with
`WithAuth` sends one fixed token and never refreshes it; it and the basic and
API-key providers are for credentials that do not change while the client lives.

## Construct and own a source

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

Here `refresh` is an `auth.RefreshFunc`, the application's own acquisition
and persistence: it returns the access token, its expiry and an error. It must
propagate `ctx` into I/O. The function returns its error through a named `err`
result, so closing the source can join it.
Use a separate bounded `httpx` client for its HTTP calls; a grant client that
uses the same source would recurse. There is no mandatory storage format,
identity service or OAuth dependency in the core module.

An empty initial token acquires on first use. Zero expiry means unknown and
refreshes only on rejection. Otherwise `Token` refreshes before expiry by
30 seconds, capped at 10% of remaining lifetime when the token is installed.
Configure zero margin to refresh at expiry. A rejected token is refreshed even
when its expiry is still in the future. If another call already installed a
newer usable token, `Refresh(ctx, stale)` returns it without another callback.

Share a source across clients that represent the same credential. The owner
stops callers, closes each source once, and then closes client/cache resources.
Transports borrow sources; `CloseIdleConnections` does not close them.
`Close` cancels a running refresh and waits for its cooperative callback.
Calls after close return `auth.ErrTokenSourceClosed`.

## Acquire only after a challenge

Use `auth.WithDeferredAcquisition()` when an empty initial token should permit a
request before acquisition. An anonymous success then needs no token; a 401
calls the shared refresh and replays once. The default remains acquisition on
first use. Once a nonempty token is installed, normal expiry rules apply.

A `auth.TokenBinding` may also provide `InitialAuth`, for example
`auth.NewAPIKey("initial-key")`. It runs only when `Token` returns an
empty token without an error, under the same origin and effective-Host binding.
Use `auth.NewTokenTransport` to supply this binding. The provider
is borrowed and must be safe for concurrent use. With no initial provider, an
empty token leaves the request's existing headers unchanged.

After a successful refresh the bearer replaces initial authentication. Replay
clones the original request, excluding headers and query parameters added by
`InitialAuth`. Credentials placed directly on the original request remain the
caller's responsibility. An active refresh still admits independently
cancellable waiters. Source or provider errors never fall back to initial
authentication, and an empty successful `Refresh` result is rejected.

## Concurrent refresh and cancellation

One callback runs at a time. Concurrent expiry checks and 401 responses join
that work. Each caller waits with its own context, so a canceled waiter returns
without blocking on the refresh callback or canceling other live waiters.
Shared work retains the first waiter's context values, except a
[`retry.WithReplaySafe`](resilience.md#retries) declaration, since the refresh is a
request of its own; it has its own configured timeout, and is canceled when
every waiter leaves or the source closes. A later
caller waits for an abandoned callback to finish before starting another.
The callback and `auth.WithOnRefresh` observer must not call back into their source.

Callback failures wrap `auth.ErrRefresh` and preserve causes for `errors.Is` /
`errors.As`; their text omits callback messages that might contain credentials.
`auth.WithOnRefresh` observes one result per callback before waiters resume. Keep it
quick and use bounded error classifications. Do not log unwrapped causes
without redaction.

A callback may return a nonempty new token with an error when rotation succeeded
but persistence failed. The source retains that token while returning the error
to current waiters. Subsequent calls can use the installed token. Persistence
recovery remains application-owned; do not fall back to an invalidated old
refresh credential.

## Origin, replay and cache boundaries

A binding requires both URL origin and effective `Request.Host` to match its
scheme, host and port. A foreign redirect, HTTPS downgrade or authority override
does not receive source credentials and cannot trigger its refresh. The transport
clones headers; it does not modify the caller's credential header map. Existing
caller-supplied headers remain the caller's responsibility.

Only a 401 triggers reactive refresh. Requests with trailers return the 401
without replay. Otherwise a request with no body or `http.NoBody`
is replayable; any other body needs `GetBody`. `http.NewRequest` installs it for
byte buffers/readers and string readers; `EncodeRequest` installs it too.
The auth layer never buffers an unknown stream. A non-replayable request returns
its 401 body without refreshing. Before a replay, the discarded 401 body is
closed without draining, then a fresh body is obtained. A second 401 is returned
unchanged; there is no authentication loop.

An explicit 401 permits one authentication replay for any method, including
POST/PATCH without an idempotency key. This is distinct from retrying an
ambiguous network failure; use it only with APIs whose 401 rejects the operation.
Retry and hedging retain their own replay contracts.

Place token auth outside cache in an order of your own so the current bearer token
partitions the cache before lookup. A replay after rotation gets the new token's
partition. `NewClient` chooses that order. Each rotation therefore starts a
cold partition: entries stored under the old token are never read again and
hold store capacity until they expire, are evicted, or reach
`cache.WithMaxRetention`. With short-lived tokens, expect a lower hit rate and size
the `cache.Memory` (`cache.WithMaxEntries`, `cache.WithMaxBytes`) for one partition per
token lifetime. Background cache revalidation runs inside token auth with the
credential on the cached request; a background 401 does not recursively
refresh the source, and like any revalidation answer other than a 304 or a
5xx it supersedes the stale entry: a 401, which is not storable, removes it.
Subsequent foreground calls obtain the current token before lookup. Configure
all other [identity dimensions](caching.md#identity-and-authority).

## OAuth2 grants

The optional [httpx/oauth2 module](../oauth2/README.md) adapts
`golang.org/x/oauth2` to these sources. `Source` forces a refresh grant after
401 even before expiry, retains rotated refresh credentials and invokes the
application's persistence callback before replay. `Reacquire` creates a fresh
context-bound grant for client credentials and other grants without refresh
tokens. Both return the core source and use its timeout, cancellation and
shutdown contract. Sign-in and credential storage stay application-owned.

## Multiple processes

Source coordination is in-process. When an issuer invalidates refresh tokens
on use, independent processes must not rotate the same credential concurrently.
Inside the refresh callback, acquire the application's context-aware distributed
lock or row lock, reload the latest persisted credential, refresh it if required,
and atomically persist its successor before releasing ownership. A lease needs
fencing and bounded renewal; a process mutex alone does not protect another
replica. Keep the callback's deadline through lock admission and issuer I/O.
