# httpx/oauth2

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/oauth2.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/oauth2) · [Changelog](CHANGELOG.md)

Adapt [`golang.org/x/oauth2`](https://pkg.go.dev/golang.org/x/oauth2) grants
to [httpx bearer authentication](../docs/authentication.md). Use it when a
service calls an API with OAuth 2.0 access tokens and must keep its grant
valid on its own: refresh tokens it stores, or client credentials.

- **Refresh on rejection.** `Source` refreshes after a 401 even when the
  token has not expired, then replays the request once.
- **Rotation persisted before replay.** Your `WithOnRotate` callback stores a
  rotated refresh token before any waiting request uses the new access token.
- **Client credentials.** `Reacquire` builds a fresh grant on expiry or
  rejection, for grants without a refresh token.
- **One client for token requests.** Every grant goes through the client you
  pass, whichever request starts the refresh.

Both constructors return the core `*auth.RefreshingTokenSource`, so
concurrent requests share one refresh, each caller can cancel its own wait,
and `Close` stops refresh work.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/oauth2
```

## Quick start

The API rejects a stored access token before its expiry. The source refreshes
the grant through its own client, persists the rotated refresh token and
replays the request. This is [`ExampleSource`](example_test.go) without its
local issuer and API: `saved` is the `*oauth2.Token` stored at sign-in, and
`tokenURL` and `apiURL` point at the local servers.

The package is named `oauth2`, as the library it adapts is, and a caller needs
both. Import each under a name of its own; the examples here use:

```go
"github.com/ashtonian/pkg/httpx"
"github.com/ashtonian/pkg/httpx/auth"
httpxoauth2 "github.com/ashtonian/pkg/httpx/oauth2"
xoauth2 "golang.org/x/oauth2"
"golang.org/x/oauth2/clientcredentials"
```

```go
// Token requests get their own bounded client. It must not use the
// source it serves.
grantClient, err := httpx.NewClient(httpx.WithTimeout(10 * time.Second))
if err != nil {
	fmt.Println(err)
	return
}
defer grantClient.CloseIdleConnections()
cfg := &xoauth2.Config{
	ClientID:     "example-client",
	ClientSecret: "example-secret",
	Endpoint:     xoauth2.Endpoint{TokenURL: tokenURL},
}
// persist runs before the rejected request is replayed. A service writes
// the rotated grant to durable storage here.
persist := func(_ context.Context, rotated *xoauth2.Token) error {
	saved = rotated
	return nil
}
var refreshFailures atomic.Int64
countFailures := auth.WithOnRefresh(func(_ context.Context, err error) {
	if err != nil {
		refreshFailures.Add(1)
	}
})
source, err := httpxoauth2.Source(grantClient, cfg, saved,
	httpxoauth2.WithOnRotate(persist),
	httpxoauth2.WithTokenOptions(countFailures))
if err != nil {
	fmt.Println(err)
	return
}
defer func() { _ = source.Close() }()
client, err := httpx.NewClient(httpx.WithTokenAuth(apiURL, source), httpx.WithTimeout(10*time.Second))
if err != nil {
	fmt.Println(err)
	return
}
defer client.CloseIdleConnections()

// The API answers 401. The source refreshes the grant, persists the
// rotated refresh token and replays the request once.
req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, apiURL, nil)
if err != nil {
	fmt.Println(err)
	return
}
resp, err := client.Do(req)
if err != nil {
	fmt.Println(err)
	return
}
err = resp.Body.Close()
if err != nil {
	fmt.Println(err)
	return
}
fmt.Println(resp.StatusCode, saved.RefreshToken, refreshFailures.Load())
// Output: 200 refresh-2 0
```

## Usage

### Client credentials

`Reacquire` suits grants that have no refresh token, such as
`golang.org/x/oauth2/clientcredentials`. Its factory receives each refresh's
context, which names the grant client. Build a fresh source from that context
every time; a cached source keeps the context of the refresh that built it.
From [`ExampleReacquire`](example_test.go):

```go
ccfg := &clientcredentials.Config{
	ClientID:     "example-service",
	ClientSecret: "example-secret",
	TokenURL:     tokenURL,
	Scopes:       []string{"inventory.read"},
}
// Build a fresh grant from each refresh context, which names grantClient.
newGrant := func(ctx context.Context) xoauth2.TokenSource {
	grant := ccfg.TokenSource(ctx)
	return grant
}
source, err := httpxoauth2.Reacquire(grantClient, newGrant)
if err != nil {
	fmt.Println(err)
	return
}
defer func() { _ = source.Close() }()
```

`Reacquire` acquires a token for the first request. With
`auth.WithDeferredAcquisition()` in `opts`, requests go out without a bearer
token until the API answers 401; the source then acquires one and replays the
request once.

### Persist rotated credentials

The `WithOnRotate` callback receives a copy of each new grant and runs before
waiting requests resume. If it returns an error, those requests fail with
`auth.ErrRefresh`, but the new access and refresh tokens stay installed and
later requests use them. Repair persistence before a restart, or before another
process uses the old grant. Never restore the invalidated refresh token. Without
the option, rotated grants stay in memory only.

### Handle a revoked grant

An issuer rejects a revoked, expired or reused refresh token with
`invalid_grant`. During early refresh the API request can still succeed with
the unexpired access token. Observe that failure in `auth.WithOnRefresh`
through `WithTokenOptions` as in the [quick start](#quick-start). Check
the callback error for the same code below and arrange reauthorization
without logging the issuer's response.

Once the access token expires or the API rejects it, a failed refresh
makes `client.Do` return an error matching `auth.ErrRefresh` that wraps
x/oauth2's `*oauth2.RetrieveError`. From
[`ExampleSource_revokedGrant`](example_test.go):

```go
// Retrying cannot repair a revoked or expired grant: the user or
// operator has to authorize the client again.
var retrieveErr *xoauth2.RetrieveError
revoked := errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant"
if revoked {
	fmt.Println("authorize again:", retrieveErr.ErrorCode)
	return
}
if errors.Is(err, auth.ErrRefresh) {
	fmt.Println("token refresh failed; retry later")
	return
}
```

Other `auth.ErrRefresh` causes, such as a network failure or an issuer outage,
may succeed on a later request.

### Several processes

Refresh coordination is in-process. When replicas share a rotating
credential, wrap acquisition in an application-owned distributed lock or
transaction that reloads the latest persisted grant and stores its successor
before releasing ownership. That protocol belongs in a custom core refresh
callback, which the [core guide](../docs/authentication.md#multiple-processes)
describes; `Source` keeps its grant in memory and cannot coordinate around
individual requests.

## Documentation

| Task | Guide |
|---|---|
| Understand refresh, replay, origin binding and shutdown | [Core authentication guide](../docs/authentication.md) |
| Tune the refresh margin, timeout, clock and observer | [Automatic bearer refresh options](../docs/reference.md#automatic-bearer-refresh) |
| Coordinate refresh across replicas | [Multiple processes](../docs/authentication.md#multiple-processes) |
| Configure grants, endpoints and authorization flows | [x/oauth2](https://pkg.go.dev/golang.org/x/oauth2) |
| Look up this module's API | [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/oauth2) |

## Configuration

| Input | Type | Default | Description |
|---|---|---|---|
| `grantClient` | `*http.Client` | required | Carries every token request; the source names it on each grant's context, replacing any `oauth2.HTTPClient` value from the request that started the refresh. Use a separate bounded `httpx` client, never one that authenticates with this source |
| `cfg` (`Source`) | `*oauth2.Config` | required | Issuer endpoint and client credentials; its public fields are copied at construction |
| `tok` (`Source`) | `*oauth2.Token` | required | The stored grant: a bearer token with a refresh token. The source owns a copy |
| `WithOnRotate(persist)` (`Source`) | `func(context.Context, *oauth2.Token) error` | none | Persists each new grant before waiting requests resume |
| `WithTokenOptions(opts...)` (`Source`) | `...auth.TokenOption` | core defaults | The options of the token source, listed under `opts`; repeated options add |
| `newSource` (`Reacquire`) | `func(context.Context) oauth2.TokenSource` | required | Builds a fresh grant from the refresh context |
| `opts` (`Reacquire`) | `...auth.TokenOption` | core defaults | `auth.WithRefreshMargin` (30 s), `auth.WithRefreshTimeout` (30 s), `auth.WithRefreshBackoff` (1 s, doubling to 30 s), `auth.WithTokenClock`, `auth.WithOnRefresh` and `auth.WithDeferredAcquisition`; see [the option table](../docs/reference.md#automatic-bearer-refresh) |

`auth.WithRefreshTimeout` bounds each refresh, including the grant client's
request and the `WithOnRotate` callback. Context values from the first request
that waits reach both.

## Operations

Apart from the goroutine that runs a refresh, the source holds no goroutines,
connections or metrics; the grant client's connections are yours to close. Observe refreshes with `auth.WithOnRefresh`, counting failures by a
bounded classification. Never log the underlying error text or token values:
issuer and persistence errors can carry credentials.

After a refresh that produced no token, no other starts for a second, doubling
with each consecutive failure up to 30. Until then a request that needs a new
token fails with that same error and sends the issuer nothing, so a fixed cause
can take that long to show. `auth.WithRefreshBackoff` changes both; see [when a
refresh fails](../docs/authentication.md#when-a-refresh-fails).

Troubleshooting, by the error `client.Do` returns:

- **`auth.ErrRefresh` wrapping `*oauth2.RetrieveError` with
  `ErrorCode == "invalid_grant"`.** The refresh token is revoked, expired or
  already used. Retrying cannot help; authorize the client again and store the
  new grant. If replicas share the grant, check that only one rotates it.
- **`auth.ErrRefresh` wrapping your `WithOnRotate` callback's error.** The new grant is
  installed, but persisting it failed. Fix storage before the process
  restarts; the stored grant is now stale.
- **`auth.ErrRefresh` saying the token type is not bearer.** The issuer
  returned another token type. `Source` refuses a stored token of another type
  at construction with `httpx.ErrInvalidConfig`.
- **`auth.ErrTokenSourceClosed`.** The request ran after `Close`. Stop callers
  before closing the source.
- **`httpx.ErrInvalidConfig` from `Source` or `Reacquire`.** A required input is
  nil, or the stored token has no refresh token.
- **Token requests time out.** The grant client's timeout or
  `auth.WithRefreshTimeout` expired. Check the issuer's reachability from the grant
  client's network path.

## Security

Bind the source to each intended origin with `httpx.WithTokenAuth` or
`auth.TokenBinding`: the URL origin and the effective `Host` must both match,
so redirects and authority overrides never receive the token. Keep TLS
verification on in the grant client, store refresh tokens as secrets, and
pass the context through persistence. Sign-in, authorization redirects, device
authorization, consent and credential storage stay in x/oauth2 and the
application.

## Dependencies

- `github.com/ashtonian/pkg/httpx` owns token concurrency, request replay and
  context lifetime.
- `golang.org/x/oauth2` owns grants and issuer responses. The pinned version
  is in [go.mod](go.mod).
- The adapter starts no service and needs no storage backend, telemetry
  registry or sign-in framework.

## Build and test

`go test -tags=unit -race ./...` and `go test -tags=integration -race ./...`
run the tests; plain `go test ./...` runs the examples. See the
[contributor workflow](../../CONTRIBUTING.md).

## Code map

| File | Responsibility |
|---|---|
| `oauth2.go` | `Source` and its options, `Reacquire`, the grant client on each grant's context, bearer validation and rotation persistence |
| `example_test.go` | Refresh after 401 with persistence, client credentials, and a revoked grant, against local servers |
| `oauth2_test.go`, `oauth2_integration_test.go` | Unit tests, and loopback-server tests of the token request path and refresh failures |

## License

[MIT](LICENSE).
