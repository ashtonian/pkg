// Package httpx implements composable HTTP behavior as [http.RoundTripper]
// decorators: conditional caching, compression negotiation, and safe retry
// with backoff. Use them with an ordinary [http.Client], standard requests
// and responses, and an existing transport's TLS, proxy and pool settings.
//
// # Transports first
//
// [NewRetryTransport], [NewCompressionTransport] and [NewCacheTransport]
// each wrap one http.RoundTripper, and the result of one is the base of the
// next, so the order is the caller's. Assign the result to
// http.Client.Transport and use http.NewRequestWithContext and client.Do.
// [NewClient] builds the layers its options name in a fixed order, and
// [NewStandard] is NewClient with the defaults for ordinary API calls.
// Request contexts, cookies, redirects, status codes and streaming bodies
// keep their standard net/http interfaces. Reuse clients and transports.
//
// Put compression inside retry and cache outside retry. This lets fresh
// cache hits skip the network, while revalidation uses the retry policy and
// the cache stores decoded responses. If used, auth runs before cache lookup;
// rate limits, concurrency limits and breakers normally run per attempt.
//
// # HTTP caching
//
// [CacheTransport] is an opt-in private HTTP cache. It follows freshness,
// Cache-Control, Vary and identity boundaries, revalidates with ETag or
// Last-Modified, and merges a 304 response with the stored representation.
// [MemoryCache] bounds retained entries and bytes; [CacheStore] permits a
// custom store with context and error results on every operation. Storage
// maintenance errors preserve received responses and are observed through
// [WithOnCacheError]; uncertain mutations disable their coordination stripe.
// Stale reuse is opt-in through origin directives or options.
//
// Identity includes the effective authority, every request header that holds a
// credential by its name (Authorization, Cookie, X-Api-Key) and the headers
// [WithCacheIdentityHeaders] adds. Configure all other identity headers; use
// separate stores for identities hidden in a transport, such as mTLS.
// [WithQueryCache] keys QUERY results by content and representation headers.
// Caller-conditional, ranged, HEAD and body-bearing GET requests bypass cache.
//
// # Compression and retry
//
// [CompressionTransport] negotiates gzip and deflate, with optional Brotli,
// and decodes supported complete response bodies lazily. Read errors remain
// body-read errors; partial representations keep their encoded bytes. Go's
// default transport already handles basic gzip; this layer supplies
// configurable accepted encodings and lazy decoding as a reusable decorator.
//
// [RetryTransport] defaults to three total attempts with exponential backoff,
// jitter and Retry-After handling, subject to the request's deadline.
// [WithAttemptTimeout] bounds each attempt, so that one a server never answers
// leaves time for the next. Retry
// requires an idempotent method, an Idempotency-Key, a request context
// declared replay-safe ([WithReplaySafe]), or explicit
// [WithRetryNonIdempotent] permission, plus a replayable body. The server must
// implement deduplication for an idempotency key to make writes safe.
// Unknown streams are recorded as sent, within a bound, rather than buffered
// before the transport can honor cancellation.
//
// # Credentials and destinations
//
// [NewTokenSource] serializes context-aware bearer refresh. [TokenTransport]
// binds the source to the URL origin and effective Host, refreshes on expiry
// or rejection, and replays a 401 once when the request body is replayable.
// Waiters cancel independently. The source owner calls Close; transports
// borrow sources and do not close them with idle connections.
//
// [WithEgressPolicy] installs an immutable [EgressPolicy] on the base dialer,
// checks resolved IPs before connecting, and disables proxies. Trusted
// prefixes are operator configuration. [ErrDestinationRefused] is never
// retried or counted as a circuit failure, including with custom classifiers.
//
// # Optional policies and helpers
//
// Circuit breakers, rate and concurrency limits, hedging, origin-bound auth,
// redacted logging and metrics are independent transports too. Their order
// determines whether they observe logical calls or individual attempts.
// [TransportStack] inspects layers; built-in layers expose Unwrap.
//
// [NewClient] and [NewStandard] are optional builders returning *http.Client.
// Both default to a tuned base transport and 30-second timeout; NewStandard
// also enables compression and retry. Other policies must be enabled.
// Builders use [CheckQueryRedirect] for same-origin QUERY replay.
// [Get], [Query], [Post], [Put], [Patch] and [Do] decode bounded 2xx values
// by Content-Type and return a [*StatusError] for any other status. JSON and XML are built in; MessagePack and protobuf use
// separate modules. [WithMaxResponseBytes] defaults to 10 MiB after
// decompression. [ReadAtMost] bounds complete reads without typed decoding.
//
// # Status, bodies and shutdown
//
// A nil error from client.Do is not an HTTP success check: inspect the status
// and close the body, which remains streaming and needs an application-owned
// bound. The typed helpers and [Delete] do all three. They return a
// [*StatusError] for a status outside 2xx that [WithAcceptedStatus] does not
// name, and have closed the body, which resp.Body replays.
// [DrainAndClose] explicitly bounds cleanup of a remaining body and reports
// drain/close observations separately from application acceptance. Its caller
// transfers cleanup ownership; no second deferred Close is needed.
// EOF, read error or Close releases limiter slots and hedge winner contexts.
// Call [CacheTransport.Close] to stop background refreshes before closing
// idle transport connections with http.Client.CloseIdleConnections. NewClient
// and NewStandard own the cache and base transport they construct: give the
// build a [Lifecycle] with [WithLifecycle] and close that instead.
//
// # Optional modules
//
// codec/msgpack and codec/proto export codecs for [WithResponseCodecs],
// [EncodeRequest] and [DecodeResponse], compress/brotli exports a
// compressor for [WithCompressor], and metrics/prometheus exports a
// [MetricsHook] for [WithMetrics]. Importing one changes no client: each is
// passed where it is used. Each optional dependency is a separate Go module;
// the core depends only on golang.org/x/time and github.com/sony/gobreaker/v2.
package httpx
