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
defer cache.Close()
```

For a server returning `ETag: "v1"` with `Cache-Control: no-cache`:

1. The first GET fetches and stores the response.
2. The next GET sends `If-None-Match: "v1"` to the server.
3. A `304 Not Modified` with a matching ETag updates metadata and returns the original
   successful response with its body to the caller. A new `200` replaces it.

`Last-Modified` works similarly through `If-Modified-Since`. If the server
allows freshness with `max-age`, an entry can be reused without revalidation
until it becomes stale. `ETag` alone allows storage for validation, not a
fresh hit. The [quick start](../examples/quickstart/main.go) combines this
with compression and retries; its tests exercise real HTTP responses.

A 304 with a conflicting validator, or one received without sending a
condition, passes through as a 304 and retires the cached result. A conditional
304 can confirm the current result without identifying it for a metadata
update under [RFC 9111 §4.3.4](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.3.4).
For example, the server might omit the validator or return a strong ETag
that only matches a stored weak ETag by weak comparison. The cache serves
the body once with `Cache-Control: no-store` and removes the entry.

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

A QUERY never invalidates GETs. By default it bypasses storage. Enable
[`QUERY`](requests.md#http-query) caching only where the response can safely be
reused and every input to authorization is represented in the partition.
For example, to allow up to 64 KiB of query content per request on a client
whose tenant and policy are carried in headers, use

```go
cache, err := httpx.NewCacheTransport(base, nil,
    httpx.WithQueryCache(64 << 10),
    httpx.WithCacheIdentityHeaders("X-Tenant", "X-Policy"),
)
```

The cache snapshots up to the request limit plus one byte before sending.
It keys the actual outgoing bytes. It bypasses storage for a missing or
malformed media type, opaque URL, trailers, an empty body, a stream without
`GetBody`, a length mismatch, a read failure or an oversized body. The
transport forwards the buffered prefix with the remaining stream or its
read error. Canceling a read closes the request body, which must unblock
the read as required by `http.Request`. The response limit is independent.

GET keys keep their existing format. A separate QUERY v1 key uses SHA-256
over the identity-partitioned target, length-delimited `Content-Type`,
`Content-Encoding`, `Content-Language` and `Content-Location` fields and the
complete content. No JSON or encoding normalization is applied. The cache
stores the result and its normal response metadata, never the query body.
Protect the store because responses and `Vary` values can contain secrets.
Keep caching off for sensitive results or send `Cache-Control: no-store`.

Each query uses the same freshness and `Vary` rules as GET. Foreground and
background validations replay the snapshot with its representation headers.
An unsafe write invalidates GET and all indexed QUERY entries for each
affected target in the caller's partition. A query with a different URI
query string names a separate target.

`MemoryCache` implements `QueryCacheStore`. Its index holds at most one
membership per retained query entry. Target bytes count against the byte
cap, and eviction, expiry and replacement remove the membership with the
entry. Lookup is O(1) on average. Invalidation visits only the affected
target's entries.

A custom `QueryCacheStore` must implement three operations consistently.

- `SetQuery` stores and indexes an entry under its target atomically.
- `DeleteEntry` removes only the key being revalidated.
- `Delete` atomically removes the target and all its indexed queries. Every
  writer calls this method, including clients with QUERY caching off.

A GET-only store remains valid with QUERY caching off. Adapters that
namespace keys must apply the same mapping to the target and entry keys
in all operations before opting in. Use a separate namespace from writers
that cannot invalidate QUERY variants. Across processes the store owns
coordination.

## Identity and authority

Keys include the effective target authority (including `Request.Host`) and
hash `Authorization`, `Cookie` and every configured identity header. A change
in one of those values creates a distinct partition. The target excludes the
URL fragment, which never reaches the origin: `/doc#summary` and `/doc` share
one stored response, and a write through either invalidates it. Path escaping
and the query string remain part of the key. Other headers are not
included automatically: for API-key authentication, configure
`WithCacheIdentityHeaders("X-API-Key")`, or the actual custom header name.
Configure every header the application uses to identify the caller.
`Vary` also checks the fields named by the response; `Vary: Host` reads the
effective authority.

