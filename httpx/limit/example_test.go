package limit_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx/limit"
)

// The limiter holds a slot for each request until its response body is
// closed; with every slot held, a request waits up to the acquire timeout.
func ExampleNewConcurrency() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	get := func(client *http.Client) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		return resp, err
	}

	limiter, err := limit.NewConcurrency(http.DefaultTransport, 1,
		limit.WithAcquireTimeout(10*time.Millisecond),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: limiter, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	held, err := get(client)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("in flight while the body is open:", limiter.InFlight(), "of", limiter.Capacity())
	second, err := get(client)
	if err == nil {
		closeErr := second.Body.Close()
		fmt.Println("second request was not limited:", second.StatusCode, closeErr)
		return
	}
	fmt.Println("second request timed out:", errors.Is(err, limit.ErrAcquireTimeout))
	err = held.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("in flight after Close:", limiter.InFlight())
	// Output:
	// in flight while the body is open: 1 of 1
	// second request timed out: true
	// in flight after Close: 0
}

// Over its origin's budget a request fails at once with ErrRateLimited;
// WithWait makes it wait for a token instead.
func ExampleNewRate() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status := func(client *http.Client) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			return 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		err = resp.Body.Close()
		return resp.StatusCode, err
	}

	// One request a minute per origin, with a burst of one.
	limited, err := limit.NewRate(http.DefaultTransport, 1.0/60, 1)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: limited, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	first, err := status(client)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("first: HTTP", first)
	_, err = status(client)
	fmt.Println("second refused:", errors.Is(err, limit.ErrRateLimited))
	// Output:
	// first: HTTP 200
	// second refused: true
}

// A 429 pauses its origin for every request, not only the one it answered.
// Without WithWait those are refused until the pause ends.
func ExampleWithServerPause() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Five requests a second, and 30 seconds for a 429 without Retry-After.
	limited, err := limit.NewRate(http.DefaultTransport, 5, 5, limit.WithServerPause(30*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: limited, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			fmt.Println("refused:", errors.Is(err, limit.ErrRateLimited))
			continue
		}
		fmt.Println("HTTP", resp.StatusCode)
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	// Output:
	// HTTP 429
	// refused: true
}
