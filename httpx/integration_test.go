//go:build integration

package httpx_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

type testResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// testLoggingHook implements logging.Hook for integration testing.
type testLoggingHook struct {
	mu        sync.Mutex
	requests  int
	responses int
}

func (h *testLoggingHook) LogRequest(_ *http.Request) {
	h.mu.Lock()
	h.requests++
	h.mu.Unlock()
}

func (h *testLoggingHook) LogResponse(_ *http.Request, _ *http.Response, _ time.Duration, _ error) {
	h.mu.Lock()
	h.responses++
	h.mu.Unlock()
}

func (h *testLoggingHook) count() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.requests, h.responses
}

// TestProductionStack exercises the full transport stack against a realistic server.
// All transports are configured using the With* options pattern.
func TestProductionStack(t *testing.T) {
	var (
		requestCount   atomic.Int32
		maxConcurrent  atomic.Int32
		curConcurrent  atomic.Int32
		mu             sync.Mutex
		requestHeaders []http.Header
		fail503        atomic.Bool
		failAll500     atomic.Bool
	)

	fail503.Store(true)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Track concurrency
		cur := curConcurrent.Add(1)
		defer curConcurrent.Add(-1)
		for {
			mx := maxConcurrent.Load()
			if cur > mx {
				if maxConcurrent.CompareAndSwap(mx, cur) {
					break
				}
			} else {
				break
			}
		}

		count := requestCount.Add(1)

		mu.Lock()
		requestHeaders = append(requestHeaders, r.Header.Clone())
		mu.Unlock()

		if failAll500.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		if fail503.Load() && count == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		ifNoneMatch := r.Header.Get("If-None-Match")
		if ifNoneMatch == `"resp-etag-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=1")
		w.Header().Set("ETag", `"resp-etag-1"`)
		w.Header().Set("Last-Modified", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		json.NewEncoder(w).Encode(testResponse{
			Status:  "ok",
			Message: fmt.Sprintf("response-%d", count),
		})
	}))
	defer server.Close()

	metricsHook := &metrics.CountingHook{}
	loggingHook := &testLoggingHook{}

	// Build client using ALL transports with their With* option variants.
	client := httpxtest.Must(httpx.NewClient(
		// Base transport with connection tuning
		httpx.WithBaseTransport(
			transport.WithMaxIdleConns(100),
			transport.WithMaxIdleConnsPerHost(10),
			transport.WithIdleConnTimeout(90*time.Second),
		),
		// Compression
		httpx.WithCompression(),
		// Cache with stale extensions
		httpx.WithCache(nil,
			cache.WithStaleIfError(time.Minute),
			cache.WithStaleWhileRevalidate(10*time.Second),
			cache.WithHook(metricsHook),
		),
		// Retry with backoff, jitter, and specific status codes
		httpx.WithRetry(
			retry.WithMaxAttempts(3),
			retry.WithBackoff(1*time.Millisecond, 100*time.Millisecond, 2.0),
			retry.WithJitter(0.1),
			retry.WithRetryOn(502, 503, 504, 429),
			retry.WithHook(metricsHook),
		),
		// Concurrency limiter with timeout
		httpx.WithConcurrencyLimit(3,
			limit.WithAcquireTimeout(5*time.Second),
		),
		// Rate limiter (high limit so test isn't throttled, but exercises the transport)
		httpx.WithRateLimit(1000, 100, limit.WithWait()),
		// Circuit breaker with full options
		httpx.WithCircuitBreaker(
			breaker.WithFailureThreshold(5),
			breaker.WithSuccessThreshold(2),
			breaker.WithOpenTimeout(time.Hour),
		),
		// Authentication
		httpx.WithAuth(server.URL, auth.NewBearer("test-token")),
		// Metrics
		httpx.WithMetrics(metricsHook),
		// Logging with an extra redacted header
		httpx.WithLogging(loggingHook,
			logging.WithSensitiveHeaders("X-Tenant-Secret"),
		),
		// Timeout
		httpx.WithTimeout(30*time.Second),
	))

	// --- Phase 1: Auth + Compression + Codec ---
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("phase 1: request failed: %v", err)
	}

	var result testResponse
	err = json.NewDecoder(resp.Body).Decode(&result)
	if err != nil {
		t.Fatalf("phase 1: decode failed: %v", err)
	}
	resp.Body.Close()

	if result.Status != "ok" {
		t.Errorf("phase 1: expected status 'ok', got '%s'", result.Status)
	}

	mu.Lock()
	if len(requestHeaders) == 0 {
		t.Fatal("phase 1: no requests recorded")
	}
	firstAuth := requestHeaders[0].Get("Authorization")
	firstAcceptEncoding := requestHeaders[0].Get("Accept-Encoding")
	mu.Unlock()

	if firstAuth != "Bearer test-token" {
		t.Errorf("phase 1: expected 'Bearer test-token', got '%s'", firstAuth)
	}
	if firstAcceptEncoding == "" {
		t.Error("phase 1: expected Accept-Encoding header")
	}

	// --- Phase 2: Retry verification ---
	count := requestCount.Load()
	if count != 2 {
		t.Errorf("phase 2: expected 2 backend requests (503 + retry), got %d", requestCount.Load())
	}
	retries := metricsHook.Retries.Load()
	if retries != 1 {
		t.Errorf("phase 2: expected 1 retry recorded, got %d", metricsHook.Retries.Load())
	}

	// --- Phase 3: Cache hit ---
	fail503.Store(false)
	resp2, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("phase 3: request failed: %v", err)
	}
	resp2.Body.Close()

	count = requestCount.Load()
	if count != 2 {
		t.Errorf("phase 3: expected 2 total backend requests (cache hit), got %d", requestCount.Load())
	}
	cacheStatus := resp2.Header.Get("Cache-Status")
	if !strings.HasPrefix(cacheStatus, "httpx; hit") {
		t.Errorf("phase 3: expected a cache hit, Cache-Status=%q", resp2.Header.Get("Cache-Status"))
	}

	// --- Phase 4: revalidation (ETag) ---
	// A request's no-cache has the cache validate what it stored, as its
	// expiry would; expiry itself is the unit tests'.
	req4, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	req4.Header.Set("Cache-Control", "no-cache")
	resp3, err := client.Do(req4)
	if err != nil {
		t.Fatalf("phase 4: request failed: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()

	if len(body3) == 0 {
		t.Error("phase 4: expected non-empty body after revalidation")
	}
	mu.Lock()
	validator := requestHeaders[len(requestHeaders)-1].Get("If-None-Match")
	mu.Unlock()
	if validator != `"resp-etag-1"` {
		t.Errorf("phase 4: revalidation sent If-None-Match %q, want the stored ETag", validator)
	}

	// --- Phase 5: Circuit breaker ---
	failAll500.Store(true)
	prevCount := requestCount.Load()

	var circuitOpened bool
	for range 20 {
		resp, err := client.Get(server.URL + "/circuit-test")
		if errors.Is(err, breaker.ErrOpen) {
			circuitOpened = true
			break
		}
		if resp != nil {
			resp.Body.Close()
		}
	}

	if !circuitOpened {
		t.Error("phase 5: expected circuit breaker to open after failures")
	}

	circuitHits := requestCount.Load() - prevCount
	if circuitHits < 5 {
		t.Errorf("phase 5: expected at least 5 backend hits before circuit open, got %d", circuitHits)
	}

	failAll500.Store(false)

	// --- Phase 6: Concurrency limiter ---
	maxConcurrent.Store(0)
	curConcurrent.Store(0)

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			resp, err := client.Get(fmt.Sprintf("%s/concurrent/%d", server.URL, n))
			if err != nil {
				return
			}
			resp.Body.Close()
		}(i)
	}
	wg.Wait()

	n := maxConcurrent.Load()
	if n > 3 {
		t.Errorf("phase 6: expected max concurrent <= 3, got %d", maxConcurrent.Load())
	}

	// --- Phase 7: Metrics + Logging ---
	requests := metricsHook.Requests.Load()
	if requests == 0 {
		t.Error("phase 7: expected metrics hook to record requests")
	}
	responses := metricsHook.Responses.Load()
	if responses == 0 {
		t.Error("phase 7: expected metrics hook to record responses")
	}
	cacheHits := metricsHook.CacheHits.Load()
	if cacheHits == 0 {
		t.Error("phase 7: expected at least one cache hit recorded")
	}

	logReqs, logResps := loggingHook.count()
	if logReqs == 0 {
		t.Error("phase 7: expected logging hook to record requests")
	}
	if logResps == 0 {
		t.Error("phase 7: expected logging hook to record responses")
	}
}

// TestCircuitBreakerIgnoresLocalThrottling verifies that rate limiting and
// concurrency limiting errors do NOT trip the circuit breaker. This was a
// bug where limit.ErrRateLimited and limit.ErrAcquireTimeout counted as circuit failures.
func TestCircuitBreakerIgnoresLocalThrottling(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	// Rate limit: 1 request per second, burst of 1.
	// Circuit breaker: opens after 3 failures.
	client := httpxtest.Must(httpx.NewClient(
		httpx.WithRateLimit(1, 1),
		httpx.WithCircuitBreaker(
			breaker.WithFailureThreshold(3),
			breaker.WithOpenTimeout(time.Hour),
		),
	))

	// First request succeeds (within burst).
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("first request failed: %v", err)
	}
	resp.Body.Close()

	// Rapid-fire requests should get limit.ErrRateLimited, NOT breaker.ErrOpen.
	rateLimited := 0
	circuitOpened := false
	for range 10 {
		resp, err := client.Get(server.URL)
		if resp != nil {
			resp.Body.Close()
		}
		if errors.Is(err, limit.ErrRateLimited) {
			rateLimited++
		}
		if errors.Is(err, breaker.ErrOpen) {
			circuitOpened = true
		}
	}

	if rateLimited == 0 {
		t.Error("expected at least one ErrRateLimited")
	}
	if circuitOpened {
		t.Error("circuit breaker should NOT have opened from rate limiting")
	}
}

// TestRetryWithCircuitBreaker verifies that retry stops immediately when
// the circuit breaker opens mid-retry, and does not keep retrying.
func TestRetryWithCircuitBreaker(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	// Circuit opens after 2 failures. Retry allows up to 5 attempts.
	// With circuit inside retry, each attempt hits the circuit.
	// After 2 attempts fail, circuit opens, and remaining retries get
	// breaker.ErrOpen which is not retryable → stops.
	client := httpxtest.Must(httpx.NewClient(
		httpx.WithRetry(
			retry.WithMaxAttempts(5),
			retry.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 1.0),
		),
		httpx.WithCircuitBreaker(
			breaker.WithFailureThreshold(2),
			breaker.WithOpenTimeout(time.Hour),
		),
	))

	resp, err := client.Get(server.URL)
	if resp != nil {
		resp.Body.Close()
	}

	// Should have stopped after circuit opened (2 real requests + remaining
	// retries short-circuited). The final error should be breaker.ErrOpen.
	if !errors.Is(err, breaker.ErrOpen) {
		t.Errorf("expected breaker.ErrOpen, got %v", err)
	}

	// Only 2 real requests should have reached the server.
	n := requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 backend requests (circuit opened after 2), got %d", requestCount.Load())
	}
}

// TestConstructorsComposeInTheCallersOrder builds an order NewClient does not
// have, with the cache inside the breaker and retry, and hands the stack to
// NewClient.
func TestConstructorsComposeInTheCallersOrder(t *testing.T) {
	var requestCount atomic.Int32
	var fail503 atomic.Bool
	fail503.Store(true)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requestCount.Add(1)
		if fail503.Load() && n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	base := httpxtest.Must(transport.New())
	defer base.CloseIdleConnections()
	compressed := httpxtest.Must(compress.New(base))
	caching := httpxtest.Must(cache.New(compressed, nil))
	defer func() { httpxtest.Must(0, caching.Close()) }()
	circuit := httpxtest.Must(breaker.New(caching, breaker.WithFailureThreshold(5)))
	retrying := httpxtest.Must(retry.New(circuit,
		retry.WithMaxAttempts(3),
		retry.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 1.0),
	))
	authed := httpxtest.Must(auth.New(retrying,
		auth.Binding{URL: server.URL, Provider: auth.NewBearer("stack-token")},
	))
	client := httpxtest.Must(httpx.NewClient(httpx.WithTransport(authed), httpx.WithTimeout(30*time.Second)))

	// First request: 503 → retry → 200.
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	n := requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 backend requests (503 + retry), got %d", requestCount.Load())
	}

	// Second request: cache hit.
	resp2, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("cached request failed: %v", err)
	}
	resp2.Body.Close()
	cacheStatus := resp2.Header.Get("Cache-Status")
	if !strings.HasPrefix(cacheStatus, "httpx; hit") {
		t.Error("expected a cache hit from the stack")
	}
	n = requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 total requests (cache hit), got %d", requestCount.Load())
	}
}

// TestHedgingIntegration verifies that the client hedges a primary that does
// not answer, returns the hedge's response and cancels the primary.
func TestHedgingIntegration(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requestCount.Add(1)
		if n == 1 {
			<-r.Context().Done() // the primary answers only by being cancelled
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "response-%d", n)
	}))
	defer server.Close()

	client := httpxtest.Must(httpx.NewClient(
		httpx.WithHedging(time.Millisecond),
	))

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("hedged request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if string(body) != "response-2" {
		t.Errorf("body = %q, want the hedge's response-2", body)
	}
	n := requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 requests (primary + hedge), got %d", requestCount.Load())
	}
}

// TestConcurrentCacheReads verifies thread-safety of cache under concurrent access.
func TestConcurrentCacheReads(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	client := httpxtest.Must(httpx.NewClient(
		httpx.WithCache(nil),
	))

	// Warm cache.
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("warmup failed: %v", err)
	}
	resp.Body.Close()

	initial := requestCount.Load()

	// Fire concurrent requests — all should hit cache.
	var wg sync.WaitGroup
	errCh := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			resp, err := client.Get(server.URL)
			if err != nil {
				errCh <- err
				return
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if len(body) == 0 {
				errCh <- fmt.Errorf("empty body from cache")
			}
		})
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent cache read error: %v", err)
	}

	// No additional backend requests should have been made.
	n := requestCount.Load()
	if n != initial {
		t.Errorf("expected %d backend requests (all cache hits), got %d", initial, requestCount.Load())
	}
}

// TestCacheWithRetry verifies that failed responses (which trigger retries)
// are not cached, and the successful response after retry IS cached.
func TestCacheWithRetry(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requestCount.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	client := httpxtest.Must(httpx.NewClient(
		httpx.WithCache(nil),
		httpx.WithRetry(
			retry.WithMaxAttempts(3),
			retry.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 1.0),
		),
	))

	// First request: 503 → retry → 200 (cached).
	resp1, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("first request failed: %v", err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Errorf("expected 200 after retry, got %d", resp1.StatusCode)
	}

	// Second request: should hit cache (no additional backend request).
	resp2, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("cached request failed: %v", err)
	}
	resp2.Body.Close()

	cacheStatus := resp2.Header.Get("Cache-Status")
	if !strings.HasPrefix(cacheStatus, "httpx; hit") {
		t.Error("expected cache hit after retry success")
	}
	n := requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 backend requests total (503 + success + cache hit), got %d", requestCount.Load())
	}
}

// TestLimiterWithTimeout verifies that the concurrency limiter returns
// limit.ErrAcquireTimeout when all slots are occupied and the timeout expires.
func TestLimiterWithTimeout(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release // hold the slot until the second request has timed out
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	defer close(release)

	client := httpxtest.Must(httpx.NewClient(
		httpx.WithConcurrencyLimit(1,
			limit.WithAcquireTimeout(20*time.Millisecond),
		),
	))

	// First request: occupies the only slot.
	go func() {
		resp, _ := client.Get(server.URL)
		if resp != nil {
			resp.Body.Close()
		}
	}()

	// Wait for first request to start.
	<-started

	// Second request: should timeout waiting for a slot.
	_, err := client.Get(server.URL)
	if !errors.Is(err, limit.ErrAcquireTimeout) {
		t.Errorf("expected limit.ErrAcquireTimeout, got %v", err)
	}
}
