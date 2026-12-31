// Package httpx builds an [http.Client] from [http.RoundTripper] layers and
// decodes its responses into typed values.
//
// The client is net/http's own. Requests, contexts, cookies, redirects and
// streaming bodies keep their standard meaning, and each layer also works
// alone on any transport.
//
// # Building a client
//
// [NewStandard] is the client for ordinary API calls: a tuned base transport,
// compression, three attempts with backoff and a 30-second timeout.
// [NewClient] starts from the base transport and the timeout alone. Both take
// options that add layers, and build them in one order whatever order the
// options come in. From the caller to the network:
//
//	logging, metrics, auth, cache, hedging, retry, rate limit,
//	concurrency limit, circuit breaker, compression, base transport
//
// So a fresh cache hit skips the network, a revalidation is retried, the
// limits and the breaker see every attempt, and the cache stores decoded
// bodies. [WithLayer] puts a transport of the caller's own between two of them,
// and [TransportStack] lists the layers of a client.
//
// A client owns the cache and the base transport it builds. Hand the build a
// [Lifecycle] with [WithLifecycle] and close it at shutdown.
//
// # Layers
//
// Each layer is a package whose constructor wraps one http.RoundTripper, for
// a caller who orders them by hand. Put compression inside retry and the
// cache outside it.
//
//   - transport: the base [http.Transport], its pool and timeouts, and an
//     egress policy that refuses destinations by IP
//   - retry: retries with backoff, a timeout per attempt, a retry budget and
//     hedging
//   - cache: a private HTTP cache with revalidation and stale reuse
//   - compress: gzip, deflate and optional Brotli response decoding
//   - auth: fixed credentials and refreshing bearer tokens, bound to an origin
//   - breaker: a circuit breaker per origin
//   - limit: concurrency and rate limits
//   - logging: request and response records with credentials redacted
//   - metrics: one hook that receives every layer's events
//   - origin: the scheme, host and port those layers key on
//
// # Typed calls
//
// [Get], [Query], [Post], [Put], [Patch], [Delete] and [Do] send a request,
// check its status, read the body within a bound, close it and decode it by
// Content-Type. A status outside 2xx that [WithAcceptedStatus] does not name
// is a [*StatusError], which holds an RFC 9457 [Problem] under
// [WithProblemErrors]. JSON and XML are built in and [WithResponseCodecs]
// takes other codecs. [WithMaxResponseBytes] bounds the decoded body, 10 MiB
// by default.
//
// With client.Do, a nil error is not an HTTP success: check the status,
// bound the read and close the body. [ReadAtMost] reads within a bound, and
// [DrainAndClose] closes a body after draining at most a budget of it, so the
// connection can be reused.
//
// # Optional modules
//
// codec/cbor, codec/msgpack and codec/proto export codecs for
// [WithResponseCodecs], [EncodeRequest] and [DecodeResponse], compress/brotli
// a compressor for [compress.WithCompressor], metrics/prometheus a
// [metrics.Hook] for [WithMetrics], and oauth2 token sources for
// [WithTokenAuth]. Each is its own Go module and is passed where it is used:
// importing one changes no client.
// The core depends only on golang.org/x/time and github.com/sony/gobreaker/v2.
package httpx
