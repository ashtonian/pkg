# Caching

[httpx](../README.md) · [Guides](../README.md#guides) · [Reference](reference.md#cache)

## Add ETag revalidation to a standard client

Wrap the client's transport and keep using `client.Do`. The cache manages
validators and stored responses; callers do not need a cache-specific request
or response type:

```go
caching, err := cache.New(http.DefaultTransport, nil)
if err != nil {
	return err
}
client := &http.Client{Transport: caching, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
defer func() { err = errors.Join(err, caching.Close()) }()
```

For a server returning `ETag: "v1"` with `Cache-Control: no-cache`:

1. The first GET fetches and stores the response.
2. The next GET sends `If-None-Match: "v1"` to the server.
3. A matching 304 updates metadata and reuses the body. A new 200 replaces it.

`Last-Modified` works similarly through `If-Modified-Since`. If the server
allows freshness with `max-age`, an entry can be reused without revalidation
until it becomes stale. The first `max-age` wins across repeated fields.
An invalid first value gives zero freshness. Commas inside quoted values
stay in that value, and an unclosed quote prevents reuse and storage.
`ETag` alone allows storage for validation, not a
fresh hit. The [quick start](../examples/quickstart/main.go) combines this
with compression and retries; its tests exercise real HTTP responses.

An unsolicited 304 or one with a conflicting validator passes through and evicts the entry.
If the 304 confirms the body but [cannot update metadata](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.3.4)
(e.g. a missing validator or a weak-to-strong ETag change), the cache
serves the body once with `no-store` and evicts it.

Requests with caller-supplied conditions bypass the cache. Set
`If-None-Match` yourself when you want to handle a raw 304; set `If-Match`
yourself for a conditional write. The cache does not implement application
conflict handling or generate validators for the server.

## When to enable it

Caching is opt-in. Use it for repeated GETs whose origin supplies an explicit
freshness or validation contract, and when serving a previously fetched
representation is correct for the caller. Choose stale-if-error for reads
that can tolerate old data during failure; choose stale-while-revalidate
when low latency matters more than seeing a newly changed value immediately.
Neither is a good default for authorization decisions or fresh account balances.

`cache.New(base, nil)` installs a bounded memory store: at most 1024 entries,
64 MiB of accounted storage, 1 MiB per body, and 24-hour retention. Configure
these independently for your payloads and traffic. Responses larger than the
body bound pass through without being stored. For a potentially storable
response, the cache reads up to the bound plus one byte before returning it,
then restores those bytes for the caller. Leave caching off for streams that
must deliver bytes immediately.

## QUERY responses

[QUERY](requests.md#http-query) bypasses storage by default and never
invalidates GET. Include all authorization inputs in the cache partition.
For a 64 KiB request limit with tenant and policy headers, use

```go
caching, err := cache.New(base, nil,
	cache.WithQuery(64<<10),
	cache.WithIdentityHeaders("X-Tenant", "X-Policy"),
)
```

Storage requires a complete, nonempty body within the limit, `GetBody`,
a valid `Content-Type`, a non-opaque URL and no trailers. The cache reads
at most one extra byte. On overflow, length mismatch or read failure, it
forwards the prefix with the remaining stream or error. Cancellation closes
the body, which must unblock reads. Response limits apply separately.

The QUERY v1 key hashes the partitioned target, length-prefixed `Content-Type`,
`Content-Encoding`, `Content-Language`, `Content-Location` and exact body
bytes with SHA-256. Revalidation replays that snapshot. Only results and
metadata persist. Protect sensitive responses and `Vary` values or use `no-store`.

`cache.Memory` tracks one target per stored query and counts target bytes
against its cap. Custom `cache.QueryStore` implementations must namespace
the target and the key `SetQuery` receives consistently and remove index entries on eviction.

- `SetQuery` atomically stores and indexes a result.
- `DeleteEntry` retires one key on revalidation.
- `Delete` atomically invalidates GET and all queries for the target, even
  when QUERY caching is off. Isolate writers that cannot do this.

## Identity and authority

The cache keeps one caller's responses from another's by request headers and
nothing else. The key hashes the values of:

- **Every header that holds a credential by its name:** `Authorization`,
  `Cookie`, `X-Api-Key`, `X-Tenant-Token` and any other with a
  [credential word](observability.md#credential-names) in it. It is
  the rule logging redacts by.
- **The header an API key provider sends,** whatever its name, when `NewClient`
  builds both the auth layer and the cache. A `auth.Chain`'s API keys
  count too.
- **The headers `cache.WithIdentityHeaders` names.**

Name with `cache.WithIdentityHeaders` every other header that identifies the
caller: a tenant or policy header, one set by a `auth.ProviderFunc` or your own
`auth.Provider`, and, when you stack the constructors yourself, an API key header
without a credential word in its name.

A caller the request does not name needs a separate store: a client
certificate, or an identity hidden inside a custom transport. When you stack the
constructors yourself, put auth outside the cache, so that the credentials exist
when the cache key is computed.

A change in one of those values creates a distinct partition, so a rotated
bearer token or session cookie starts a cold one; entries under the old value
stay in the store, unread, until they expire or are evicted
([token rotation](authentication.md#origin-replay-and-cache-boundaries) has
the sizing advice). A credential header whose value changes on every request,
such as an `X-Signature` over a timestamp, therefore never gets a hit, and each
response it fetches takes store capacity: leave the cache off for such requests.

The key also holds the effective target authority (including `Request.Host`),
the path as escaped and the query string. A store sees no credential of the URL
in it: the value of a query parameter that logging redacts by its name, such as
`access_token` or `X-Amz-Signature`, reads `[REDACTED]`, a userinfo is left out,
and both are in the hash with the headers, so two values never share a response.
Name other parameters with `cache.WithSensitiveQueryParams`; `NewClient` names
the one an `auth.NewQueryParam` provider sends. A credential in the path stays in
the key. It excludes the URL fragment, which
never reaches the origin: `/doc#summary` and `/doc` share one stored response,
and a write through either invalidates it. `Vary` also checks the fields named
by the response; `Vary: Host` reads the effective authority.

Partitioning separates stored responses by those inputs. The application
still owns authentication, authorization and tenant boundaries. The hash is an
unkeyed SHA-256, so whoever reads the keys can test guesses at a short or
guessable credential, and the entries hold the responses themselves: protect a
custom store accordingly.

### Cookies a response sets

`Set-Cookie` and `Set-Cookie2` reach only the caller whose request went to the
origin, with a 304 as with a full response. The cache stores the response
without them, and a hit never carries one, whatever another transport left in a
shared store. HTTP allows a response that sets a cookie to be cached
([RFC 9111 §7.3](https://www.rfc-editor.org/rfc/rfc9111.html#section-7.3)); if
its body belongs to one caller too, the origin has to say so with `no-store`, or
that caller's requests need an identity header.

`cache.WithSetCookieReplay` stores the cookies and replays them on every hit. A
replayed session cookie signs its receiver in as the first caller, so use it
only when the origin sets the same cookies for everyone.

## Supported HTTP policy

Storage requires a validator or explicit freshness, plus one of these status
codes: 200, 203, 204, 300, 301, 308, 404, 405, 410, 414 or 501. Other statuses
pass through without being stored.

A response with `Vary` is kept beside the others of its key, one per combination
of values the named request fields had, up to `cache.WithMaxVaryVariants` (8). A new
variant beyond that replaces the one stored least recently, so an origin that
varies by a field with many values, such as `User-Agent`, still gets few hits.
Each variant expires and revalidates on its own. A response that names other
`Vary` fields replaces all variants, and an unsafe request removes them all.

| Case | Behavior |
|---|---|
| Fresh GET or enabled QUERY response | Reuse within its identity and matching `Vary` fields |
| `Cache-Control: no-store` | Do not store; a revalidation replacement retires the older representation |
| `no-cache` | Revalidate before reuse |
| `must-revalidate` | Do not use stale fallback after expiry |
| `max-age`, `min-fresh`, `max-stale` | Request freshness requirements and permission, applied to hits and stale fallback alike ([precedence](#request-freshness-and-stale-permissions)) |
| `only-if-cached` | Never contact the origin: serve an acceptable stored response, otherwise a synthetic 504 |
| ETag / Last-Modified | Conditional revalidation; merge 304 metadata and recheck storage policy |
| `Vary: *`, including a wildcard within a list | Refuse storage |
| `Date` / `Age` | Correct freshness for response delay and time already spent cached |
| No explicit freshness | Store only with a validator, and revalidate every use |
| HEAD, Range, caller conditions, trailers, GET with a body or ineligible QUERY | Bypass cache; a synthetic 504 under `only-if-cached` |
| Unsafe method with a response below 400 | Invalidate target plus same-origin `Location` / `Content-Location` targets within the [caller's partitions](#invalidation) |
| `Set-Cookie` | Deliver to the caller whose request reached the origin; [not stored or replayed](#cookies-a-response-sets) |
| Read failure | Preserve the original read error; never cache a truncated body as successful |

`only-if-cached` (RFC 9111 §5.2.1.7) takes precedence over every reason to
forward. Combined with `no-store`, the request may still reuse a stored
response, because `no-store` forbids storing, not reuse; nothing new is
stored, since nothing is fetched. The cache neither builds partial content nor
evaluates a caller's preconditions, so a Range or conditional GET with
`only-if-cached` receives the 504 even when a full response is stored, as do
HEAD, unsafe methods and a GET with a body. The cache closes the body of every
request it answers without forwarding. The 504's `Cache-Status` carries
`detail=only-if-cached` and the reason it was not answered from storage:
`fwd=miss` (nothing stored is acceptable), `fwd=bypass` (a request form
storage never answers) or `fwd=method`.

### Invalidation

Invalidation applies within the caller's cache partitions and this transport's
coordination state. It does not invalidate other identities' entries or
related collection URLs. An in-flight fetch that crosses an invalidation in
the same transport cannot publish its older representation back into the store.

A write often carries a credential that the caller's reads did not: a CSRF
token, a signature, or an API key for a resource anyone may read. So an unsafe
request invalidates its own partition, the partition without each one of the
credential headers found by name, and the partition without any of them.
`Authorization`, `Cookie` and the headers of `cache.WithIdentityHeaders` count in
all of these. That is one store `Delete` per partition: one for a request with
none of those credential headers, two with one, and *n* + 2 with *n*.

### Request freshness and stale permissions

A stored response reaches the caller as a hit, as a stale-while-revalidate
response or as a stale-if-error fallback. Each path applies the same decision
for the request, evaluated when it would serve, in this order:

1. `no-cache`, in the request or the response, allows no reuse until a
   validation succeeds.
2. The request's `max-age=N` (age at most N seconds) and `min-fresh=N` (at
   least N seconds of freshness left, so never a stale response) are
   requirements. No stale permission relaxes them: when the stored response
   misses one, the request validates before it is answered, and an origin
   failure returns that failure.
3. A response past its lifetime needs a permission covering its staleness:
   the request's `max-stale` on any path, otherwise the path's window, the
   larger of the response's RFC 5861 `stale-while-revalidate` or
   `stale-if-error` and the configured `cache.WithStaleWhileRevalidate` or
   `cache.WithStaleIfError`. `must-revalidate` withdraws every permission.

A response the origin returns while validating, a 304 or a new 200, answers
the request whatever its remaining freshness. Stale-if-error measures age
when the validation fails, so the time spent waiting on the origin counts
against its window and against `max-age`. A request carrying both `min-fresh`
and `max-stale` receives only fresh responses.

Stale-if-error accepts inner transport errors, including open-circuit and
local rate/concurrency refusals, or 5xx responses. Caller cancellation and
expired caller deadlines remain errors; fallback does not cover failures while
reading a response body.

## Concurrent requests

Requests for one key that arrive together share one origin request. The first
one that the store can't answer goes to the origin; the others wait until its
response is stored and are answered from the store, each with its own body and
headers. That covers a cold miss, a stale entry that needs validating, and a
strict request that arrives during a background revalidation. The key includes
the caller's identity and, for QUERY, the body, so callers with different
credentials never wait for each other.

A request that waited goes to the origin itself when the shared response can't
answer it: the response was not stored, or an unsafe request invalidated it in
the meantime. All the requests that waited go together, never one after the
other. Each `Vary` variant has its own shared request. While the cache doesn't
know yet what a key varies by, requests for other variants wait for the first
response, then share one request per variant.

- **Bound.** A request waits at most `cache.WithCoalesceTimeout`, 2 seconds by default,
  then sends its own. Set it above the origin's usual response time for a slow,
  expensive endpoint, and keep it plus the retries within the client timeout.
  Zero turns waiting off.
- **Cancellation.** A caller whose context ends while it waits gets that error at
  once. When the caller that fetches gives up, one of those waiting takes over.
- **No wait.** A request with `no-cache`, `max-age=0` or `no-store` and every
  [request that bypasses the cache](#supported-http-policy) go straight to the
  origin. So do requests for a key whose last response nobody else could reuse,
  such as one with `no-store`, until a reusable one is stored; the cache
  remembers up to 1024 such keys.
- **Hedging outside the cache** has no effect on a miss: the hedge waits for the
  request it should race. Keep it inside, where `NewClient` puts it.

A response a request waited for carries `Cache-Status: httpx; fwd=miss; collapsed`, or
`fwd=stale; collapsed` for a validation. `metrics.Hook` counts it as it counts the
fetch: a miss, or a hit after a 304.

## Background work and stores

Background revalidations run one per key and are bounded by concurrency
and timeout (defaults: 8, 30 seconds). A refresh that fails or returns a 5xx
leaves the stale entry in place, a 304 updates it, and any other response
replaces it, or removes it when that response cannot be stored (a 401, for
instance). Closing idle connections does not stop
them. `cache.Transport.Close()` cancels them and waits, and
`cache.Transport.Shutdown(ctx)` waits no longer than its context; the direct
constructor returns that handle. A cache that `WithCache` constructs belongs to the
build: give the builder a `Lifecycle` and close it at shutdown, once the
client's callers have stopped:

```go
var background httpx.Lifecycle
client, err := httpx.NewStandard(
	httpx.WithCache(nil, cache.WithStaleWhileRevalidate(time.Minute)),
	httpx.WithLifecycle(&background),
)
if err != nil {
	return err
}
defer func() { err = errors.Join(err, background.Close()) }()
```

A cache the caller constructs with `cache.New` is the caller's to close.
[Builders and lifecycle](composition.md#optional-builders-and-lifecycle) lists
what `Close` releases and what it leaves to its owner.

## Custom stores

A custom `cache.Store` implements one context-aware, error-bearing contract:

```go
type Store interface {
	Get(ctx context.Context, key string) (*Response, bool, error)
	Set(ctx context.Context, key string, value *Response, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}
```

**Values are opaque.** Persist every field of the `cache.Response` and return it
as it was given, and do not validate, normalize or filter values. A store that
drops the times or `VaryHeaders` fails no call, and none of its entries is
served. One that refuses a value because its status is not an HTTP status refuses
the index of every response with `Vary`, which keeps taking the key's
[stripe](#storage-failures) out of use.

**Check it with `cachetest`.** The suite in `httpx/cache/cachetest` holds a store
to this contract from the store's own tests, and names the field or the value a
store gets wrong. `cache.Memory` is held to it the same way:

<!-- excerpt: ../cache/conformance_test.go -->
```go
cachetest.TestStore(t, func(t *testing.T) cache.Store {
	store := newMemory(t)
	return store
}, cachetest.WithSynctest(), cachetest.WithOversizedBody(1<<17))
```

- The function returns an empty store for each check: a new database schema or
  key prefix, say. `cachetest.TestQueryStore` takes a `cache.QueryStore`.
- Expiry waits on the wall clock, two seconds a check, unless
  `cachetest.WithWait` moves the store's own clock. `cachetest.WithSynctest`
  makes that wait instant for a store that does no I/O.
- `cachetest.WithOversizedBody` adds the check of `cache.ErrCapacity`, for a
  store that bounds an entry's size.

The store sees two kinds of entry for a response with `Vary`: an index under the
key itself, with status 0 and a JSON body that lists the variants, and each
variant under a random key of its own. Both count towards the limits of a
`cache.Memory`. A variant is served only while the index lists it, so deleting the
index invalidates all of them. When two processes write one index at the same
moment, a variant can drop out of it: that costs a miss, and the unlisted entry
expires at its TTL. Earlier versions of httpx read an index as a miss, and this
one reads the entries they stored, so both can share a store during an upgrade.

httpx v0.4.0 and earlier kept the URL fragment in the key. Entries a
persistent store holds under such keys are never read or invalidated again;
they expire at the TTL they were written with, at most `cache.WithMaxRetention`.
Keys of fragment-free URLs are unchanged.

httpx v0.9.0 and earlier keyed only on `Authorization`, `Cookie` and the
configured headers. Requests with another credential header start cold once, and
the entries a persistent store holds for them expire the same way. Keys of other
requests are unchanged.

Use `(nil, false, nil)` for a miss. A successful `Set` means storage accepted
the value; return an error for rejected writes. Stores must be concurrent-safe,
treat `cache.Response` values as immutable, and propagate context into every
SQL, blob, network and lock operation. Foreground calls receive the request
context. Background calls receive a detached context preserving request values,
bounded by `cache.WithRevalidation` and canceled by `Close`. Cancellation cannot stop
an adapter that ignores its context; do not hide blocked I/O in an orphan goroutine.

The cache coordinates keys through 256 stripes, which
[storage failures](#storage-failures) describes. Waiting for a stripe is
cancelable. Store calls serialize with publication
and invalidation, while origin requests and body reads run outside that gate.
One generation counter per in-flight key prevents stale writes after
invalidation. The last reader or refresh releases it. Lookup averages O(1).
Writes visit only the target's active and stored keys.

Coalescing, the generation counters and the pause of a stripe after a storage
failure belong to one `cache.Transport`; they are not distributed coordination between processes or
transports sharing a store. A persistent adapter must own cross-process
invalidation, durability and namespace isolation.

## Storage failures

| Operation | Behavior |
|---|---|
| Lookup error | Report `cache.OpRead` and fetch from the origin; `only-if-cached` returns 504 with `detail=store-error` |
| Canceled lookup or stripe wait | Return the caller's context error before origin delivery |
| Failed `Set` | Return the received response without `stored`; report `cache.OpWrite` and [pause the stripe](#after-a-failed-write-or-delete) |
| `Set` refused with `cache.ErrCapacity` | Return the received response without `stored` and report `cache.OpWrite`; the stripe goes on caching, since the store holds nothing under the key |
| Failed or canceled invalidation | Preserve the acknowledged unsafe-method response; report `cache.OpDelete`, mark `detail=invalidation-error`, and [pause the stripe](#after-a-failed-write-or-delete) |
| Failed 304 metadata replacement | Serve the validated response for this request, mark `detail=store-error`, and prevent reuse of older metadata |

A storage failure after origin delivery is a maintenance failure. It must not
turn an acknowledged write into a transport error that invites replay.
`cache.WithOnError` observes each failure synchronously using a `cache.Error`
whose text includes only its operation. `errors.Is` / `errors.As` retain the
underlying cause for classification; do not log an unwrapped backend error
without redaction. Hooks must be quick, concurrent-safe and non-reentrant.
Cache keys, URLs, credential headers and bodies are never observer fields.

### After a failed write or delete

A `Set` or `Delete` that fails may have happened all the same, or may still
happen, so the store can hold a response that should be gone. Canceling the
request while the cache waits to delete counts as such a failure. The key's
stripe then pauses, and with it the 1/256 of all keys that share it:

1. **It is out of use** for 10 seconds. Requests go to the origin and carry
   `detail=store-error`, and each lookup reports `cache.ErrDisabled`. An
   invalidation still deletes from the store.
2. **It resumes with the next request.** Whatever was requested before that
   moment counts as missing, even when a delayed write brings it back.
3. **A failure that follows doubles the pause,** up to 5 minutes. Once the store
   has carried out a write or delete, the next pause is 10 seconds again.

`cache.WithFailurePause` sets both lengths. The keys stay the same, so other
processes that share the store go on invalidating what this one stores.

Two limits matter for a store that outlives the process or serves several:

- **Clocks.** Resuming compares the time a response was requested with the time
  the stripe resumed. Keep the first pause longer than the clocks of the hosts
  can differ, and than a clock may be set back. `cache.Memory` in one process has
  no such limit.
- **Other processes and restarts.** Only the transport that saw the failure
  refuses the old response. Another one, or this program after a restart, can
  serve it until it goes stale or its next fetch replaces it. After an outage of
  the store, purge the affected namespace or switch to a new one if that matters.

`cache.Memory` uses the same interface. It returns `cache.ErrCapacity` when a
single entry exceeds `cache.WithMaxBytes`; that entry is not stored, nor is an
older entry under its key kept, so the transport reports the write and the
stripe stays in use. Set `cache.WithMaxBytes` well above `cache.WithMaxBodyBytes` so that
every body the transport would cache fits. A persistent adapter returns
`cache.ErrCapacity` only under the same condition: nothing remains under the
key. Size limits,
serialization format, corruption detection, tenant separation and durable
recovery belong to a persistent adapter.

## Diagnose a result

Read `Cache-Status`: `httpx; hit` means reuse and can include a stale response
accepted by the request's `max-stale`; `detail=stale-while-revalidate` or
`stale-if-error` identifies those fallback paths; `fwd-status=304` shows revalidation;
`fwd=miss; stored` shows a fetch and store; `collapsed` shows an answer from
[another request's fetch](#concurrent-requests). A missing hit can be correct when
identity, `Vary`, directives, body size or method makes reuse unsafe.

See the [cache and memory options](reference.md#cache) and
[executable cache example](../example_test.go).
