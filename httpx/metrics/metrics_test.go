//go:build unit

package metrics

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
)

func TestMetricsTransport(t *testing.T) {
	hook := &CountingHook{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport, hook))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	requests := hook.Requests.Load()
	if requests != 1 {
		t.Errorf("expected 1 request, got %d", hook.Requests.Load())
	}
	responses := hook.Responses.Load()
	if responses != 1 {
		t.Errorf("expected 1 response, got %d", hook.Responses.Load())
	}
	errors := hook.Errors.Load()
	if errors != 0 {
		t.Errorf("expected 0 errors, got %d", hook.Errors.Load())
	}
}

func TestMetricsTransport_Error(t *testing.T) {
	hook := &CountingHook{}

	transport := httpxtest.Must(New(http.DefaultTransport, hook))
	client := &http.Client{Transport: transport, Timeout: 100 * time.Millisecond}

	_, err := client.Get("http://localhost:1")
	if err == nil {
		t.Error("expected error")
	}

	requests := hook.Requests.Load()
	if requests != 1 {
		t.Errorf("expected 1 request, got %d", hook.Requests.Load())
	}
	responses := hook.Responses.Load()
	if responses != 1 {
		t.Errorf("expected 1 response (with error), got %d", hook.Responses.Load())
	}
	errors := hook.Errors.Load()
	if errors != 1 {
		t.Errorf("expected 1 error, got %d", hook.Errors.Load())
	}
}

func TestMetricsTransport_NilHook(t *testing.T) {
	transport := httpxtest.Must(New(http.DefaultTransport, nil))
	if transport.hook == nil {
		t.Error("expected default hook")
	}
}

func TestCountingHook(t *testing.T) {
	hook := &CountingHook{}

	req, _ := http.NewRequest("GET", "http://example.com", nil)

	hook.OnRequest(req)
	hook.OnRequest(req)
	requests := hook.Requests.Load()
	if requests != 2 {
		t.Errorf("expected 2 requests, got %d", hook.Requests.Load())
	}

	hook.OnResponse(req, &http.Response{StatusCode: 200}, time.Second, nil)
	unexpected := hook.Responses.Load() != 1 || hook.Errors.Load() != 0
	if unexpected {
		t.Errorf("expected 1 response, 0 errors")
	}

	hook.OnResponse(req, nil, time.Second, http.ErrHandlerTimeout)
	unexpected = hook.Responses.Load() != 2 || hook.Errors.Load() != 1
	if unexpected {
		t.Errorf("expected 2 responses, 1 error")
	}

	hook.OnAttempt(req, 1, &http.Response{StatusCode: 503}, time.Second, nil)
	hook.OnAttempt(req, 2, nil, time.Second, http.ErrHandlerTimeout)
	attempts := hook.Attempts.Load()
	if attempts != 2 {
		t.Errorf("expected 2 attempts, got %d", attempts)
	}

	hook.OnRetry(req, 1, retry.CauseStatus, nil)
	hook.OnRetry(req, 2, retry.CauseNetwork, http.ErrHandlerTimeout)
	retries := hook.Retries.Load()
	if retries != 2 {
		t.Errorf("expected 2 retries, got %d", hook.Retries.Load())
	}

	hook.OnCircuitStateChange(origin.Origin{}, breaker.StateClosed, breaker.StateOpen)
	hook.OnLimiterBlocked(req)
	hook.OnRateLimited(req)
	hook.OnRateWait(req, time.Second)
	hook.OnHedge(req, 2)
	hook.OnHedgeWon(req, 2)
	unexpected = hook.CircuitStateChanges.Load() != 1 || hook.LimiterBlocked.Load() != 1 || hook.RateLimited.Load() != 1
	if unexpected {
		t.Errorf("state changes=%d blocked=%d rate limited=%d, want 1 each",
			hook.CircuitStateChanges.Load(), hook.LimiterBlocked.Load(), hook.RateLimited.Load())
	}
	rateWaits := hook.RateWaits.Load()
	if rateWaits != 1 {
		t.Errorf("rate waits=%d, want 1", rateWaits)
	}
	unexpected = hook.Hedges.Load() != 1 || hook.HedgeWins.Load() != 1
	if unexpected {
		t.Errorf("hedges=%d hedge wins=%d, want 1 each", hook.Hedges.Load(), hook.HedgeWins.Load())
	}
	hook.OnRetryBudgetExhausted(req)
	hook.OnHedgeBudgetExhausted(req)
	unexpected = hook.RetryBudgetExhausted.Load() != 1 || hook.HedgeBudgetExhausted.Load() != 1
	if unexpected {
		t.Errorf("retries refused=%d hedges refused=%d, want 1 each", hook.RetryBudgetExhausted.Load(), hook.HedgeBudgetExhausted.Load())
	}

	hook.OnCacheHit(req, true)
	cacheHits := hook.CacheHits.Load()
	if cacheHits != 1 {
		t.Errorf("expected 1 cache hit, got %d", hook.CacheHits.Load())
	}

	hook.OnCacheMiss(req)
	cacheMisses := hook.CacheMisses.Load()
	if cacheMisses != 1 {
		t.Errorf("expected 1 cache miss, got %d", hook.CacheMisses.Load())
	}
}