A client certificate or identity hidden inside a custom transport is not a
header: use a separate client/store or an explicit identity header. Custom
chains must put auth outside cache so credentials exist when the cache key
is computed. Do not share a store across different identities while omitting
those identity dimensions.

Partitioning separates stored responses by those inputs. The application
still owns authentication, authorization and tenant boundaries. Query-string
credentials remain part of the URL in the cache key; they are not hashed by
the header-partition mechanism. Protect a custom store accordingly.

## Supported HTTP policy

Storage requires a validator or explicit freshness, plus one of these status
codes: 200, 203, 204, 300, 301, 308, 404, 405, 410, 414 or 501. Other statuses
pass through without being stored. Each primary key retains one matching
`Vary` variant at a time; fetching another variant can replace it.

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
| HEAD, Range, caller conditions, GET with a body or ineligible QUERY | Bypass cache; a synthetic 504 under `only-if-cached` |
| Unsafe method with a response below 400 | Invalidate target plus same-origin `Location` / `Content-Location` targets within the request's cache partition |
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

Invalidation applies within the request's cache partition and this transport's
coordination state. It does not invalidate other identities' entries or
related collection URLs. An in-flight fetch that crosses an invalidation in
the same transport cannot publish its older representation back into the store.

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

## Background work and stores

Background revalidations coalesce per key and are bounded by concurrency
and timeout (defaults: 8, 30 seconds). Closing idle connections does not stop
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

httpx v0.4.0 and earlier kept the URL fragment in the key. Entries a
persistent store holds under such keys are never read or invalidated again;
they expire at the TTL they were written with, at most `WithMaxRetention`.
Keys of fragment-free URLs are unchanged.

Use `(nil, false, nil)` for a miss. A successful `Set` means storage accepted
the value; return an error for rejected writes. Stores must be concurrent-safe,
treat `CachedResponse` values as immutable, and propagate context into every
SQL, blob, network and lock operation. Foreground calls receive the request
context. Background calls receive a detached context preserving request values,
bounded by `WithRevalidation` and canceled by `Close`. Cancellation cannot stop
an adapter that ignores its context; do not hide blocked I/O in an orphan goroutine.

Cache stripe admission is cancelable. Store calls serialize with publication
and invalidation, while origin requests and body reads run outside that gate.
Each distinct entry being read or refreshed has one generation counter.
A full revalidation retires just that entry. A write advances every active
counter for its target so an earlier response cannot repopulate the cache.
The last reader or background refresh releases the counter. The index is
bounded by the number of distinct in-flight keys. Lookups are O(1) on
average and writes visit only the active and stored keys for that target.

Coalescing, generation fences and failure quarantine belong to one
`CacheTransport`; they are not distributed coordination between processes or
transports sharing a store. A persistent adapter must own cross-process
invalidation, durability and namespace isolation.

## Storage failures

| Operation | Behavior |
|---|---|
| Lookup error | Report `CacheRead` and fetch from the origin; `only-if-cached` returns 504 with `detail=store-error` |
| Canceled lookup or stripe wait | Return the caller's context error before origin delivery |
| Failed `Set`, including rejected capacity | Return the received response without `stored`; report `CacheWrite` and disable the affected stripe |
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
single entry exceeds `WithMaxBytes`; that entry is not stored. Size limits,
serialization format, corruption detection, tenant separation and durable
recovery belong to a persistent adapter.

## Diagnose a result

Read `Cache-Status`: `httpx; hit` means reuse and can include a stale response
accepted by the request's `max-stale`; `detail=stale-while-revalidate` or
`stale-if-error` identifies those fallback paths; `fwd-status=304` shows revalidation;
`fwd=miss; stored` shows a fetch and store. A missing hit can be correct when
identity, `Vary`, directives, body size or method makes reuse unsafe.

See the [cache and memory options](reference.md#cache) and
[executable cache example](../example_test.go).
