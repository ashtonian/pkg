//go:build integration

package prometheus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	prom "github.com/prometheus/client_golang/prometheus"
)

// get sends one GET through client and returns the status, or the error.
func get(ctx context.Context, t *testing.T, client *http.Client, target string) (int, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, nil
}

// A client with a retry, a cache and a breaker is driven through a retried
// request, a cache hit and a breaker trip, and the registry is scraped.
func TestScrapeAfterRetryCacheHitAndBreakerTrip(t *testing.T) {
	var flaky atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /flaky", func(w http.ResponseWriter, _ *http.Request) {
		attempt := flaky.Add(1)
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /cached", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = w.Write([]byte("cached"))
	})
	mux.HandleFunc("GET /down", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	reg := prom.NewRegistry()
	hook, err := New(reg, "billing")
	if err != nil {
		t.Fatal(err)
	}
	client, err := httpx.NewClient(
		httpx.WithMetrics(hook),
		httpx.WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1), retry.WithJitter(0)),
		httpx.WithCache(nil),
		httpx.WithCircuitBreaker(breaker.WithFailureThreshold(2), breaker.WithOpenTimeout(time.Hour)),
		httpx.WithTimeout(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	status, err := get(t.Context(), t, client, srv.URL+"/flaky")
	if err != nil || status != http.StatusOK {
		t.Fatalf("retried request: status %d, error %v", status, err)
	}
	for range 2 {
		status, err = get(t.Context(), t, client, srv.URL+"/cached")
		if err != nil || status != http.StatusOK {
			t.Fatalf("cached request: status %d, error %v", status, err)
		}
	}
	for range 2 {
		status, err = get(t.Context(), t, client, srv.URL+"/down")
		if err != nil || status != http.StatusInternalServerError {
			t.Fatalf("failing request: status %d, error %v", status, err)
		}
	}
	_, err = get(t.Context(), t, client, srv.URL+"/down")
	if !errors.Is(err, breaker.ErrOpen) {
		t.Fatalf("request to a tripped origin: error %v, want breaker.ErrOpen", err)
	}

	requireSeries(t, reg, map[string]float64{
		`httpx_retries_total{cause="status",client="billing",method="GET"}`:                  1,
		`httpx_cache_requests_total{client="billing",result="fresh"}`:                        1,
		`httpx_circuit_transitions_total{client="billing",from="closed",to="open"}`:          1,
		`httpx_circuit_breakers_tripped{client="billing",state="open"}`:                      1,
		`httpx_request_errors_total{client="billing",method="GET",reason="circuit_open"}`:    1,
		`httpx_request_duration_seconds{client="billing",method="GET",status_class="2xx"}`:   3,
		`httpx_request_duration_seconds{client="billing",method="GET",status_class="5xx"}`:   2,
		`httpx_request_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
		`httpx_requests_in_flight{client="billing"}`:                                         0,
	})
	metricCount := 13
	// These tests also run on the httpx release go.mod requires, and httpx
	// reports attempts from v0.15.0.
	_, reportsAttempts := any(metrics.BaseHook{}).(interface {
		OnAttempt(req *http.Request, attempt int, resp *http.Response, duration time.Duration, err error)
	})
	if reportsAttempts {
		metricCount++
		requireSeries(t, reg, map[string]float64{
			`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="2xx"}`:   2,
			`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="5xx"}`:   3,
			`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
		})
	}
	scraped := requireBoundedLabels(t, reg, srv.URL)
	if scraped != metricCount {
		t.Errorf("scraped %d metrics, want all %d", scraped, metricCount)
	}
}

// cancelOnRateWait ends a request's context when the rate limiter starts to
// hold the request, so a test sees the wait reported without sitting it out.
type cancelOnRateWait struct {
	metrics.BaseHook
	cancel context.CancelFunc
}

func (h cancelOnRateWait) OnRateWait(*http.Request, time.Duration) { h.cancel() }

