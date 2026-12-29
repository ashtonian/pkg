# Authentication

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#auth)

The `auth` package adds a credential to requests for the origin it is bound
to, and to no other. `auth.New` sends a fixed credential;
`auth.NewTokenTransport` sends a bearer token that it refreshes before expiry
and after a 401.

## Origin-bound credentials

`auth.New(base, auth.Binding{URL: originURL, Provider: provider})`
binds a provider to scheme, host and port; the path is ignored. The URL is an
absolute `http` or `https` URL without userinfo, or construction fails. Pass more
bindings for additional origins. The client-builder equivalent is
`WithAuth(originURL, provider)`. Redirects to another
origin or from HTTPS to HTTP do not receive that provider's credentials.
An overridden HTTP `Host` must also match the binding; a gateway socket URL
does not authorize credentials for every virtual host it can route to.

```go
// The token is bound to the api server's origin only.
transport, err := auth.New(
	api.Client().Transport,
	auth.Binding{URL: api.URL, Provider: auth.NewBearer("my-secret-token")},
)
```

Providers support bearer tokens, basic auth, API-key headers and your own
`auth.Provider`. The built-in providers send the credential they were built
with: it cannot be changed or read back. For a credential your code rotates, use
an `auth.ProviderFunc` that reads the current one on each request. For a bearer
token that expires, use `auth.NewTokenSource` with
`auth.NewTokenTransport` or `WithTokenAuth`: it refreshes before expiry and after
a 401, as [bearer tokens that expire](#bearer-tokens-that-expire) describes.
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
[credential by their name](observability.md#credential-names) are included automatically; other
identity headers need explicit configuration. These transports do not establish application authorization
or tenant boundaries.

## Printing a provider

The built-in providers and `auth.RefreshingTokenSource` print `[REDACTED]` in
place of their credential, whatever the `fmt` verb, as a `log/slog` attribute
and in JSON. A provider marshaled to JSON therefore does not store its
credential. The rest of a provider stays readable, such as a user name or a
header's name. In a `auth.Chain`, a `auth.ProviderFunc` or a provider type of
your own is its type's name: what its fields hold is yours to judge.

`fmt` calls no method on what an unexported field holds, so in one of those a
provider or a token source prints its fields, with an address in place of the
credential.

## Bearer tokens that expire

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

The enclosing function returns its error through a named `err` result, so
closing the source can join it.

Here `refresh` is an `auth.RefreshFunc`, the application's own acquisition
and persistence: it returns the access token, its expiry and an error. It must
propagate `ctx` into I/O.
Use a separate bounded `httpx` client for its HTTP calls; a grant client that
uses the same source would recurse. There is no mandatory storage format,
identity service or OAuth dependency in the core module.

An empty initial token acquires on first use. Zero expiry means unknown and
refreshes only on rejection. Otherwise `Token` refreshes before expiry by
30 seconds, capped at 10% of remaining lifetime when the token is installed.
Configure zero margin to refresh at expiry. A rejected token is refreshed even
when its expiry is still in the future, unless a refresh has [just
failed](#when-a-refresh-fails). If another call already installed a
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

## When a refresh fails

- **Before the token expires**, `Token` returns the held token and no error, so
  an issuer outage shorter than the refresh margin reaches no request. The
  failure still reaches `auth.WithOnRefresh`; watch it there.
- **After it expires, or once the origin has rejected it with a 401**, the call
  returns the failure. A rejected token is not sent again: `Token` returns the
  failure too, until a refresh succeeds.

A refresh that produces no token, because the callback returned an error or an
empty token or ran out of time, starts a hold-off in which no call starts
another. The calls in it get the held token or the last failure by the two rules
above. It lasts one second and doubles with each consecutive failure up to
thirty; `auth.WithRefreshBackoff` sets both, and a refresh that produces a token
ends it. A refresh canceled because every waiter left says nothing about the
issuer, so it starts no hold-off: callers that each give up before the callback
answers can still start one apiece. A 401 reported to the source survives
cancellation. A later caller needs a replacement before it can send a token.

Callback failures wrap `auth.ErrRefresh` and preserve causes for `errors.Is` /
`errors.As`; their text omits callback messages that might contain credentials.
`auth.WithOnRefresh` observes one result per callback before waiters resume. Keep it
quick and use bounded error classifications. Do not log unwrapped causes
without redaction.

A callback may return a nonempty new token with an error when rotation succeeded
but persistence failed. The source retains that token while returning the error
to current waiters, and starts no hold-off. Subsequent calls can use the
installed token. Persistence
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
