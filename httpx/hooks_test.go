//go:build unit

package httpx

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// flakyThenCacheable answers 503 to its first request and a cacheable 200
// afterwards.
func flakyThenCacheable() http.RoundTripper {
	var n atomic.Int32
	thenCacheable := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}
		count := n.Add(1)
		if count == 1 {
			response := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: h, Body: http.NoBody, Request: r}
			return response, nil
		}
		h.Set("Cache-Control", "max-age=60")
		response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("ok")), Request: r}
		return response, nil
	})
	return thenCacheable
}

func getTwice(t *testing.T, c *http.Client) {
	t.Helper()
	for range 2 {
		resp, err := c.Get("https://api.example.com/items")
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func TestClientMetricsHookSeesRetriesAndCacheEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hook := &CountingHook{}
		c := must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithCache(nil),
			WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 1)),
			WithMetrics(hook),
		))
		getTwice(t, c)
		// The cache wraps retry: the first call misses once and is retried
		// below the cache; the second is a hit.
		unexpected := hook.Retries.Load() != 1 || hook.CacheMisses.Load() != 1 || hook.CacheHits.Load() != 1
		if unexpected {
			t.Fatalf("retries=%d misses=%d hits=%d, want 1/1/1",
				hook.Retries.Load(), hook.CacheMisses.Load(), hook.CacheHits.Load())
		}
		unexpected = hook.Requests.Load() != 2 || hook.Responses.Load() != 2
		if unexpected {
			t.Fatalf("requests=%d responses=%d, want one per call", hook.Requests.Load(), hook.Responses.Load())
		}
	})
}

func TestExplicitLayerHooksOverrideTheClientHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientHook, retryHook, cacheHook := &CountingHook{}, &CountingHook{}, &CountingHook{}
		c := must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithCache(nil, WithCacheHook(cacheHook)),
			WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 1), WithRetryHook(retryHook)),
			WithMetrics(clientHook),
		))
		getTwice(t, c)
		unexpected := clientHook.Retries.Load() != 0 || clientHook.CacheHits.Load() != 0 || clientHook.CacheMisses.Load() != 0
		if unexpected {
			t.Fatal("an explicit layer hook replaces the client hook for that layer")
		}
		unexpected = retryHook.Retries.Load() != 1 || cacheHook.CacheHits.Load() != 1
		if unexpected {
			t.Fatalf("layer hooks: retries=%d hits=%d", retryHook.Retries.Load(), cacheHook.CacheHits.Load())
		}
	})
}

// alwaysFailing answers 500 to every request.
func alwaysFailing() http.RoundTripper {
	failing := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})
	return failing
}

// getAndClose sends one GET and closes what comes back. A refused request is
// the event these tests count, so its error is not a failure.
func getAndClose(t *testing.T, c *http.Client) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	closeErr := resp.Body.Close()
	if closeErr != nil {
		t.Error(closeErr)
	}
}