// A request the client's rate limiter holds for a token reaches the wait
// histogram when its wait begins.
func TestScrapeAfterARateLimitWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	reg := prom.NewRegistry()
	hook, err := New(reg, "billing")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hooks := metrics.NewMultiHook(hook, cancelOnRateWait{cancel: cancel})
	// A token every 20 s: the second request has to wait for one, well
	// inside the client's timeout, however long the first one took.
	client, err := httpx.NewClient(
		httpx.WithMetrics(hooks),
		httpx.WithRateLimit(0.05, 1, limit.WithWait()),
		httpx.WithTimeout(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()

	status, err := get(t.Context(), t, client, srv.URL+"/")
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("request with a token free: status %d, error %v", status, err)
	}
	_, err = get(ctx, t, client, srv.URL+"/")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("request whose caller stopped waiting: error %v, want context.Canceled", err)
	}

	requireSeries(t, reg, map[string]float64{
		`httpx_rate_wait_seconds{client="billing"}`:                                          1,
		`httpx_rate_limited_total{client="billing"}`:                                         0,
		`httpx_request_errors_total{client="billing",method="GET",reason="canceled"}`:        1,
		`httpx_request_duration_seconds{client="billing",method="GET",status_class="2xx"}`:   1,
		`httpx_request_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
		`httpx_requests_in_flight{client="billing"}`:                                         0,
	})
	requireBoundedLabels(t, reg, srv.URL)
}

// Each way a client gives up on a request reaches the error counter under
// its own reason.
func TestClientErrorsReachTheirReason(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	defer close(release)

	tests := []struct {
		name       string
		opts       []httpx.Option
		send       func(t *testing.T, client *http.Client) error
		wantErr    error
		wantReason string
		wantSeries map[string]float64
	}{
		{
			name: "the client's timeout",
			opts: []httpx.Option{httpx.WithTimeout(50 * time.Millisecond)},
			send: func(t *testing.T, client *http.Client) error {
				_, err := get(t.Context(), t, client, srv.URL+"/slow")
				return err
			},
			wantErr:    context.DeadlineExceeded,
			wantReason: "deadline_exceeded",
		},
		{
			name: "the caller's cancellation",
			opts: []httpx.Option{httpx.WithTimeout(10 * time.Second)},
			send: func(t *testing.T, client *http.Client) error {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, err := get(ctx, t, client, srv.URL+"/slow")
				return err
			},
			wantErr:    context.Canceled,
			wantReason: "canceled",
		},
		{
			name: "the rate limit",
			opts: []httpx.Option{httpx.WithRateLimit(0.001, 1), httpx.WithTimeout(10 * time.Second)},
			send: func(t *testing.T, client *http.Client) error {
				status, err := get(t.Context(), t, client, srv.URL+"/")
				if err != nil || status != http.StatusNoContent {
					t.Fatalf("request within the limit: status %d, error %v", status, err)
				}
				_, err = get(t.Context(), t, client, srv.URL+"/")
				return err
			},
			wantErr:    limit.ErrRateLimited,
			wantReason: "rate_limited",
			wantSeries: map[string]float64{`httpx_rate_limited_total{client="billing"}`: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := prom.NewRegistry()
			hook, err := New(reg, "billing")
			if err != nil {
				t.Fatal(err)
			}
			opts := append([]httpx.Option{httpx.WithMetrics(hook)}, tt.opts...)
			client, err := httpx.NewClient(opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()

			err = tt.send(t, client)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error %v, want %v", err, tt.wantErr)
			}
			reason := fmt.Sprintf(`httpx_request_errors_total{client="billing",method="GET",reason=%q}`, tt.wantReason)
			want := map[string]float64{
				reason: 1,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
				`httpx_requests_in_flight{client="billing"}`:                                         0,
			}
			maps.Copy(want, tt.wantSeries)
			requireSeries(t, reg, want)
			requireBoundedLabels(t, reg, srv.URL)
		})
	}
}

// requireBoundedLabels fails unless every metric reg exports is one of the
// module's, with that metric's label names and with every label value from
// the label's fixed set. No label may repeat target's host. It returns how
// many metrics it scraped.
func requireBoundedLabels(t *testing.T, reg *prom.Registry, target string) int {
	t.Helper()
	labelNames := map[string][]string{
		"httpx_requests_in_flight":        {"client"},
		"httpx_request_duration_seconds":  {"client", "method", "status_class"},
		"httpx_attempt_duration_seconds":  {"client", "method", "status_class"},
		"httpx_request_errors_total":      {"client", "method", "reason"},
		"httpx_retries_total":             {"cause", "client", "method"},
		"httpx_cache_requests_total":      {"client", "result"},
		"httpx_circuit_transitions_total": {"client", "from", "to"},
		"httpx_circuit_breakers_tripped":  {"client", "state"},
		"httpx_limiter_blocked_total":     {"client"},
		"httpx_rate_limited_total":        {"client"},
		"httpx_rate_wait_seconds":         {"client"},
		"httpx_hedges_total":              {"client"},
		"httpx_hedges_won_total":          {"client"},
		"httpx_budget_exhausted_total":    {"client", "kind"},
	}
	states := []string{"closed", "open", "half-open", "unknown"}
	labelValues := map[string][]string{
		"client":       {"billing"},
		"method":       {"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE", "QUERY", "other"},
		"status_class": {"1xx", "2xx", "3xx", "4xx", "5xx", "other", "error"},
		"reason": {
			"circuit_open", "rate_limited", "limiter_timeout", "attempt_timeout", "destination_refused",
			"auth_refresh", "canceled", "deadline_exceeded", "timeout", "other",
		},
		"cause":  {"status", "network", "timeout", "unknown"},
		"result": {"fresh", "stale", "miss"},
		"from":   states,
		"to":     states,
		"state":  states,
		"kind":   {"retry", "hedge"},
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(target, "http://")
	for _, family := range families {
		name := family.GetName()
		wantNames, ok := labelNames[name]
		if !ok {
			t.Errorf("unexpected metric %s", name)
			continue
		}
		for _, metric := range family.GetMetric() {
			var gotNames []string
			for _, pair := range metric.GetLabel() {
				label := pair.GetName()
				value := pair.GetValue()
				gotNames = append(gotNames, label)
				allowed := labelValues[label]
				if !slices.Contains(allowed, value) {
					t.Errorf("%s: label %s=%q is outside its fixed set", name, label, value)
				}
				if strings.Contains(value, host) {
					t.Errorf("%s: label %s=%q repeats the request's host", name, label, value)
				}
			}
			if !slices.Equal(gotNames, wantNames) {
				t.Errorf("%s has labels %v, want %v", name, gotNames, wantNames)
			}
		}
	}
	count := len(families)
	return count
}
