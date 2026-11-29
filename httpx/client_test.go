//go:build integration

package httpx

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewClient(t *testing.T) {
	client := must(NewClient())

	if client == nil {
		t.Fatal("expected non-nil client")
	}
	if client.Transport == nil {
		t.Fatal("expected non-nil transport")
	}
}

func TestNewClient_WithBaseTransport(t *testing.T) {
	client := must(NewClient(
		WithBaseTransport(
			WithMaxIdleConns(50),
			WithDisableHTTP2(),
		),
	))

	// Get base transport from stack
	stack := TransportStack(client)
	if len(stack) == 0 {
		t.Fatal("expected transport stack")
	}

	base, ok := stack[len(stack)-1].(*http.Transport)
	if !ok {
		t.Fatal("expected *http.Transport at bottom of stack")
	}

	if base.MaxIdleConns != 50 {
		t.Errorf("expected MaxIdleConns 50, got %d", base.MaxIdleConns)
	}
}

func TestNewClient_WithCompression(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acceptEncoding := r.Header.Get("Accept-Encoding")
		if acceptEncoding == "" {
			t.Error("expected Accept-Encoding header")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := must(NewClient(WithCompression()))

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()
}

func TestNewClient_WithRetry(t *testing.T) {
	requestCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if requestCount < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := must(NewClient(
		WithRetry(
			WithMaxAttempts(5),
			WithBackoff(1*time.Millisecond, 10*time.Millisecond, 2.0),
		),
	))

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()

	if requestCount != 3 {
		t.Errorf("expected 3 requests, got %d", requestCount)
	}
}

func TestNewClient_WithCache(t *testing.T) {
	requestCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Cache-Control", "max-age=3600")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := must(NewClient(WithCache(nil)))

	// First request
	resp1, _ := client.Get(server.URL)
	resp1.Body.Close()

	// Second request - should hit cache
	resp2, _ := client.Get(server.URL)
	resp2.Body.Close()

	if requestCount != 1 {
		t.Errorf("expected 1 request (cache hit), got %d", requestCount)
	}
}

func TestNewClient_WithMetrics(t *testing.T) {
	hook := &CountingHook{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := must(NewClient(WithMetrics(hook)))

	resp, _ := client.Get(server.URL)
	resp.Body.Close()

	requests := hook.Requests.Load()
	if requests != 1 {
		t.Errorf("expected 1 request tracked, got %d", hook.Requests.Load())
	}
}

func TestNewClient_WithTimeout(t *testing.T) {
	client := must(NewClient(WithTimeout(5 * time.Second)))

	if client.Timeout != 5*time.Second {
		t.Errorf("expected timeout 5s, got %v", client.Timeout)
	}
}

func TestNewClient_WithAuth(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := must(NewClient(WithAuth(server.URL, NewBearerTokenProvider("token"))))

	resp, _ := client.Get(server.URL)
	resp.Body.Close()

	if receivedHeader != "Bearer token" {
		t.Errorf("expected 'Bearer token', got '%s'", receivedHeader)
	}
}

func TestNewClient_WithLimiter(t *testing.T) {
	client := must(NewClient(WithLimiter(10)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*LimiterTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected LimiterTransport in stack")
	}
}

func TestNewClient_WithRateLimit(t *testing.T) {
	client := must(NewClient(WithRateLimit(10, 5)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*RateLimitTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected RateLimitTransport in stack")
	}
}

func TestNewClient_WithCircuitBreaker(t *testing.T) {
	client := must(NewClient(WithCircuitBreaker()))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*CircuitTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected CircuitTransport in stack")
	}
}

func TestNewClient_WithHedging(t *testing.T) {
	client := must(NewClient(WithHedging(100 * time.Millisecond)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*HedgingTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected HedgingTransport in stack")
	}
}

func TestNewClient_FullStack(t *testing.T) {
	requestCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		// Check headers
		acceptEncoding := r.Header.Get("Accept-Encoding")
		if acceptEncoding == "" {
			t.Error("expected Accept-Encoding header")
		}
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer token" {
			t.Error("expected Authorization header")
		}

		w.Header().Set("Cache-Control", "max-age=3600")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	hook := &CountingHook{}

	client := must(NewClient(
		WithBaseTransport(WithMaxIdleConnsPerHost(5)),
		WithCompression(),
		WithCache(nil),
		WithRetry(WithMaxAttempts(3)),
		WithLimiter(10),
		WithCircuitBreaker(),
		WithAuth(server.URL, NewBearerTokenProvider("token")),
		WithMetrics(hook),
		WithTimeout(30*time.Second),
	))

	// First request
	resp1, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp1.Body.Close()

	// Second request - should hit cache
	resp2, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp2.Body.Close()

	if requestCount != 1 {
		t.Errorf("expected 1 request (cache hit), got %d", requestCount)
	}
}

func TestTransportStack(t *testing.T) {
	client := must(NewClient(
		WithCompression(),
		WithRetry(),
		WithMetrics(&CountingHook{}),
	))

	stack := TransportStack(client)

	if len(stack) < 3 {
		t.Errorf("expected at least 3 transports in stack, got %d", len(stack))
	}
}

func TestWithTransport(t *testing.T) {
	custom := &http.Transport{MaxIdleConns: 999}
	client := must(NewClient(WithTransport(custom)))

	if client.Transport != custom {
		t.Error("expected custom transport to be used")
	}
}

func TestWithLogging(t *testing.T) {
	hook := &capturingLogHook{}
	client := must(NewClient(WithLogging(hook)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*LoggingTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected LoggingTransport in stack")
	}
}

func TestClientComposesRetryOptions(t *testing.T) {
	for _, ctor := range []struct {
		name      string
		newClient func(...Option) (*http.Client, error)
	}{{"client", NewClient}, {"standard", NewStandard}} {
		t.Run(ctor.name, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				status int
				opts   []Option
				want   int32
			}{
				{"grouped", http.StatusServiceUnavailable, []Option{WithRetry(WithMaxAttempts(1), WithRetryOn(503), WithBackoff(time.Millisecond, time.Millisecond, 2))}, 1},
				{"split", http.StatusServiceUnavailable, []Option{WithRetry(WithMaxAttempts(1)), WithRetry(WithRetryOn(503), WithBackoff(time.Millisecond, time.Millisecond, 2))}, 1},
				{"override", http.StatusServiceUnavailable, []Option{WithRetry(WithMaxAttempts(1)), WithRetry(WithMaxAttempts(2), WithRetryOn(503), WithBackoff(time.Millisecond, time.Millisecond, 2))}, 2},
				{"custom status survives later budget", http.StatusConflict, []Option{
					WithRetry(WithRetryOn(http.StatusConflict)),
					WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 2)),
				}, 2},
				{"custom status excludes default status", http.StatusServiceUnavailable, []Option{
					WithRetry(WithRetryOn(http.StatusConflict)),
					WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 2)),
				}, 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var attempts atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						attempts.Add(1)
						w.WriteHeader(tc.status)
					}))
					defer server.Close()
					client := must(ctor.newClient(tc.opts...))
					defer client.CloseIdleConnections()
					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
					if err != nil {
						t.Fatal(err)
					}
					response, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					err = response.Body.Close()
					if err != nil {
						t.Fatal(err)
					}
					got := attempts.Load()
					if got != tc.want {
						t.Errorf("origin received %d attempts, want %d", got, tc.want)
					}
				})
			}
		})
	}
}

func TestClientComposesBaseAndLimiterOptions(t *testing.T) {
	client := must(NewClient(
		WithBaseTransport(WithMaxIdleConns(12)),
		WithBaseTransport(WithMaxIdleConnsPerHost(5)),
		WithLimiter(1, WithAcquireTimeout(time.Second)),
		WithLimiter(2),
	))
	defer client.CloseIdleConnections()
	limiter := client.Transport.(*LimiterTransport)
	capacity := cap(limiter.sem)
	if capacity != 2 || limiter.timeout != time.Second {
		t.Errorf("limiter capacity %d, timeout %s; want 2, 1s", capacity, limiter.timeout)
	}
	base := limiter.Unwrap().(*http.Transport)
	if base.MaxIdleConns != 12 || base.MaxIdleConnsPerHost != 5 {
		t.Errorf("base idle limits %d/%d, want 12/5", base.MaxIdleConns, base.MaxIdleConnsPerHost)
	}
}
