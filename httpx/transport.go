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

// Option configures a client.
type Option func(*clientConfig)

// clientConfig holds configuration for building an http.Client.
type clientConfig struct {
	transport    http.RoundTripper
	transportSet bool // true when WithTransport() was applied
	timeout      time.Duration
	timeoutSet   bool // true when WithTimeout() was applied; zero means "default"
	jar          http.CookieJar

	// Transport stack configuration
	baseOpts        []BaseOption
	compressionOpts []CompressionOption
	cacheStore      CacheStore
	cacheOpts       []CacheOption
	retryOpts       []RetryOption
	metricsHook     MetricsHook
	loggingHook     LoggingHook
	loggingOpts     []LoggingOption
	limiterMax      int
	limiterOpts     []LimiterOption
	rateLimitRPS    float64
	rateLimitBurst  int
	rateLimitOpts   []RateLimitOption
	circuitOpts     []CircuitOption
	hedgingDelay    time.Duration
	hedgingOpts     []HedgingOption
	budget          *RetryBudget
	authBindings    []AuthBinding
	tokenBindings   []TokenBinding
	lifecycle       *Lifecycle
	lifecycleSet    bool // true when WithLifecycle() was applied, even with nil

	// Feature flags
	useCompression    bool
	useCache          bool
	useRetry          bool
	useMetrics        bool
	useLogging        bool
	useLimiter        bool
	useRateLimit      bool
	useCircuitBreaker bool
	useHedging        bool
}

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
	// OnRetry reports that the attempt-th attempt failed and another
	// follows. cause groups the failure; err is nil for a retried status.
	OnRetry(req *http.Request, attempt int, cause RetryCause, err error)
	// OnCacheHit reports a response served from the cache, fresh or stale. A
	// request that waited for another's fetch (see CacheTransport) counts as
	// that fetch did: here after a 304, otherwise as a miss.
	OnCacheHit(req *http.Request, fresh bool)
	// OnCacheMiss reports a request the cache could not answer from storage.
	OnCacheMiss(req *http.Request)
	// OnCircuitStateChange reports an origin's breaker changing state. A
	// Reset, and dropping a breaker that was not closed, report a change to
	// closed. Changes arrive one at a time, in the order they happened.
	OnCircuitStateChange(origin Origin, from, to State)
	// OnLimiterBlocked reports a request that found every concurrency slot
	// taken and waits for one. A wait that WithAcquireTimeout ends reaches
	// OnResponse as ErrLimiterTimeout.
	OnLimiterBlocked(req *http.Request)
	// OnRateLimited reports a request the rate limiter refused with
	// ErrRateLimited.
	OnRateLimited(req *http.Request)
	// OnHedge reports a hedge sent for req. attempt counts the attempts
	// launched for the call, so the first hedge is 2.
	OnHedge(req *http.Request, attempt int)
	// OnHedgeWon reports that the response returned for req came from a
	// hedge, the attempt-th attempt, and not from the first.
	OnHedgeWon(req *http.Request, attempt int)
	// OnRetryBudgetExhausted reports a retry of req that its RetryBudget
	// did not allow: the caller gets the failed attempt's response or error.
	OnRetryBudgetExhausted(req *http.Request)
	// OnHedgeBudgetExhausted reports a hedge of req that its RetryBudget
	// did not allow: the call goes on with the attempts already sent.
	OnHedgeBudgetExhausted(req *http.Request)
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

// metricsHookOrNoop returns the hook or a noop if nil.
func metricsHookOrNoop(h MetricsHook) MetricsHook {
	if h == nil {
		return BaseMetricsHook{}
	}
	return h
}

// loggingHookOrNoop returns the hook or a noop if nil.
func loggingHookOrNoop(h LoggingHook) LoggingHook {
	if h == nil {
		return noopLoggingHook{}
	}
	return h
}
