package prometheus_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"

	"github.com/ashtonian/pkg/httpx/metrics/prometheus"
	"github.com/ashtonian/pkg/httpx/origin"
	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// A hook registered on the service's registry reports every request the
// client sends.
func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	endpoint := server.URL
	registry := prom.NewRegistry()

	run := func(ctx context.Context) error {
		hook, err := prometheus.New(registry, "billing")
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(
			httpx.WithMetrics(hook),
			httpx.WithRetry(),
			httpx.WithTimeout(10*time.Second))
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
		err = resp.Body.Close()
		return err
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}

	requests, err := testutil.GatherAndCount(registry, "httpx_request_duration_seconds")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("request series:", requests)
	// Output:
	// request series: 1
}

// The origin becomes a label only through a function that names the origins
// the service knows and gives every other one a single value.
func ExampleWithOriginLabel() {
	registry := prom.NewRegistry()
	run := func() error {
		billing, err := origin.Parse("https://billing.example.com")
		if err != nil {
			return err
		}
		originLabel := func(o origin.Origin) string {
			if o == billing {
				return "billing"
			}
			return "other"
		}
		hook, err := prometheus.New(registry, "payments", prometheus.WithOriginLabel(originLabel))
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://203.0.113.9/health", nil)
		if err != nil {
			return err
		}
		hook.OnRateLimited(req)
		return nil
	}
	err := run()
	if err != nil {
		fmt.Println(err)
		return
	}

	families, err := registry.Gather()
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				fmt.Printf("%s %s=%s\n", family.GetName(), label.GetName(), label.GetValue())
			}
		}
	}
	// Output:
	// httpx_rate_limited_total client=payments
	// httpx_rate_limited_total origin=other
}
