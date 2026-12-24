package httpx

import (
	"net/http"
	"time"
)

// NewStandard returns an *http.Client with compression, safe retries and
// a bounded timeout for ordinary outbound API calls. Pass
// additional [Option]s to override or extend the defaults for a
// specific call site (e.g. circuit breaker around a flaky upstream,
// hedging for a latency-sensitive endpoint).
//
// Default configuration:
//
//   - Base transport with HTTP/2 + tuned pool defaults
//     (MaxIdleConns 100 / MaxIdleConnsPerHost 10 / IdleConnTimeout 90s
//     / TLSHandshakeTimeout 10s / ResponseHeaderTimeout 30s)
//   - Compression (gzip and zlib deflate; optional registered encodings)
//   - Retry with exponential backoff (3 attempts; transient failures) for
//     idempotent requests, requests carrying Idempotency-Key and requests
//     whose context comes from WithReplaySafe; any other POST or PATCH is
//     sent once unless the client opts in with WithRetryNonIdempotent
//   - 9s for each attempt to send the request and receive the response headers,
//     a POST or PATCH that is sent once included
//   - 30s overall request timeout, which all three attempts and their backoff
//     fit in, so that a server that accepts a request and never answers is
//     retried
//
// An endpoint that needs longer to answer, or a body that takes longer to
// upload, needs WithRetry([WithAttemptTimeout](d)) as well as a longer
// WithTimeout, which does not lengthen the attempts. An attempt timeout of 0
// leaves them to the base transport's timeouts.
//
// No HTTP cache is wired by default. Callers that want one opt in with
// WithCache, which partitions stored responses by the request headers that hold
// a credential by their name, an API key provider's header and any
// WithCacheIdentityHeaders. Configure all other identity headers;
// identities hidden in a transport, such as mTLS, need separate stores. Pass
// WithLifecycle to stop the cache's background revalidations at shutdown.
//
// Callers that need cancellation pass a [context.Context] with a
// deadline; the 30s ceiling is the upper bound, not the floor.
//
// Codec note: httpx ships JSON + XML codecs natively. MsgPack is opt-in
// via the separate codec/msgpack module; protobuf uses codec/proto.
// Import only the formats your application needs.
//
// NewStandard returns an error wrapping [ErrInvalidConfig] when an override
// is invalid; the defaults alone always validate.
func NewStandard(opts ...Option) (*http.Client, error) {
	defaults := []Option{
		WithBaseTransport(WithHTTP2()),
		WithCompression(),
		WithRetry(WithMaxAttempts(3), WithAttemptTimeout(9*time.Second)),
		WithTimeout(30 * time.Second),
	}
	all := make([]Option, 0, len(defaults)+len(opts))
	all = append(all, defaults...)
	all = append(all, opts...)
	standard, err := NewClient(all...)
	return standard, err
}

// MustNewStandard is [NewStandard] for statically known options: it panics
// when they are invalid, like regexp.MustCompile. Use it only for zero-config
// defaults built from literal options; call NewStandard and handle the error
// whenever an option value comes from runtime configuration.
func MustNewStandard(opts ...Option) *http.Client {
	c, err := NewStandard(opts...)
	if err != nil {
		panic(err)
	}
	return c
}
