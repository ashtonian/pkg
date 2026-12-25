//go:build integration

package httpx_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

// benchServer returns a test server that handles all transport needs:
// JSON body, Cache-Control, ETag with If-None-Match support.
func benchServer(b *testing.B) *httptest.Server {
	b.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ifNoneMatch := r.Header.Get("If-None-Match")
		if ifNoneMatch == `"bench-etag"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=3600")
		w.Header().Set("ETag", `"bench-etag"`)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	}))
	b.Cleanup(server.Close)
	return server
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	roundTrip, err := f(r)
	return roundTrip, err
}

func doGet(b *testing.B, client *http.Client, url string) {
	b.Helper()
	resp, err := client.Get(url)
	if err != nil {
		b.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

// BenchmarkTransport measures per-transport overhead against a vanilla http.Client baseline.
func BenchmarkTransport(b *testing.B) {
	b.Run("Baseline", func(b *testing.B) {
		server := benchServer(b)
		client := &http.Client{}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Base", func(b *testing.B) {
		server := benchServer(b)
		client := &http.Client{Transport: httpxtest.Must(transport.New())}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Compression", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithCompression()))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Cache_Hit", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithCache(nil)))
		resp, _ := client.Get(server.URL)
		resp.Body.Close()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Cache_Miss", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithCache(nil)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			resp, err := client.Get(fmt.Sprintf("%s?i=%d", server.URL, i))
			if err != nil {
				b.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	})

	b.Run("Retry_NoRetry", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithRetry(retry.WithMaxAttempts(3))))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("CircuitBreaker_Closed", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithCircuitBreaker()))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("CircuitBreaker_Open", func(b *testing.B) {
		down := roundTripFunc(func(*http.Request) (*http.Response, error) {
			err := errors.New("down")
			return nil, err
		})
		circuit := httpxtest.Must(breaker.New(down, breaker.WithFailureThreshold(1)))
		trip, _ := http.NewRequest(http.MethodGet, "http://example.com", nil)
		resp, err := circuit.RoundTrip(trip)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				b.Error(closeErr)
			}
		}
		if err == nil {
			b.Fatal("the failing base should have tripped the circuit")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			req, _ := http.NewRequest(http.MethodGet, "http://example.com", nil)
			resp, err = circuit.RoundTrip(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					b.Error(closeErr)
				}
			}
			if !errors.Is(err, breaker.ErrOpen) {
				b.Fatal("expected circuit to be open")
			}
		}
	})

	b.Run("Limiter", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithConcurrencyLimit(100)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("RateLimit", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithRateLimit(1000000, 1000000)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Auth", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithAuth(server.URL, auth.NewBearer("token"))))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Metrics", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithMetrics(&metrics.CountingHook{})))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Logging", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(httpx.WithLogging(&logging.StructuredHook{})))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("Hedging", func(b *testing.B) {
		server := benchServer(b)
		// Delay longer than response time — measures goroutine+channel overhead without firing a hedge.
		client := httpxtest.Must(httpx.NewClient(httpx.WithHedging(10 * time.Second)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})
}

// BenchmarkFullStack measures combined transport stacks.
func BenchmarkFullStack(b *testing.B) {
	b.Run("AllTransports", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(
			httpx.WithCompression(),
			httpx.WithRetry(retry.WithMaxAttempts(3)),
			httpx.WithCircuitBreaker(),
			httpx.WithAuth(server.URL, auth.NewBearer("token")),
			httpx.WithMetrics(&metrics.CountingHook{}),
			httpx.WithLogging(&logging.StructuredHook{}),
			httpx.WithTimeout(30*time.Second),
		))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})

	b.Run("CacheHit", func(b *testing.B) {
		server := benchServer(b)
		client := httpxtest.Must(httpx.NewClient(
			httpx.WithCompression(),
			httpx.WithCache(nil),
			httpx.WithRetry(retry.WithMaxAttempts(3)),
			httpx.WithCircuitBreaker(),
			httpx.WithAuth(server.URL, auth.NewBearer("token")),
			httpx.WithMetrics(&metrics.CountingHook{}),
			httpx.WithTimeout(30*time.Second),
		))
		resp, _ := client.Get(server.URL)
		resp.Body.Close()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			doGet(b, client, server.URL)
		}
	})
}

// BenchmarkInternal measures internal component performance.
func BenchmarkInternal(b *testing.B) {
	b.Run("BufferPool", func(b *testing.B) {
		pool := httpxtest.Must(compress.NewBufferPool(32 * 1024))
		data := bytes.Repeat([]byte("x"), 1024)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			buf := pool.Get()
			buf.Write(data)
			pool.Put(buf)
		}
	})

	b.Run("BufferPool_Parallel", func(b *testing.B) {
		pool := httpxtest.Must(compress.NewBufferPool(32 * 1024))
		data := bytes.Repeat([]byte("x"), 1024)
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				buf := pool.Get()
				buf.Write(data)
				pool.Put(buf)
			}
		})
	})

	b.Run("JSON_Encode", func(b *testing.B) {
		type Data struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			Email   string `json:"email"`
			Active  bool   `json:"active"`
			Created string `json:"created"`
		}
		data := Data{ID: 1, Name: "John Doe", Email: "john@example.com", Active: true, Created: "2024-01-01T00:00:00Z"}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, err := httpx.JSON.Encode(data)
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("JSON_Decode", func(b *testing.B) {
		type Data struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			Email   string `json:"email"`
			Active  bool   `json:"active"`
			Created string `json:"created"`
		}
		encoded := []byte(`{"id":1,"name":"John Doe","email":"john@example.com","active":true,"created":"2024-01-01T00:00:00Z"}`)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			var d Data
			err := httpx.JSON.Decode(encoded, &d)
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("MemoryCache_Get", func(b *testing.B) {
		memory := httpxtest.Must(cache.NewMemory())
		err := memory.Set(b.Context(), "key", &cache.Response{StatusCode: 200, Body: []byte("test")}, time.Hour)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _, err = memory.Get(b.Context(), "key")
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("MemoryCache_Set", func(b *testing.B) {
		memory := httpxtest.Must(cache.NewMemory())
		resp := &cache.Response{StatusCode: 200, Body: []byte("test")}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			err := memory.Set(b.Context(), "key", resp, time.Hour)
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("MemoryCache_Parallel", func(b *testing.B) {
		memory := httpxtest.Must(cache.NewMemory())
		resp := &cache.Response{StatusCode: 200, Body: []byte("test")}
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				key := fmt.Sprintf("key-%d", i%100)
				if i%2 == 0 {
					err := memory.Set(b.Context(), key, resp, time.Hour)
					if err != nil {
						b.Error(err)
						return
					}
				} else {
					_, _, err := memory.Get(b.Context(), key)
					if err != nil {
						b.Error(err)
						return
					}
				}
				i++
			}
		})
	})
}
