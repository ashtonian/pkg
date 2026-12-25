package cache_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/cache"
)

// A Memory store bounds the cache by entries and bytes; the cache transport
// uses one with defaults when given a nil store.
func ExampleNewMemory() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, "cached")
	}))
	defer srv.Close()

	store, err := cache.NewMemory(cache.WithMaxEntries(1000), cache.WithMaxBytes(32<<20))
	if err != nil {
		fmt.Println(err)
		return
	}
	caching, err := cache.New(http.DefaultTransport, store)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: caching, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
	err = errors.Join(readErr, resp.Body.Close(), caching.Close())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("entries:", store.Len(), "holding bytes:", store.Bytes() > 0)
	// Output: entries: 1 holding bytes: true
}

// The second GET of a fresh response is answered from the cache.
func ExampleNew() {
	var originRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originRequests.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, "cached response")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		caching, err := cache.New(http.DefaultTransport, nil)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: caching, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, caching.Close()) }()

		for range 2 {
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				return err
			}
			var resp *http.Response
			resp, err = client.Do(req)
			if err != nil {
				return err
			}
			body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
			err = errors.Join(readErr, resp.Body.Close())
			if err != nil {
				return err
			}
			fmt.Printf("%s: %s\n", body, resp.Header.Get("Cache-Status"))
		}
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("origin requests:", originRequests.Load())
	// Output:
	// cached response: httpx; fwd=miss; stored
	// cached response: httpx; hit
	// origin requests: 1
}

// QUERY responses are cached by request body and partitioned by the
// configured identity headers: another tenant's identical query misses.
func ExampleWithQuery() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"tenant":%q}]`, r.Header.Get("X-Tenant"))
	}))
	defer server.Close()
	base := http.DefaultTransport
	endpoint := server.URL

	run := func(ctx context.Context) (err error) {
		caching, err := cache.New(base, nil,
			cache.WithQuery(64<<10),
			cache.WithIdentityHeaders("X-Tenant", "X-Policy"),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: caching, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, caching.Close()) }()

		for _, tenant := range []string{"a", "a", "b"} {
			body := strings.NewReader(`{"status":"active"}`)
			var req *http.Request
			req, err = http.NewRequestWithContext(ctx, httpx.MethodQuery, endpoint, body)
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Tenant", tenant)
			var resp *http.Response
			resp, err = client.Do(req)
			if err != nil {
				return err
			}
			err = resp.Body.Close()
			if err != nil {
				return err
			}
			fmt.Printf("tenant %s: %s\n", tenant, resp.Header.Get("Cache-Status"))
		}
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// tenant a: httpx; fwd=miss; stored
	// tenant a: httpx; hit
	// tenant b: httpx; fwd=miss; stored
}