func TestLatencyHookEmpty(t *testing.T) {
	hook := httpxtest.Must(NewLatencyHook(DefaultLatencyWindow))
	unexpected := hook.Count() != 0 || hook.Sum() != 0 || hook.Avg() != 0 || hook.Min() != 0 || hook.Max() != 0 || len(hook.Recent()) != 0
	if unexpected {
		t.Error("an empty hook reports zero everywhere")
	}
}

// A zero LatencyHook, as WithMetrics(&LatencyHook{}) builds it, records
// into the default window instead of indexing an empty one.
func TestLatencyHookZeroValueKeepsTheDefaultWindow(t *testing.T) {
	var hook LatencyHook
	samples := DefaultLatencyWindow + 1
	for i := range samples {
		latency := time.Duration(i+1) * time.Millisecond
		hook.OnResponse(nil, nil, latency, nil)
	}
	count := hook.Count()
	if count != int64(samples) {
		t.Fatalf("Count() = %d, want %d", count, samples)
	}
	recent := hook.Recent()
	if len(recent) != DefaultLatencyWindow || recent[0] != 2*time.Millisecond {
		t.Fatalf("Recent() kept %d samples from %v, want %d from 2ms", len(recent), recent[0], DefaultLatencyWindow)
	}
}

func TestMultiHook(t *testing.T) {
	hook1 := &CountingHook{}
	hook2 := &CountingHook{}

	multi := NewMultiHook(hook1, hook2)

	req, _ := http.NewRequest("GET", "http://example.com", nil)

	multi.OnRequest(req)
	unexpected := hook1.Requests.Load() != 1 || hook2.Requests.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive request")
	}

	multi.OnResponse(req, nil, time.Second, nil)
	unexpected = hook1.Responses.Load() != 1 || hook2.Responses.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive response")
	}

	multi.OnAttempt(req, 1, nil, time.Second, nil)
	unexpected = hook1.Attempts.Load() != 1 || hook2.Attempts.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive the attempt")
	}

	multi.OnRetry(req, 1, retry.CauseStatus, nil)
	unexpected = hook1.Retries.Load() != 1 || hook2.Retries.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive retry")
	}

	multi.OnCacheHit(req, true)
	unexpected = hook1.CacheHits.Load() != 1 || hook2.CacheHits.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive cache hit")
	}

	multi.OnCacheMiss(req)
	unexpected = hook1.CacheMisses.Load() != 1 || hook2.CacheMisses.Load() != 1
	if unexpected {
		t.Error("expected both hooks to receive cache miss")
	}

	multi.OnCircuitStateChange(origin.Origin{}, breaker.StateClosed, breaker.StateOpen)
	multi.OnLimiterBlocked(req)
	multi.OnRateLimited(req)
	multi.OnRateWait(req, time.Second)
	multi.OnHedge(req, 2)
	multi.OnHedgeWon(req, 2)
	multi.OnRetryBudgetExhausted(req)
	multi.OnHedgeBudgetExhausted(req)
	for i, hook := range []*CountingHook{hook1, hook2} {
		unexpected = hook.CircuitStateChanges.Load() != 1 || hook.LimiterBlocked.Load() != 1 || hook.RateLimited.Load() != 1
		if unexpected {
			t.Errorf("hook %d: state changes=%d blocked=%d rate limited=%d, want 1 each",
				i, hook.CircuitStateChanges.Load(), hook.LimiterBlocked.Load(), hook.RateLimited.Load())
		}
		rateWaits := hook.RateWaits.Load()
		if rateWaits != 1 {
			t.Errorf("hook %d: rate waits=%d, want 1", i, rateWaits)
		}
		unexpected = hook.Hedges.Load() != 1 || hook.HedgeWins.Load() != 1
		if unexpected {
			t.Errorf("hook %d: hedges=%d hedge wins=%d, want 1 each", i, hook.Hedges.Load(), hook.HedgeWins.Load())
		}
		unexpected = hook.RetryBudgetExhausted.Load() != 1 || hook.HedgeBudgetExhausted.Load() != 1
		if unexpected {
			t.Errorf("hook %d: retries refused=%d hedges refused=%d, want 1 each",
				i, hook.RetryBudgetExhausted.Load(), hook.HedgeBudgetExhausted.Load())
		}
	}
}

func TestMetricsTransportAcceptsNilHook(t *testing.T) {
	base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		response := httpxtest.Reply(http.StatusOK, "ok")
		return response, nil
	})
	transport := httpxtest.Must(New(base, nil))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip with a nil hook: %v", err)
	}
	_ = resp.Body.Close()
}
