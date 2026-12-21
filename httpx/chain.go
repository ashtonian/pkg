package httpx

import (
	"fmt"
	"net/http"
	"time"
)

// TransportFunc wraps a transport, returning an error when its configuration
// is invalid. This is the building block for the Chain API.
type TransportFunc func(http.RoundTripper) (http.RoundTripper, error)

// Chain composes RoundTripper decorators around a base transport.
// Build returns an http.RoundTripper for use with an ordinary http.Client.
//
// Example:
//
//	transport, err := httpx.NewChain(
//	    httpx.WithCompressionT(),
//	    httpx.WithCircuitBreakerT(),
//	    httpx.WithRetryT(httpx.WithMaxAttempts(3)),
//	).Build(nil)
type Chain []TransportFunc

// NewChain creates a new transport chain.
// Transports are applied in order: first added is innermost (closest to base).
// Order is semantics, not style: a layer sees what the layers outside it
// send and counts what the layers inside it return. A circuit breaker inside
// retry counts every attempt, outside it only logical outcomes; a limiter or
// rate limit inside retry and hedging budgets every network attempt, outside
// them one logical call; a cache outside the breaker and the budgets serves
// hits without them, inside them not at all while the breaker is open; and a
// cache outside the auth layer would partition before the credential is set.
// NewClient's order (compression, circuit breaker, limiter, rate limit, retry,
// hedging, cache, token auth, auth, metrics, logging) is the one to start
// from.
func NewChain(funcs ...TransportFunc) Chain {
	chain := Chain(funcs)
	return chain
}

// Append adds transport functions to the chain.
// Returns a new chain without modifying the original.
func (c Chain) Append(funcs ...TransportFunc) Chain {
	newChain := make(Chain, len(c)+len(funcs))
	copy(newChain, c)
	copy(newChain[len(c):], funcs)
	return newChain
}

// Prepend adds transport functions to the beginning of the chain.
// Returns a new chain without modifying the original.
func (c Chain) Prepend(funcs ...TransportFunc) Chain {
	newChain := make(Chain, len(c)+len(funcs))
	copy(newChain, funcs)
	copy(newChain[len(funcs):], c)
	return newChain
}

// Build applies all transport functions to the base transport.
// If base is nil, a default [NewBaseTransport] is used. A layer that returns
// no transport, nil or an interface holding a nil value, fails the build
// with ErrInvalidConfig naming its index: an http.Client would otherwise
// send through http.DefaultTransport and bypass the layers below it. To stop
// the background work of the caches WithCacheT layers construct, use
// [Chain.BuildWithLifecycle].
func (c Chain) Build(base http.RoundTripper) (http.RoundTripper, error) {
	roundTripper, err := c.build(base, nil)
	return roundTripper, err
}

// build applies the chain, registering what it constructs with life when
// life is not nil.
func (c Chain) build(base http.RoundTripper, life *Lifecycle) (_ http.RoundTripper, err error) {
	owner := &buildOwner{}
	defer owner.stopOnError(&err)
	if base == nil {
		b, err := NewBaseTransport()
		if err != nil {
			return nil, err
		}
		base = b
		owner.ownBase(b)
	}

	// Apply in order: first is innermost
	for i, fn := range c {
		if fn == nil {
			invalidConfigErr := invalidConfig("chain: layer %d is nil", i)
			return nil, invalidConfigErr
		}
		next, err := fn(base)
		if err != nil {
			err = fmt.Errorf("httpx: chain layer %d: %w", i, err)
			return nil, err
		}
		if isNil(next) {
			err = invalidConfig("chain: layer %d returned no transport", i)
			return nil, err
		}
		owner.adopt(next, base)
		base = next
	}

	finishErr := owner.finish(life)
	if finishErr != nil {
		return nil, finishErr
	}
	return base, nil
}

// Client creates an http.Client with the transport chain.
// If base is nil, a default [NewBaseTransport] is used. A negative timeout is
// rejected; zero disables the client timeout.
func (c Chain) Client(base http.RoundTripper, timeout time.Duration) (*http.Client, error) {
	client, err := c.client(base, timeout, nil)
	return client, err
}

