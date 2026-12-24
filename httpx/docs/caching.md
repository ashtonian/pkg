# HTTP caching

[Quick start](../README.md) · [Guides](README.md) · [Options and API](reference.md)

## Add ETag revalidation to a standard client

Wrap the client's transport and keep using `client.Do`. The cache manages
validators and stored responses; callers do not need a cache-specific request
or response type:

```go
cache, err := httpx.NewCacheTransport(http.DefaultTransport, nil)
if err != nil {
	return err
}
client := &http.Client{Transport: cache, Timeout: 10 * time.Second}
defer client.CloseIdleConnections()
defer func() { err = errors.Join(err, cache.Close()) }()
```

For a server returning `ETag: "v1"` with `Cache-Control: no-cache`:

1. The first GET fetches and stores the response.
2. The next GET sends `If-None-Match: "v1"` to the server.
3. A matching 304 updates metadata and reuses the body. A new 200 replaces it.

`Last-Modified` works similarly through `If-Modified-Since`. If the server
allows freshness with `max-age`, an entry can be reused without revalidation
until it becomes stale. `ETag` alone allows storage for validation, not a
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

`NewCacheTransport(base, nil)` installs a bounded memory store: at most 1024 entries,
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
cache, err := httpx.NewCacheTransport(base, nil,
	httpx.WithQueryCache(64<<10),
	httpx.WithCacheIdentityHeaders("X-Tenant", "X-Policy"),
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

`MemoryCache` tracks one target per stored query and counts target bytes
against its cap. Custom `QueryCacheStore` implementations must namespace
both keys consistently and remove index entries on eviction.

- `SetQuery` atomically stores and indexes a result.
- `DeleteEntry` retires one key on revalidation.
- `Delete` atomically invalidates GET and all queries for the target, even
  when QUERY caching is off. Isolate writers that cannot do this.

## Identity and authority

The cache keeps one caller's responses from another's by request headers and
nothing else. The key hashes the values of:

- **Every header that holds a credential by its name:** `Authorization`,
  `Cookie`, `X-Api-Key`, `X-Tenant-Token` and any other with a
  [credential word](security-observability.md#credential-names) in it. It is
  the rule logging redacts by.
- **The header an API key provider sends,** whatever its name, when `NewClient`
  builds both the auth layer and the cache. A `ChainAuthProvider`'s API keys
  count too.
- **The headers `WithCacheIdentityHeaders` names.**

Name with `WithCacheIdentityHeaders` every other header that identifies the
caller: a tenant or policy header, one set by a `FuncAuthProvider` or your own
`AuthProvider`, and in a chain you compose yourself an API key header without a
credential word in its name.

A caller the request does not name needs a separate store: a client
certificate, or an identity hidden inside a custom transport. Custom chains must
put auth outside cache so credentials exist when the cache key is computed.

A change in one of those values creates a distinct partition, so a rotated
bearer token or session cookie starts a cold one; entries under the old value
stay in the store, unread, until they expire or are evicted
([token rotation](authentication.md#origin-replay-and-cache-boundaries) has
the sizing advice). A credential header whose value changes on every request,
such as an `X-Signature` over a timestamp, therefore never gets a hit, and each
response it fetches takes store capacity: leave the cache off for such requests.

The key also holds the effective target authority (including `Request.Host`),
the path as escaped and the query string. It excludes the URL fragment, which
never reaches the origin: `/doc#summary` and `/doc` share one stored response,
and a write through either invalidates it. `Vary` also checks the fields named
by the response; `Vary: Host` reads the effective authority.

Partitioning separates stored responses by those inputs. The application
still owns authentication, authorization and tenant boundaries. Query-string
credentials remain part of the URL in the cache key; they are not hashed by
the header-partition mechanism. Protect a custom store accordingly.

### Cookies a response sets

`Set-Cookie` and `Set-Cookie2` reach only the caller whose request went to the
origin, with a 304 as with a full response. The cache stores the response
without them, and a hit never carries one, whatever another transport left in a
shared store. HTTP allows a response that sets a cookie to be cached
([RFC 9111 §7.3](https://www.rfc-editor.org/rfc/rfc9111.html#section-7.3)); if
its body belongs to one caller too, the origin has to say so with `no-store`, or
that caller's requests need an identity header.

`WithSetCookieReplay` stores the cookies and replays them on every hit. A
replayed session cookie signs its receiver in as the first caller, so use it
only when the origin sets the same cookies for everyone.

## Supported HTTP policy

Storage requires a validator or explicit freshness, plus one of these status
codes: 200, 203, 204, 300, 301, 308, 404, 405, 410, 414 or 501. Other statuses
pass through without being stored.

A response with `Vary` is kept beside the others of its key, one per combination
of values the named request fields had, up to `WithMaxVaryVariants` (8). A new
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
`Authorization`, `Cookie` and the headers of `WithCacheIdentityHeaders` count in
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
   `stale-if-error` and the configured `WithStaleWhileRevalidate` or
   `WithStaleIfError`. `must-revalidate` withdraws every permission.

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

- **Bound.** A request waits at most `WithCoalesceTimeout`, 2 seconds by default,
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
`fwd=stale; collapsed` for a validation. `MetricsHook` counts it as it counts the
fetch: a miss, or a hit after a 304.

## Background work and stores

Background revalidations run one per key and are bounded by concurrency
and timeout (defaults: 8, 30 seconds). A refresh that fails or returns a 5xx
leaves the stale entry in place, a 304 updates it, and any other response
replaces it, or removes it when that response cannot be stored (a 401, for
instance). Closing idle connections does not stop
them. `CacheTransport.Close()` cancels them and waits; the direct constructor
returns that handle. A cache that `WithCache` or a `WithCacheT` layer
constructs belongs to the build: give the builder a `Lifecycle` and close it
at shutdown, once the client's callers have stopped:

```go
var background httpx.Lifecycle
client, err := httpx.NewStandard(
	httpx.WithCache(nil, httpx.WithStaleWhileRevalidate(time.Minute)),
	httpx.WithLifecycle(&background),
)
if err != nil {
	return err
}
defer func() { err = errors.Join(err, background.Close()) }()
```

For a chain, including `ResilientChain` and `APIClientChain`, use
`Chain.BuildWithLifecycle(&background, base)` or
`Chain.ClientWithLifecycle(&background, base, timeout)`. `Close` cancels each
owned cache's refreshes and waits for them, then closes the idle connections
of a base transport the builder constructed. It never closes a store, a base
passed to `WithTransport` or `Build`, or a cache the caller constructed, even
when `Unwrap` reaches it. See [builders and lifecycle](composition.md#optional-builders-and-lifecycle).

A custom `CacheStore` implements one context-aware, error-bearing contract:

```go
type CacheStore interface {
	Get(ctx context.Context, key string) (*CachedResponse, bool, error)
	Set(ctx context.Context, key string, value *CachedResponse, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}
```

The store sees two kinds of entry for a response with `Vary`: an index under the
key itself, with status 0 and a JSON body that lists the variants, and each
variant under a random key of its own. Both count towards the limits of a
`MemoryCache`. A variant is served only while the index lists it, so deleting the
index invalidates all of them. When two processes write one index at the same
moment, a variant can drop out of it: that costs a miss, and the unlisted entry
expires at its TTL. Earlier versions of httpx read an index as a miss, and this
one reads the entries they stored, so both can share a store during an upgrade.

httpx v0.4.0 and earlier kept the URL fragment in the key. Entries a
persistent store holds under such keys are never read or invalidated again;
they expire at the TTL they were written with, at most `WithMaxRetention`.
Keys of fragment-free URLs are unchanged.

httpx v0.10.0 and earlier keyed only on `Authorization`, `Cookie` and the
configured headers. Requests with another credential header start cold once, and
the entries a persistent store holds for them expire the same way. Keys of other
requests are unchanged.

Use `(nil, false, nil)` for a miss. A successful `Set` means storage accepted
the value; return an error for rejected writes. Stores must be concurrent-safe,
treat `CachedResponse` values as immutable, and propagate context into every
SQL, blob, network and lock operation. Foreground calls receive the request
context. Background calls receive a detached context preserving request values,
bounded by `WithRevalidation` and canceled by `Close`. Cancellation cannot stop
an adapter that ignores its context; do not hide blocked I/O in an orphan goroutine.

Cache stripe admission is cancelable. Store calls serialize with publication
and invalidation, while origin requests and body reads run outside that gate.
One generation counter per in-flight key prevents stale writes after
invalidation. The last reader or refresh releases it. Lookup averages O(1).
Writes visit only the target's active and stored keys.

Coalescing, generation fences and failure quarantine belong to one
`CacheTransport`; they are not distributed coordination between processes or
transports sharing a store. A persistent adapter must own cross-process
invalidation, durability and namespace isolation.

## Storage failures

| Operation | Behavior |
|---|---|
| Lookup error | Report `CacheRead` and fetch from the origin; `only-if-cached` returns 504 with `detail=store-error` |
| Canceled lookup or stripe wait | Return the caller's context error before origin delivery |
| Failed `Set` | Return the received response without `stored`; report `CacheWrite` and disable the affected stripe |
| `Set` refused with `ErrCacheCapacity` | Return the received response without `stored` and report `CacheWrite`; the stripe goes on caching, since the store holds nothing under the key |
| Failed or canceled invalidation | Preserve the acknowledged unsafe-method response; report `CacheDelete`, mark `detail=invalidation-error`, and disable the affected stripe |
| Failed 304 metadata replacement | Serve the validated response for this request, mark `detail=store-error`, and prevent reuse of older metadata |

A storage failure after origin delivery is a maintenance failure. It must not
turn an acknowledged write into a transport error that invites replay.
`WithOnCacheError` observes each failure synchronously using a `CacheError`
whose text includes only its operation. `errors.Is` / `errors.As` retain the
underlying cause for classification; do not log an unwrapped backend error
without redaction. Hooks must be quick, concurrent-safe and non-reentrant.
Cache keys, URLs, credential headers and bodies are never observer fields.

The cache uses a fixed 256-stripe coordination table. An uncertain mutation
disables its stripe, including unrelated keys mapped there, for the remaining
transport lifetime. Later requests bypass storage and carry
`detail=store-error`; a lookup reports `ErrCacheDisabled`. This bounded fail-closed
state prevents an older durable entry or in-flight fetch from reappearing.
After repairing storage, purge the affected durable namespace or switch to a
new namespace before constructing a replacement cache transport. Reconstructing
a transport over untouched old entries would discard its safety state.

`MemoryCache` uses the same interface. It returns `ErrCacheCapacity` when a
single entry exceeds `WithMaxBytes`; that entry is not stored, nor is an
older entry under its key kept, so the transport reports the write and keeps
the stripe. Set `WithMaxBytes` well above `WithMaxCacheBodyBytes` so that
every body the transport would cache fits. A persistent adapter returns
`ErrCacheCapacity` only under the same condition: nothing remains under the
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
