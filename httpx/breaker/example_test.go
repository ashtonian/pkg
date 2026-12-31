package breaker_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx/breaker"
)

// After the threshold of consecutive failures the origin's breaker opens and
// refuses requests without sending them.
func ExampleNew() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	transport, err := breaker.New(http.DefaultTransport,
		breaker.WithFailureThreshold(2),
		breaker.WithOpenTimeout(time.Minute),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 3 {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if errors.Is(err, breaker.ErrOpen) {
			fmt.Println("refused: the circuit is open")
			continue
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println("HTTP", resp.StatusCode)
	}
	fmt.Println("origin requests:", requests.Load())
	// Output:
	// HTTP 503
	// HTTP 503
	// refused: the circuit is open
	// origin requests: 2
}

// An origin that fails every other request never fails twice in a row. A failure
// ratio opens its breaker once enough requests have completed to judge by.
func ExampleWithFailureRatio() {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1)
		if n%2 == 0 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	transport, err := breaker.New(http.DefaultTransport, breaker.WithFailureRatio(0.5, 10))
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for range 20 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		resp, err := client.Do(req)
		if errors.Is(err, breaker.ErrOpen) {
			break
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		err = resp.Body.Close()
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	fmt.Println("origin requests:", requests.Load())
	// Output: origin requests: 10
}
