package httpx

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

// This file holds the names the add-on modules and the Gin example call that
// live in a layer package. Each of those modules requires a released httpx, so
// it builds against that release and against this tree at once, which only a
// name both hold allows. The file goes once they require a release that has the
// layer packages. Call the layer package each name forwards to.

// Origin is [origin.Origin].
type Origin = origin.Origin

// OriginOf is [origin.Of].
func OriginOf(u *url.URL) Origin {
	o := origin.Of(u)
	return o
}

// ParseOrigin is [origin.Parse].
func ParseOrigin(rawURL string) (Origin, error) {
	o, err := origin.Parse(rawURL)
	return o, err
}

// MetricsHook is [metrics.Hook].
type MetricsHook = metrics.Hook

// BaseMetricsHook is [metrics.BaseHook].
type BaseMetricsHook = metrics.BaseHook

// CountingHook is [metrics.CountingHook].
type CountingHook = metrics.CountingHook

// State is [breaker.State].
type State = breaker.State

// The circuit breaker's states, [breaker.StateClosed], [breaker.StateOpen] and
// [breaker.StateHalfOpen].
const (
	StateClosed   = breaker.StateClosed
	StateOpen     = breaker.StateOpen
	StateHalfOpen = breaker.StateHalfOpen
)

// ErrCircuitOpen is [breaker.ErrOpen].
var ErrCircuitOpen = breaker.ErrOpen

// WithFailureThreshold is [breaker.WithFailureThreshold].
func WithFailureThreshold(n int) breaker.Option {
	option := breaker.WithFailureThreshold(n)
	return option
}

// WithSuccessThreshold is [breaker.WithSuccessThreshold].
func WithSuccessThreshold(n int) breaker.Option {
	option := breaker.WithSuccessThreshold(n)
	return option
}

// WithOpenTimeout is [breaker.WithOpenTimeout].
func WithOpenTimeout(d time.Duration) breaker.Option {
	option := breaker.WithOpenTimeout(d)
	return option
}

// RetryCause is [retry.Cause].
type RetryCause = retry.Cause

// The causes of a retry, [retry.CauseStatus], [retry.CauseNetwork],
// [retry.CauseTimeout] and [retry.CauseUnknown].
const (
	RetryCauseStatus  = retry.CauseStatus
	RetryCauseNetwork = retry.CauseNetwork
	RetryCauseTimeout = retry.CauseTimeout
	RetryCauseUnknown = retry.CauseUnknown
)

// ErrAttemptTimeout is [retry.ErrAttemptTimeout].
var ErrAttemptTimeout = retry.ErrAttemptTimeout

// WithMaxAttempts is [retry.WithMaxAttempts].
func WithMaxAttempts(n int) retry.Option {
	option := retry.WithMaxAttempts(n)
	return option
}

// WithBackoff is [retry.WithBackoff].
func WithBackoff(initial, maximum time.Duration, multiplier float64) retry.Option {
	option := retry.WithBackoff(initial, maximum, multiplier)
	return option
}

// WithJitter is [retry.WithJitter].
func WithJitter(jitter float64) retry.Option {
	option := retry.WithJitter(jitter)
	return option
}

// WithRetryOn is [retry.WithRetryOn].
func WithRetryOn(codes ...int) retry.Option {
	option := retry.WithRetryOn(codes...)
	return option
}

// ErrLimiterTimeout is [limit.ErrAcquireTimeout].
var ErrLimiterTimeout = limit.ErrAcquireTimeout

// ErrRateLimited is [limit.ErrRateLimited].
var ErrRateLimited = limit.ErrRateLimited

// WithLimiter is [WithConcurrencyLimit].
func WithLimiter(maxConcurrent int, opts ...limit.ConcurrencyOption) Option {
	option := WithConcurrencyLimit(maxConcurrent, opts...)
	return option
}

// ErrDestinationRefused is [transport.ErrDestinationRefused].
var ErrDestinationRefused = transport.ErrDestinationRefused

// WithCacheHook is [cache.WithHook].
func WithCacheHook(hook cache.Hook) cache.Option {
	option := cache.WithHook(hook)
	return option
}

// WithStaleIfError is [cache.WithStaleIfError].
func WithStaleIfError(d time.Duration) cache.Option {
	option := cache.WithStaleIfError(d)
	return option
}

// WithStaleWhileRevalidate is [cache.WithStaleWhileRevalidate].
func WithStaleWhileRevalidate(d time.Duration) cache.Option {
	option := cache.WithStaleWhileRevalidate(d)
	return option
}

// Compressor is [compress.Compressor].
type Compressor = compress.Compressor

// EncodingBrotli is [compress.EncodingBrotli].
const EncodingBrotli = compress.EncodingBrotli

// NewCompressionTransport is [compress.New].
func NewCompressionTransport(base http.RoundTripper, opts ...compress.Option) (*compress.Transport, error) {
	t, err := compress.New(base, opts...)
	return t, err
}

// WithCompressor is [compress.WithCompressor].
func WithCompressor(encoding string, c Compressor) compress.Option {
	option := compress.WithCompressor(encoding, c)
	return option
}

// RefreshingTokenSource is [auth.RefreshingTokenSource].
type RefreshingTokenSource = auth.RefreshingTokenSource

// TokenOption is [auth.TokenOption].
type TokenOption = auth.TokenOption

// ErrAuthRefresh is [auth.ErrRefresh].
var ErrAuthRefresh = auth.ErrRefresh

// ErrTokenSourceClosed is [auth.ErrTokenSourceClosed].
var ErrTokenSourceClosed = auth.ErrTokenSourceClosed

// NewTokenSource is [auth.NewTokenSource].
func NewTokenSource(token string, expiry time.Time, refresh auth.RefreshFunc, opts ...TokenOption) (*RefreshingTokenSource, error) {
	src, err := auth.NewTokenSource(token, expiry, refresh, opts...)
	return src, err
}

// WithOnRefresh is [auth.WithOnRefresh].
func WithOnRefresh(fn func(context.Context, error)) TokenOption {
	option := auth.WithOnRefresh(fn)
	return option
}

// NewBearerTokenProvider is [auth.NewBearer].
func NewBearerTokenProvider(token string) *auth.Bearer {
	provider := auth.NewBearer(token)
	return provider
}
