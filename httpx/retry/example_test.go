package retry_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/retry"
)

// A GET still unanswered after the delay is hedged with a second attempt;
// the first response wins and the other attempt is cancelled.
func ExampleNewHedging() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			<-r.Context().Done() // The first attempt stalls until it is cancelled.
			return
		}
		_, _ = fmt.Fprint(w, "hedge")
	}))
	defer srv.Close()

	transport, err := retry.NewHedging(http.DefaultTransport, 10*time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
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
	body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
	err = errors.Join(readErr, resp.Body.Close())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s won after %d requests\n", body, requests.Load())
	// Output: hedge won after 2 requests
}

// Transient failures are retried with exponential backoff.
func ExampleNew() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		transport, err := retry.New(http.DefaultTransport,
			retry.WithMaxAttempts(3),
			retry.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// HTTP 200: ok
	// attempts: 3
}

// An endpoint that is slow to answer needs a longer attempt timeout as well as
// a longer client timeout, which has to hold every attempt.
func ExampleWithAttemptTimeout() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		client, err := httpx.NewStandard(
			httpx.WithTimeout(90*time.Second),
			httpx.WithRetry(retry.WithAttemptTimeout(25*time.Second)),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if errors.Is(err, retry.ErrAttemptTimeout) {
			fmt.Println("three attempts went unanswered for 25s each")
		}
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: ok
}

// A retry budget caps what retries and hedges add to the requests a client
// sends. The first attempt fails here, and the budget allows its retry.
func ExampleNewBudget() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		budget, err := retry.NewBudget(0.2, 10)
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(
			httpx.WithRetry(),
			httpx.WithHedging(200*time.Millisecond),
			httpx.WithBudget(budget),
		)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: ok
}

// Wrapping an existing client's transport keeps the client's timeout,
// redirect policy and cookie jar.
func ExampleNew_existingClient() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	existing := &http.Client{Timeout: 5 * time.Second}
	endpoint := server.URL

	run := func(ctx context.Context) error {
		base := existing.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		retrying, err := retry.New(base,
			retry.WithMaxAttempts(3),
			retry.WithBackoff(100*time.Millisecond, 2*time.Second, 2),
		)
		if err != nil {
			return err
		}
		client := *existing
		client.Transport = retrying
		// client.Do(req) keeps existing.Timeout, CheckRedirect and Jar.

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d within the %s timeout\n", resp.StatusCode, client.Timeout)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// HTTP 200 within the 5s timeout
	// attempts: 2
}

// A retry transport sends a POST once unless the request declares it safe to
// replay.
func ExampleWithReplaySafe() {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n%2 == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "results")
	}))
	defer server.Close()
	searchURL := server.URL

	search := func(ctx context.Context, client *http.Client, body io.Reader) error {
		req, err := http.NewRequestWithContext(retry.WithReplaySafe(ctx), http.MethodPost, searchURL, body)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		err = resp.Body.Close()
		if err != nil {
			return err
		}
		fmt.Println("replay-safe POST: HTTP", resp.StatusCode)
		return nil
	}
	transport, err := retry.New(http.DefaultTransport,
		retry.WithBackoff(time.Millisecond, 10*time.Millisecond, 2))
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	err = search(context.Background(), client, strings.NewReader(`{"q":"widgets"}`))
	if err != nil {
		fmt.Println(err)
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, searchURL, strings.NewReader(`{"q":"widgets"}`))
	if err != nil {
		fmt.Println(err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	fmt.Println("plain POST: HTTP", resp.StatusCode)
	fmt.Println("attempts:", attempts.Load())
	// Output:
	// replay-safe POST: HTTP 200
	// plain POST: HTTP 503
	// attempts: 3
}

// The default condition, and a 500 from this origin too.
func ExampleIsRetryable() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	transport, err := retry.New(http.DefaultTransport,
		retry.WithBackoff(time.Millisecond, time.Millisecond, 1),
		retry.WithRetryIf(func(resp *http.Response, err error) bool {
			if retry.IsRetryable(resp, err) {
				return true
			}
			failed := err == nil && resp.StatusCode == http.StatusInternalServerError
			return failed
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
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
	err = resp.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("HTTP %d after %d requests\n", resp.StatusCode, requests.Load())
	// Output: HTTP 200 after 2 requests
}

// The server chooses the wait, so bound it before waiting.
func ExampleParseRetryAfter() {
	header := http.Header{"Retry-After": {"120"}}
	wait, ok := retry.ParseRetryAfter(header)
	if !ok {
		wait = time.Second
	}
	fmt.Println(min(wait, time.Minute))
	// Output: 1m0s
}
