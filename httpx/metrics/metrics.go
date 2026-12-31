// Package metrics reports a client's events to one [Hook]: every request and
// response, and what the retry, hedging, cache, breaker and limit layers did
// with them.
//
// A client built with httpx.WithMetrics hands its hook to every layer it
// builds, and [New] wraps a transport for a client composed by hand. Embed
// [BaseHook] in an implementation to receive only some events. [CountingHook]
// counts them, [LatencyHook] keeps a window of latencies and [MultiHook] calls
// several hooks. The metrics/prometheus module exports a Hook for Prometheus.
package metrics

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
)

// Transport reports each request and its response or error to a
// Hook.
type Transport struct {
	base http.RoundTripper
	hook Hook
}

// New creates a new metrics transport.
func New(base http.RoundTripper, hook Hook) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("metrics: base transport is nil")
		return nil, err
	}
	if hook == nil {
		hook = BaseHook{}
	}
	metricsTransport := &Transport{
		base: base,
		hook: hook,
	}
	return metricsTransport, nil
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.hook.OnRequest(req)

	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	duration := time.Since(start)

	t.hook.OnResponse(req, resp, duration, err)

	return resp, err
}

// CountingHook is a simple Hook that counts events. Responses counts
// every finished round trip, failed ones included, and Errors those that
// returned a Go error; an HTTP error status is a response, not an error.
// All fields are safe for concurrent use.
type CountingHook struct {
	Requests            atomic.Int64
	Responses           atomic.Int64
	Errors              atomic.Int64
	Attempts            atomic.Int64
	Retries             atomic.Int64
	CacheHits           atomic.Int64
	CacheMisses         atomic.Int64
	CircuitStateChanges atomic.Int64
	LimiterBlocked      atomic.Int64
	RateLimited         atomic.Int64
	RateWaits           atomic.Int64
	Hedges              atomic.Int64
	HedgeWins           atomic.Int64
	// RetryBudgetExhausted and HedgeBudgetExhausted count the retries and
	// the hedges a retry.Budget did not allow.
	RetryBudgetExhausted atomic.Int64
	HedgeBudgetExhausted atomic.Int64
}

// OnRequest counts a request entering the round trip.
func (h *CountingHook) OnRequest(*http.Request) {
	h.Requests.Add(1)
}

// OnResponse counts a finished round trip, and an error if it returned one.
func (h *CountingHook) OnResponse(_ *http.Request, _ *http.Response, _ time.Duration, err error) {
	h.Responses.Add(1)
	if err != nil {
		h.Errors.Add(1)
	}
}

// OnAttempt counts an attempt, the first of each request included.
func (h *CountingHook) OnAttempt(*http.Request, int, *http.Response, time.Duration, error) {
	h.Attempts.Add(1)
}

// OnRetry counts a retry, whatever its cause.
func (h *CountingHook) OnRetry(_ *http.Request, _ int, _ retry.Cause, _ error) {
	h.Retries.Add(1)
}

// OnCacheHit counts a response served from the cache, fresh or stale.
func (h *CountingHook) OnCacheHit(_ *http.Request, _ bool) {
	h.CacheHits.Add(1)
}

// OnCacheMiss counts a request the cache could not answer from storage.
func (h *CountingHook) OnCacheMiss(_ *http.Request) {
	h.CacheMisses.Add(1)
}

// OnCircuitStateChange counts a breaker changing state, for any origin.
func (h *CountingHook) OnCircuitStateChange(_ origin.Origin, _, _ breaker.State) {
	h.CircuitStateChanges.Add(1)
}

// OnLimiterBlocked counts a request that waited for a concurrency slot.
func (h *CountingHook) OnLimiterBlocked(_ *http.Request) {
	h.LimiterBlocked.Add(1)
}

// OnRateLimited counts a request the rate limiter refused.
func (h *CountingHook) OnRateLimited(_ *http.Request) {
	h.RateLimited.Add(1)
}

// OnRateWait counts a request that waited for a rate limiter token.
func (h *CountingHook) OnRateWait(_ *http.Request, _ time.Duration) {
	h.RateWaits.Add(1)
}

// OnHedge counts a hedge sent.
func (h *CountingHook) OnHedge(_ *http.Request, _ int) {
	h.Hedges.Add(1)
}

// OnHedgeWon counts a call a hedge answered before the first attempt.
func (h *CountingHook) OnHedgeWon(_ *http.Request, _ int) {
	h.HedgeWins.Add(1)
}

// OnRetryBudgetExhausted counts a retry the budget did not allow.
func (h *CountingHook) OnRetryBudgetExhausted(*http.Request) {
	h.RetryBudgetExhausted.Add(1)
}

// OnHedgeBudgetExhausted counts a hedge the budget did not allow.
func (h *CountingHook) OnHedgeBudgetExhausted(*http.Request) {
	h.HedgeBudgetExhausted.Add(1)
}

// DefaultLatencyWindow is how many recent latencies a LatencyHook keeps.
const DefaultLatencyWindow = 1024

// LatencyHook records request latencies: running aggregates (count, sum,
// min, max) over every finished round trip since creation or Reset, failed
// ones included, and the most recent window of samples. Memory is bounded by
// the window. The zero value keeps DefaultLatencyWindow samples;
// NewLatencyHook sets another window. All methods are safe for concurrent
// use.
type LatencyHook struct {
	// Only OnResponse records anything; the other events do nothing.
	BaseHook

	mu       sync.Mutex
	window   []time.Duration // ring buffer, len == cap once full
	next     int             // next write position in window
	count    int64
	sum      time.Duration
	min, max time.Duration
}

