package httpx

import (
	"context"
	"net/http"
	"time"
)

// Encoding constants for compression.
const (
	EncodingBrotli   = "br"
	EncodingGzip     = "gzip"
	EncodingDeflate  = "deflate"
	EncodingZstd     = "zstd"
	EncodingIdentity = "identity"
)

// ContentType constants for codecs.
const (
	ContentTypeJSON        = "application/json"
	ContentTypeXML         = "application/xml"
	ContentTypeMsgpack     = "application/msgpack"
	ContentTypeProtobuf    = "application/protobuf"
	ContentTypeFormURL     = "application/x-www-form-urlencoded"
	ContentTypeOctetStream = "application/octet-stream"
)

// Codec handles encoding/decoding for a content type.
type Codec interface {
	ContentType() string
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
}

// MetricsHook receives every layer's events for observability. A client
// from NewClient hands the hook given to WithMetrics to each layer it builds.
// A layer built on its own takes the hook through its own option:
// WithRetryHook, WithCacheHook, WithCircuitHook, WithLimiterHook,
// WithRateLimitHook or WithHedgingHook.
//
// Methods may be added to this interface as layers gain events. Embed
// BaseMetricsHook in an implementation so that it still compiles when one
// is.
//
// Each method is a plain call on the goroutine of the request that caused
// the event, with no lock of this package held. A hook that blocks holds
// that request, and one that panics takes it down. Requests run
// concurrently, so the methods do too. Those that receive a request receive
// the live one: label by its method or a caller's own name for the client,
// never by its URL or headers.
type MetricsHook interface {
	// OnRequest reports a request entering a MetricsTransport.
	OnRequest(req *http.Request)
	// OnResponse reports that request's round trip ending, with the
	// response or the error the layers below returned.
	OnResponse(req *http.Request, resp *http.Response, duration time.Duration, err error)

	RetryHook
	HedgingHook
	CacheHook
	CircuitHook
	LimiterHook
	RateLimitHook
}

// BaseMetricsHook implements MetricsHook with methods that do nothing. Embed
// it and define the events an implementation counts.
type BaseMetricsHook struct{}

// OnRequest does nothing.
func (BaseMetricsHook) OnRequest(*http.Request) {}

// OnResponse does nothing.
func (BaseMetricsHook) OnResponse(*http.Request, *http.Response, time.Duration, error) {}

// OnRetry does nothing.
func (BaseMetricsHook) OnRetry(*http.Request, int, RetryCause, error) {}

// OnCacheHit does nothing.
func (BaseMetricsHook) OnCacheHit(*http.Request, bool) {}

// OnCacheMiss does nothing.
func (BaseMetricsHook) OnCacheMiss(*http.Request) {}

// OnCircuitStateChange does nothing.
func (BaseMetricsHook) OnCircuitStateChange(Origin, State, State) {}

// OnLimiterBlocked does nothing.
func (BaseMetricsHook) OnLimiterBlocked(*http.Request) {}

// OnRateLimited does nothing.
func (BaseMetricsHook) OnRateLimited(*http.Request) {}

// OnHedge does nothing.
func (BaseMetricsHook) OnHedge(*http.Request, int) {}

// OnHedgeWon does nothing.
func (BaseMetricsHook) OnHedgeWon(*http.Request, int) {}

// OnRetryBudgetExhausted does nothing.
func (BaseMetricsHook) OnRetryBudgetExhausted(*http.Request) {}

// OnHedgeBudgetExhausted does nothing.
func (BaseMetricsHook) OnHedgeBudgetExhausted(*http.Request) {}

// RetryCause groups retries into status, network, timeout or unknown causes.
// The status category combines HTTP 429, 502, 503 and 504; it does not
// distinguish rate-limit responses from server failures.
type RetryCause string

// RetryCause values.
const (
	// RetryCauseStatus — server returned a retryable HTTP status
	// (502/503/504/429).
	RetryCauseStatus RetryCause = "status"
	// RetryCauseNetwork — network-level error (connection reset,
	// connection refused, broken pipe, EOF).
	RetryCauseNetwork RetryCause = "network"
	// RetryCauseTimeout — net.Error.Timeout() was true: a dial, TLS
	// handshake or response header timeout, or WithAttemptTimeout's.
	RetryCauseTimeout RetryCause = "timeout"
	// RetryCauseUnknown — retryIf returned true but the cause didn't
	// match any of the above. Caller's custom retry condition.
	RetryCauseUnknown RetryCause = "unknown"
)

// LoggingHook receives logging events from a LoggingTransport. Both methods
// receive redacted snapshots without bodies (see LoggingTransport); resp is
// nil when the wrapped transport returned none; a transport may return both
// a response and an error.
type LoggingHook interface {
	LogRequest(req *http.Request)
	LogResponse(req *http.Request, resp *http.Response, duration time.Duration, err error)
}

// CacheStore is the storage behind CacheTransport. Implementations must be
// safe for concurrent use and must treat stored values as immutable. ttl > 0
// bounds how long an entry may be returned; ttl <= 0 means no expiry.
// Calls must honor ctx and preserve atomic values. A miss is (nil, false, nil);
// a nil Set/Delete error confirms the operation completed. Stores must not
// retain per-request contexts. Shared stores own cross-process invalidation.
type CacheStore interface {
	Get(ctx context.Context, key string) (*CachedResponse, bool, error)
	Set(ctx context.Context, key string, value *CachedResponse, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

// CachedResponse is a response held by CacheTransport. Freshness is derived
// from Header (Cache-Control, Expires, Date, Age) and the request and
// response times (RFC 9111 §4.2).
type CachedResponse struct {
	StatusCode   int
	Header       http.Header
	Body         []byte
	RequestTime  time.Time   // when the request that produced it was sent
	ResponseTime time.Time   // when it was received
	VaryHeaders  http.Header // request header values named by the response's Vary
}

// AuthProvider adds authentication to requests.
type AuthProvider interface {
	AddAuth(req *http.Request) error
}

// wrappedTransport is implemented by transports that wrap another transport.
type wrappedTransport interface {
	Unwrap() http.RoundTripper
}

// noopLoggingHook is internal - pass nil to transports instead.
type noopLoggingHook struct{}

func (noopLoggingHook) LogRequest(*http.Request)                                        {}
func (noopLoggingHook) LogResponse(*http.Request, *http.Response, time.Duration, error) {}

// loggingHookOrNoop returns the hook or a noop if nil.
func loggingHookOrNoop(h LoggingHook) LoggingHook {
	if h == nil {
		return noopLoggingHook{}
	}
	return h
}