func (c Chain) client(base http.RoundTripper, timeout time.Duration, life *Lifecycle) (*http.Client, error) {
	if timeout < 0 {
		err := invalidConfig("chain: client timeout must be >= 0, got %s", timeout)
		return nil, err
	}
	transport, err := c.build(base, life)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		CheckRedirect: CheckQueryRedirect,
		Transport:     transport,
		Timeout:       timeout,
	}
	return client, nil
}

// Transport function builders for use with Chain.

// WithCompressionT returns a TransportFunc that adds compression.
func WithCompressionT(opts ...CompressionOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewCompressionTransport(base, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithCacheT returns a TransportFunc that adds caching. The chain build that
// receives the cache owns it; see [Chain.BuildWithLifecycle].
func WithCacheT(store CacheStore, opts ...CacheOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := newLayerCache(base, store, opts...)
		return transportFunc, err
	}
	return transportFunc
}

// WithRetryT returns a TransportFunc that adds retry with backoff.
func WithRetryT(opts ...RetryOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewRetryTransport(base, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithMetricsT returns a TransportFunc that adds metrics.
func WithMetricsT(hook MetricsHook) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewMetricsTransport(base, hook))
		return transportFunc, err
	}
	return transportFunc
}

// WithLoggingT returns a TransportFunc that adds logging.
func WithLoggingT(hook LoggingHook, opts ...LoggingOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewLoggingTransport(base, hook, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithLimiterT returns a TransportFunc that adds concurrency limiting.
func WithLimiterT(maxConcurrent int, opts ...LimiterOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewLimiterTransport(base, maxConcurrent, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithRateLimitT returns a TransportFunc that adds rate limiting.
func WithRateLimitT(rps float64, burst int, opts ...RateLimitOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewRateLimitTransport(base, rps, burst, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithCircuitBreakerT returns a TransportFunc that adds circuit breaker.
func WithCircuitBreakerT(opts ...CircuitOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewCircuitTransport(base, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithHedgingT returns a TransportFunc that adds request hedging.
func WithHedgingT(delay time.Duration, opts ...HedgingOption) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewHedgingTransport(base, delay, opts...))
		return transportFunc, err
	}
	return transportFunc
}

// WithAuthT returns a TransportFunc that binds provider to the origin of
// originURL (see WithAuth).
func WithAuthT(originURL string, provider AuthProvider) TransportFunc {
	transportFunc := func(base http.RoundTripper) (http.RoundTripper, error) {
		transportFunc, err := asRoundTripper(NewAuthTransport(base, AuthBinding{URL: originURL, Provider: provider}))
		return transportFunc, err
	}
	return transportFunc
}

// Preset chains for common use cases.

// DefaultChain returns compression, a circuit breaker and retry, in the
// NewClient order: the breaker is inside retry, so it counts every attempt.
func DefaultChain() Chain {
	defaultChain := NewChain(
		WithCompressionT(),
		WithCircuitBreakerT(),
		WithRetryT(WithMaxAttempts(3)),
	)
	return defaultChain
}

// ResilientChain returns a chain optimized for reliability, in NewClient's
// order: every attempt passes the breaker and holds a limiter slot, and the
// cache answers — stale if need be — even while the breaker is open.
func ResilientChain() Chain {
	resilientChain := NewChain(
		WithCompressionT(),
		WithCircuitBreakerT(
			WithFailureThreshold(3),
			WithOpenTimeout(time.Minute),
		),
		WithLimiterT(50),
		WithRetryT(
			WithMaxAttempts(5),
			WithBackoff(100*time.Millisecond, 30*time.Second, 2.0),
		),
		WithCacheT(nil, WithStaleIfError(10*time.Minute)),
	)
	return resilientChain
}

// APIClientChain returns a chain for REST API clients: retry inside the cache,
// so a hit is never retried and a miss is.
func APIClientChain() Chain {
	apiClientChain := NewChain(
		WithCompressionT(),
		WithRetryT(WithMaxAttempts(3)),
		WithCacheT(nil),
	)
	return apiClientChain
}