// NewLatencyHook creates a LatencyHook keeping the last window samples.
func NewLatencyHook(window int) (*LatencyHook, error) {
	if window < 1 {
		err := cfgerr.Invalid("latency hook: window must be >= 1, got %d", window)
		return nil, err
	}
	latencyHook := &LatencyHook{window: make([]time.Duration, 0, window)}
	return latencyHook, nil
}

// OnResponse records the duration of a finished round trip, whether or not
// it returned an error.
func (h *LatencyHook) OnResponse(_ *http.Request, _ *http.Response, duration time.Duration, _ error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count == 0 || duration < h.min {
		h.min = duration
	}
	if duration > h.max {
		h.max = duration
	}
	h.count++
	h.sum += duration
	if h.window == nil {
		h.window = make([]time.Duration, 0, DefaultLatencyWindow)
	}
	if len(h.window) < cap(h.window) {
		h.window = append(h.window, duration)
		return
	}
	h.window[h.next] = duration
	h.next = (h.next + 1) % len(h.window)
}

// Count returns how many latencies were recorded.
func (h *LatencyHook) Count() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

// Sum returns the total of all recorded latencies.
func (h *LatencyHook) Sum() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sum
}

// Avg returns the mean of all recorded latencies.
func (h *LatencyHook) Avg() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count == 0 {
		return 0
	}
	avg := h.sum / time.Duration(h.count)
	return avg
}

// Min returns the smallest recorded latency.
func (h *LatencyHook) Min() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.min
}

// Max returns the largest recorded latency.
func (h *LatencyHook) Max() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.max
}

// Recent returns the samples in the window, oldest first.
func (h *LatencyHook) Recent() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]time.Duration, 0, len(h.window))
	out = append(out, h.window[h.next:]...)
	out = append(out, h.window[:h.next]...)
	return out
}

// Reset clears the aggregates and the window.
func (h *LatencyHook) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.window = h.window[:0]
	h.next, h.count, h.sum, h.min, h.max = 0, 0, 0, 0, 0
}

// MultiHook fans every event out to several MetricsHooks, in the order they
// were given.
type MultiHook struct {
	hooks []Hook
}

// NewMultiHook combines hooks; nil hooks are skipped.
func NewMultiHook(hooks ...Hook) *MultiHook {
	m := &MultiHook{}
	for _, h := range hooks {
		if h != nil {
			m.hooks = append(m.hooks, h)
		}
	}
	return m
}

// OnRequest forwards to every hook, in order.
func (h *MultiHook) OnRequest(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnRequest(req)
	}
}

// OnResponse forwards to every hook, in order.
func (h *MultiHook) OnResponse(req *http.Request, resp *http.Response, duration time.Duration, err error) {
	for _, hook := range h.hooks {
		hook.OnResponse(req, resp, duration, err)
	}
}

// OnAttempt forwards to every hook, in order.
func (h *MultiHook) OnAttempt(req *http.Request, attempt int, resp *http.Response, duration time.Duration, err error) {
	for _, hook := range h.hooks {
		hook.OnAttempt(req, attempt, resp, duration, err)
	}
}

// OnRetry forwards to every hook, in order.
func (h *MultiHook) OnRetry(req *http.Request, attempt int, cause retry.Cause, err error) {
	for _, hook := range h.hooks {
		hook.OnRetry(req, attempt, cause, err)
	}
}

// OnCacheHit forwards to every hook, in order.
func (h *MultiHook) OnCacheHit(req *http.Request, fresh bool) {
	for _, hook := range h.hooks {
		hook.OnCacheHit(req, fresh)
	}
}

// OnCacheMiss forwards to every hook, in order.
func (h *MultiHook) OnCacheMiss(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnCacheMiss(req)
	}
}

// OnCircuitStateChange forwards to every hook, in order.
func (h *MultiHook) OnCircuitStateChange(o origin.Origin, from, to breaker.State) {
	for _, hook := range h.hooks {
		hook.OnCircuitStateChange(o, from, to)
	}
}

// OnLimiterBlocked forwards to every hook, in order.
func (h *MultiHook) OnLimiterBlocked(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnLimiterBlocked(req)
	}
}

// OnRateLimited forwards to every hook, in order.
func (h *MultiHook) OnRateLimited(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnRateLimited(req)
	}
}

// OnRateWait forwards to every hook, in order.
func (h *MultiHook) OnRateWait(req *http.Request, wait time.Duration) {
	for _, hook := range h.hooks {
		hook.OnRateWait(req, wait)
	}
}

// OnHedge forwards to every hook, in order.
func (h *MultiHook) OnHedge(req *http.Request, attempt int) {
	for _, hook := range h.hooks {
		hook.OnHedge(req, attempt)
	}
}

// OnHedgeWon forwards to every hook, in order.
func (h *MultiHook) OnHedgeWon(req *http.Request, attempt int) {
	for _, hook := range h.hooks {
		hook.OnHedgeWon(req, attempt)
	}
}

// OnRetryBudgetExhausted forwards to every hook, in order.
func (h *MultiHook) OnRetryBudgetExhausted(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnRetryBudgetExhausted(req)
	}
}

// OnHedgeBudgetExhausted forwards to every hook, in order.
func (h *MultiHook) OnHedgeBudgetExhausted(req *http.Request) {
	for _, hook := range h.hooks {
		hook.OnHedgeBudgetExhausted(req)
	}
}

// CountingHook and MultiHook embed no BaseHook, so a method added to
// Hook fails to compile here until one counts it and the other
// forwards it.
var (
	_ Hook = (*CountingHook)(nil)
	_ Hook = (*LatencyHook)(nil)
	_ Hook = (*MultiHook)(nil)
)

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }
