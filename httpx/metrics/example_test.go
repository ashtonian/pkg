package metrics_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/metrics"
)

func ExampleCountingHook() {
	hook := &metrics.CountingHook{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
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
		if err != nil {
			fmt.Println(err)
			return
		}
		_, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		closeErr := resp.Body.Close()
		if readErr != nil {
			fmt.Println(readErr)
			return
		}
		if closeErr != nil {
			fmt.Println(closeErr)
			return
		}
		if resp.StatusCode != http.StatusOK {
			fmt.Println("unexpected status:", resp.Status)
			return
		}
	}

	fmt.Printf("requests: %d\n", hook.Requests.Load())

	// Output: requests: 3
}

// LatencyHook keeps running aggregates and a bounded window of recent
// samples; its zero value keeps DefaultLatencyWindow samples.
func ExampleLatencyHook() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	hook := &metrics.LatencyHook{}
	client, err := httpx.NewClient(httpx.WithMetrics(hook), httpx.WithTimeout(5*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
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
	fmt.Println("recorded:", hook.Count(), "recent:", len(hook.Recent()), "max >= min:", hook.Max() >= hook.Min())
	// Output: recorded: 3 recent: 3 max >= min: true
}
