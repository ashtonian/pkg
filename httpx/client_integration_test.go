//go:build integration

package httpx

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

func TestNewClient(t *testing.T) {
	client := httpxtest.Must(NewClient())

	if client == nil {
		t.Fatal("expected non-nil client")
	}
	if client.Transport == nil {
		t.Fatal("expected non-nil transport")
	}
}

func TestNewClient_WithBaseTransport(t *testing.T) {
	client := httpxtest.Must(NewClient(
		WithBaseTransport(
			transport.WithMaxIdleConns(50),
			transport.WithDisableHTTP2(),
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

	client := httpxtest.Must(NewClient(WithCompression()))

	resp, err := client.Do(httpxtest.NewGet(t, server.URL))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()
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

	client := httpxtest.Must(NewClient(
		WithRetry(
			retry.WithMaxAttempts(5),
			retry.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 2.0),
		),
	))

	resp, err := client.Do(httpxtest.NewGet(t, server.URL))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()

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

	client := httpxtest.Must(NewClient(WithCache(nil)))

	// First request
	resp1, _ := client.Do(httpxtest.NewGet(t, server.URL))
	_ = resp1.Body.Close()

	// Second request - should hit cache
	resp2, _ := client.Do(httpxtest.NewGet(t, server.URL))
	_ = resp2.Body.Close()

	if requestCount != 1 {
		t.Errorf("expected 1 request (cache hit), got %d", requestCount)
	}
}

func TestNewClient_WithMetrics(t *testing.T) {
	hook := &metrics.CountingHook{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := httpxtest.Must(NewClient(WithMetrics(hook)))

	resp, _ := client.Do(httpxtest.NewGet(t, server.URL))
	_ = resp.Body.Close()

	requests := hook.Requests.Load()
	if requests != 1 {
		t.Errorf("expected 1 request tracked, got %d", hook.Requests.Load())
	}
}

func TestNewClient_WithTimeout(t *testing.T) {
	client := httpxtest.Must(NewClient(WithTimeout(5 * time.Second)))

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

	client := httpxtest.Must(NewClient(WithAuth(server.URL, auth.NewBearer("token"))))

	resp, _ := client.Do(httpxtest.NewGet(t, server.URL))
	_ = resp.Body.Close()

	if receivedHeader != "Bearer token" {
		t.Errorf("expected 'Bearer token', got '%s'", receivedHeader)
	}
}

func TestNewClient_WithLimiter(t *testing.T) {
	client := httpxtest.Must(NewClient(WithConcurrencyLimit(10)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*limit.ConcurrencyTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected limit.ConcurrencyTransport in stack")
	}
}

func TestNewClient_WithRateLimit(t *testing.T) {
	client := httpxtest.Must(NewClient(WithRateLimit(10, 5)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*limit.RateTransport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected limit.RateTransport in stack")
	}
}

func TestNewClient_WithCircuitBreaker(t *testing.T) {
	client := httpxtest.Must(NewClient(WithCircuitBreaker()))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*breaker.Transport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected breaker.Transport in stack")
	}
}

func TestNewClient_WithHedging(t *testing.T) {
	client := httpxtest.Must(NewClient(WithHedging(100 * time.Millisecond)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*retry.HedgingTransport)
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

	hook := &metrics.CountingHook{}

	client := httpxtest.Must(NewClient(
		WithBaseTransport(transport.WithMaxIdleConnsPerHost(5)),
		WithCompression(),
		WithCache(nil),
		WithRetry(retry.WithMaxAttempts(3)),
		WithConcurrencyLimit(10),
		WithCircuitBreaker(),
		WithAuth(server.URL, auth.NewBearer("token")),
		WithMetrics(hook),
		WithTimeout(30*time.Second),
	))

	// First request
	resp1, err := client.Do(httpxtest.NewGet(t, server.URL))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp1.Body.Close()

	// Second request - should hit cache
	resp2, err := client.Do(httpxtest.NewGet(t, server.URL))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp2.Body.Close()

	if requestCount != 1 {
		t.Errorf("expected 1 request (cache hit), got %d", requestCount)
	}
}

func TestTransportStack(t *testing.T) {
	client := httpxtest.Must(NewClient(
		WithCompression(),
		WithRetry(),
		WithMetrics(&metrics.CountingHook{}),
	))

	stack := TransportStack(client)

	if len(stack) < 3 {
		t.Errorf("expected at least 3 transports in stack, got %d", len(stack))
	}
}

func TestWithTransport(t *testing.T) {
	custom := &http.Transport{MaxIdleConns: 999}
	client := httpxtest.Must(NewClient(WithTransport(custom)))

	if client.Transport != custom {
		t.Error("expected custom transport to be used")
	}
}

func TestWithLogging(t *testing.T) {
	hook := &httpxtest.LogRecorder{}
	client := httpxtest.Must(NewClient(WithLogging(hook)))

	stack := TransportStack(client)
	found := false
	for _, t := range stack {
		_, tOK := t.(*logging.Transport)
		if tOK {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected logging.Transport in stack")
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
				{"grouped", http.StatusServiceUnavailable, []Option{WithRetry(retry.WithMaxAttempts(1), retry.WithRetryOn(503), retry.WithBackoff(time.Millisecond, time.Millisecond, 2))}, 1},
				{"split", http.StatusServiceUnavailable, []Option{WithRetry(retry.WithMaxAttempts(1)), WithRetry(retry.WithRetryOn(503), retry.WithBackoff(time.Millisecond, time.Millisecond, 2))}, 1},
				{"override", http.StatusServiceUnavailable, []Option{WithRetry(retry.WithMaxAttempts(1)), WithRetry(retry.WithMaxAttempts(2), retry.WithRetryOn(503), retry.WithBackoff(time.Millisecond, time.Millisecond, 2))}, 2},
				{"custom status survives later budget", http.StatusConflict, []Option{
					WithRetry(retry.WithRetryOn(http.StatusConflict)),
					WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 2)),
				}, 2},
				{"custom status excludes default status", http.StatusServiceUnavailable, []Option{
					WithRetry(retry.WithRetryOn(http.StatusConflict)),
					WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 2)),
				}, 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var attempts atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						attempts.Add(1)
						w.WriteHeader(tc.status)
					}))
					defer server.Close()
					client := httpxtest.Must(ctor.newClient(tc.opts...))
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

func TestClientComposesBaseOptions(t *testing.T) {
	client := httpxtest.Must(NewClient(
		WithBaseTransport(transport.WithMaxIdleConns(12)),
		WithBaseTransport(transport.WithMaxIdleConnsPerHost(5)),
		WithConcurrencyLimit(2),
	))
	defer client.CloseIdleConnections()
	limiter := client.Transport.(*limit.ConcurrencyTransport)
	base := limiter.Unwrap().(*http.Transport)
	if base.MaxIdleConns != 12 || base.MaxIdleConnsPerHost != 5 {
		t.Errorf("base idle limits %d/%d, want 12/5", base.MaxIdleConns, base.MaxIdleConnsPerHost)
	}
}

// A stale-while-revalidate refresh started by a NewStandard client survives
// CloseIdleConnections, and its Lifecycle cancels it.
func TestLifecycleStopsLoopbackRefresh(t *testing.T) {
	var calls atomic.Int32
	var startOnce sync.Once
	started, cancelled := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount := calls.Add(1)
		if callCount == 1 {
			w.Header().Set("Cache-Control", "max-age=1, stale-while-revalidate=600")
			w.Header().Set("Age", "5") // stale on arrival
			w.Header().Set("ETag", `"v1"`)
			_, _ = fmt.Fprint(w, "v1")
			return
		}
		startOnce.Do(func() { close(started) })
		<-r.Context().Done()
		close(cancelled)
	}))
	defer srv.Close()

	var life Lifecycle
	defer httpxtest.Close(t, &life)
	client := httpxtest.Must(NewStandard(WithCache(nil), WithLifecycle(&life)))
	for _, want := range []string{"httpx; fwd=miss; stored", "httpx; hit; detail=stale-while-revalidate"} {
		resp, err := client.Do(httpxtest.NewGet(t, srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		unexpected := err != nil || string(body) != "v1" || resp.Header.Get("Cache-Status") != want
		if unexpected {
			t.Fatalf("got %q (%v), Cache-Status %q; want v1, %q", body, err, resp.Header.Get("Cache-Status"), want)
		}
	}
	<-started
	client.CloseIdleConnections()
	select {
	case <-cancelled:
		t.Fatal("CloseIdleConnections cancelled the refresh")
	default:
	}
	err := life.Close()
	if err != nil {
		t.Fatal(err)
	}
	<-cancelled
}

// Close drops the idle connections of a base the builder constructed, and
// leaves those of a supplied base: the next request dials anew only in the
// first case.
func TestLifecycleClosesOnlyOwnedBaseConnections(t *testing.T) {
	supplied := http.DefaultTransport.(*http.Transport).Clone()
	defer supplied.CloseIdleConnections()
	for _, tt := range []struct {
		name      string
		build     func(*Lifecycle) (*http.Client, error)
		wantConns int32
	}{
		{"NewClient base", func(l *Lifecycle) (*http.Client, error) {
			client, err := NewClient(WithLifecycle(l))
			return client, err
		}, 2},
		{"WithTransport base", func(l *Lifecycle) (*http.Client, error) {
			client, err := NewClient(WithTransport(supplied), WithLifecycle(l))
			return client, err
		}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var conns atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, "ok")
			}))
			srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					conns.Add(1)
				}
			}
			srv.Start()
			defer srv.Close()

			var life Lifecycle
			client := httpxtest.Must(tt.build(&life))
			defer client.CloseIdleConnections()
			fetch := func() {
				resp, err := client.Do(httpxtest.NewGet(t, srv.URL))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body) // EOF returns the connection to the pool
				_ = resp.Body.Close()
			}
			fetch()
			err := life.Close()
			if err != nil {
				t.Fatal(err)
			}
			fetch()
			got := conns.Load()
			if got != tt.wantConns {
				t.Errorf("server accepted %d connections, want %d", got, tt.wantConns)
			}
		})
	}
}