// The hook given to WithMetrics receives the breaker's, the rate limiter's,
// the limiter's and the hedging layer's events, each once per occurrence.
func TestClientMetricsHookSeesEveryLayer(t *testing.T) {
	t.Run("breaker and rate limit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hook := &CountingHook{}
			c := must(NewClient(
				WithTransport(alwaysFailing()),
				WithCircuitBreaker(WithFailureThreshold(1)),
				WithRateLimit(1, 1),
				WithMetrics(hook),
			))
			// The first request fails and opens the breaker. The second
			// finds the bucket empty, outside the breaker.
			getAndClose(t, c)
			getAndClose(t, c)
			changes, refused := hook.CircuitStateChanges.Load(), hook.RateLimited.Load()
			if changes != 1 || refused != 1 {
				t.Fatalf("state changes=%d rate limited=%d, want 1 and 1", changes, refused)
			}
		})
	})
	t.Run("limiter and hedging", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hook := &CountingHook{}
			c := must(NewClient(
				WithTransport(&slowUpstream{latency: 200 * time.Millisecond}),
				WithLimiter(1),
				WithHedging(50*time.Millisecond),
				WithMetrics(hook),
			))
			// The hedge is sent at 50ms and waits for the one slot, which
			// the first attempt holds until it answers.
			getAndClose(t, c)
			hedges, blocked, wins := hook.Hedges.Load(), hook.LimiterBlocked.Load(), hook.HedgeWins.Load()
			if hedges != 1 || blocked != 1 || wins != 0 {
				t.Fatalf("hedges=%d blocked=%d hedge wins=%d, want 1, 1 and 0", hedges, blocked, wins)
			}
		})
	})
	t.Run("a layer's own hook replaces it there", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			clientHook, breakerHook, rateHook := &CountingHook{}, &CountingHook{}, &CountingHook{}
			c := must(NewClient(
				WithTransport(alwaysFailing()),
				WithCircuitBreaker(WithFailureThreshold(1), WithCircuitHook(breakerHook)),
				WithRateLimit(1, 1, WithRateLimitHook(rateHook)),
				WithMetrics(clientHook),
			))
			getAndClose(t, c)
			getAndClose(t, c)
			unexpected := clientHook.CircuitStateChanges.Load() != 0 || clientHook.RateLimited.Load() != 0
			if unexpected {
				t.Fatal("the client hook still received a layer's events")
			}
			changes, refused := breakerHook.CircuitStateChanges.Load(), rateHook.RateLimited.Load()
			if changes != 1 || refused != 1 {
				t.Fatalf("layer hooks: state changes=%d rate limited=%d, want 1 and 1", changes, refused)
			}
		})
	})
}

// causeHook records retry causes.
type causeHook struct {
	CountingHook
	mu     sync.Mutex
	causes []RetryCause
}

func (h *causeHook) OnRetry(req *http.Request, attempt int, cause RetryCause, err error) {
	h.CountingHook.OnRetry(req, attempt, cause, err)
	h.mu.Lock()
	h.causes = append(h.causes, cause)
	h.mu.Unlock()
}

func (h *causeHook) recorded() []RetryCause {
	h.mu.Lock()
	defer h.mu.Unlock()
	causes := slices.Clone(h.causes)
	return causes
}

func TestMultiHookForwardsRetryCauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		causes, plain := &causeHook{}, &CountingHook{}
		c := must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 1)),
			WithMetrics(NewMultiHook(causes, nil, plain)),
		))
		getTwice(t, c)
		got := causes.recorded()
		if !slices.Equal(got, []RetryCause{RetryCauseStatus}) {
			t.Fatalf("causes = %v, want [status]", got)
		}
		unexpected := causes.Retries.Load() != 1 || plain.Retries.Load() != 1
		if unexpected {
			t.Fatal("every hook receives OnRetry")
		}
	})
}

func TestLatencyHookKeepsABoundedWindow(t *testing.T) {
	h := must(NewLatencyHook(2))
	for _, ms := range []int{300, 100, 200} {
		h.OnResponse(nil, nil, time.Duration(ms)*time.Millisecond, nil)
	}
	got := h.Recent()
	if !slices.Equal(got, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}) {
		t.Fatalf("Recent = %v, want the last two, oldest first", got)
	}
	unexpected := h.Count() != 3 || h.Sum() != 600*time.Millisecond || h.Avg() != 200*time.Millisecond
	if unexpected {
		t.Fatalf("aggregates cover every sample: count=%d sum=%s avg=%s", h.Count(), h.Sum(), h.Avg())
	}
	unexpected = h.Min() != 100*time.Millisecond || h.Max() != 300*time.Millisecond
	if unexpected {
		t.Fatalf("min=%s max=%s", h.Min(), h.Max())
	}
	h.Reset()
	unexpected = h.Count() != 0 || len(h.Recent()) != 0 || h.Max() != 0
	if unexpected {
		t.Fatal("Reset clears aggregates and window")
	}
}
