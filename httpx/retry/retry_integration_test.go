//go:build integration

package retry

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// Over a real connection, a primary that does not answer is hedged, the
// hedge's response wins, and the primary is cancelled. Timing is the unit
// tests'.
func TestHedgingOverTheNetwork(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount := requests.Add(1)
		if requestCount == 1 {
			<-r.Context().Done() // the primary answers only by being cancelled
			return
		}
		_, _ = w.Write([]byte("hedge"))
	}))
	defer server.Close()

	client := &http.Client{Transport: httpxtest.Must(NewHedging(http.DefaultTransport, time.Millisecond))}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "hedge" {
		t.Fatalf("body = %q, %v; want the hedge's", body, err)
	}
	n := requests.Load()
	if n != 2 {
		t.Errorf("server saw %d requests, want the primary and one hedge", n)
	}
}

// A winner whose body arrives after its headers stays readable once
// RoundTrip has returned.
func TestHedgingDelayedBodyThroughRealServer(t *testing.T) {
	headersRead := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush() // headers first; the body follows once the client has them
		<-headersRead
		_, _ = w.Write([]byte("late body"))
	}))
	defer server.Close()

	client := &http.Client{Transport: httpxtest.Must(NewHedging(http.DefaultTransport, time.Hour))}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	close(headersRead)
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "late body" {
		t.Fatalf("delayed body = %q, %v", body, err)
	}
}

// Over a real connection, a retried PUT sends its body again on every
// attempt and returns the eventual success. Timing is the unit tests'.
func TestRetryOverTheNetworkReplaysTheBody(t *testing.T) {
	var (
		mu     sync.Mutex
		bodies []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		n := len(bodies)
		mu.Unlock()
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := &http.Client{Transport: httpxtest.Must(New(http.DefaultTransport,
		WithMaxAttempts(5), WithBackoff(time.Millisecond, 10*time.Millisecond, 2)))}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, server.URL, bytes.NewReader([]byte("test body")))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"test body", "test body", "test body"}
	if !slices.Equal(bodies, want) {
		t.Errorf("server received %q, want %q", bodies, want)
	}
}
