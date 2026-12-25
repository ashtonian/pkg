//go:build unit

package httpx

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Every network attempt spends the client's budgets: one rate token admits
// one attempt, not a retry series, and a concurrency cap of one holds a
// hedge back.
func TestClientBudgetsCountNetworkAttempts(t *testing.T) {
	t.Run("rate limit and retry", func(t *testing.T) {
		up := &scriptedUpstream{statuses: []int{503, 503, 200}}
		c := must(NewClient(WithTransport(up), WithRateLimit(0.001, 1),
			WithRetry(WithMaxAttempts(3), WithBackoff(time.Nanosecond, time.Nanosecond, 1))))
		resp, err := c.Get("https://example.test")
		if err == nil {
			resp.Body.Close()
		}
		unexpected := !errors.Is(err, ErrRateLimited) || up.attempts() != 1
		if unexpected {
			t.Fatalf("attempts=%d err=%v: a retry must spend a token or fail for want of one", up.attempts(), err)
		}
	})
	t.Run("limiter and hedging", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var active, peak atomic.Int32
			up := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				select {
				case <-time.After(time.Second):
					response := &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}
					return response, nil
				case <-r.Context().Done():
					err := r.Context().Err()
					return nil, err
				}
			})
			c := must(NewClient(WithTransport(up), WithLimiter(1), WithHedging(time.Millisecond)))
			resp, err := c.Get("https://example.test")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			synctest.Wait()
			n := peak.Load()
			if n > 1 {
				t.Fatalf("WithLimiter(1) let %d attempts run at once", peak.Load())
			}
		})
	})
}

// The cache answers from outside the breaker: an open breaker does not stop a
// fresh hit.
func TestClientCacheServesWhileTheBreakerIsOpen(t *testing.T) {
	var calls atomic.Int32
	up := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		callCount := calls.Add(1)
		if callCount == 1 {
			h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}, "Cache-Control": {"max-age=60"}}
			response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("cached")), Request: r}
			return response, nil
		}
		response := &http.Response{StatusCode: 503, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})
	c := must(NewClient(WithTransport(up), WithCache(nil), WithCircuitBreaker(WithFailureThreshold(1))))
	read := func(url string) (int, string) {
		resp, err := c.Get(url)
		if err != nil {
			msg := err.Error()
			return 0, msg
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		s := string(b)
		return resp.StatusCode, s
	}
	read("https://example.test/a")     // stored
	read("https://example.test/other") // 503 opens the breaker
	n, _ := read("https://example.test/other")
	if n == 503 {
		t.Fatal("setup: the breaker should be open")
	}
	count, body := read("https://example.test/a")
	if count != 200 || body != "cached" {
		t.Fatalf("a fresh hit behind an open breaker = (%d, %q)", count, body)
	}
}

// A request deposits once in a client's budget, whichever of its retry and
// hedging layers hold it. A ratio of 1 makes the request worth exactly one
// retry or hedge.
func TestClientBudgetCountsARequestOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := must(NewRetryBudget(1, 0))
		hook := &CountingHook{}
		upstream := &scriptedUpstream{statuses: []int{http.StatusServiceUnavailable}}
		client := must(NewClient(
			WithTransport(upstream),
			WithRetry(),
			WithHedging(time.Minute),
			WithBudget(budget),
			WithMetrics(hook),
		))

		req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, itemsURL, nil))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}

		retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.attempts()
		if retries != 1 || refused != 1 || sent != 2 {
			t.Errorf("retries=%d refused=%d attempts=%d, want 1, 1 and 2", retries, refused, sent)
		}
	})
}
