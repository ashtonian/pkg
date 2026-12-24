//go:build unit

package httpx

import (
	"errors"
	"io"
	"math"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const (
	budgetHostA = "a.example.com"
	budgetHostB = "b.example.com"
)

// budgetClock is the clock a test moves a budget's window with.
type budgetClock struct {
	mu  sync.Mutex
	now time.Time
}

func newBudgetClock() *budgetClock {
	clock := &budgetClock{now: time.Unix(1_700_000_000, 0)}
	return clock
}

func (c *budgetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *budgetClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// budgetUpstream answers every attempt with its host's status, 503 unless
// set, after latency, and counts the attempts per host.
type budgetUpstream struct {
	latency time.Duration

	mu       sync.Mutex
	statuses map[string]int
	attempts map[string]int
}

func newBudgetUpstream(latency time.Duration) *budgetUpstream {
	upstream := &budgetUpstream{latency: latency, statuses: map[string]int{}, attempts: map[string]int{}}
	return upstream
}

func (u *budgetUpstream) answer(host string, status int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.statuses[host] = status
}

func (u *budgetUpstream) sent(host string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	sent := u.attempts[host]
	return sent
}

func (u *budgetUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	u.mu.Lock()
	u.attempts[r.URL.Host]++
	status, ok := u.statuses[r.URL.Host]
	u.mu.Unlock()
	if !ok {
		status = http.StatusServiceUnavailable
	}
	if u.latency > 0 {
		select {
		case <-time.After(u.latency):
		case <-r.Context().Done():
			err := r.Context().Err()
			return nil, err
		}
	}
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: r}
	return resp, nil
}

// budgetSend sends one bodiless request to host through rt and returns the
// status the caller gets.
func budgetSend(t *testing.T, rt http.RoundTripper, method, host string) (int, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "https://"+host+"/x", nil)
	if err != nil {
		return 0, err
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return 0, err
	}
	err = resp.Body.Close()
	return resp.StatusCode, err
}

// budgetGets sends n GETs to host, one after another, and fails the test on
// an error.
func budgetGets(t *testing.T, rt http.RoundTripper, host string, n int) {
	t.Helper()
	for range n {
		_, err := budgetSend(t, rt, http.MethodGet, host)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestNewRetryBudgetValidatesItsConfiguration(t *testing.T) {
	tests := []struct {
		name         string
		ratio        float64
		minPerSecond float64
		opts         []RetryBudgetOption
		valid        bool
	}{
		{name: "ratio and minimum", ratio: 0.2, minPerSecond: 10, valid: true},
		{name: "ratio alone", ratio: 0.2, valid: true},
		{name: "minimum alone", minPerSecond: 1, valid: true},
		{name: "smallest ratio", ratio: 0.001, valid: true},
		{name: "largest ratio", ratio: 1000, valid: true},
		{name: "one retry per window", minPerSecond: 0.1, valid: true},
		{name: "one retry per longer window", minPerSecond: 0.02, opts: []RetryBudgetOption{WithBudgetWindow(time.Minute)}, valid: true},
		{name: "neither", valid: false},
		{name: "negative ratio", ratio: -0.1, minPerSecond: 1, valid: false},
		{name: "ratio below the smallest", ratio: 0.0001, valid: false},
		{name: "ratio above the largest", ratio: 1001, valid: false},
		{name: "ratio not a number", ratio: math.NaN(), valid: false},
		{name: "negative minimum", ratio: 0.2, minPerSecond: -1, valid: false},
		{name: "minimum not a number", ratio: 0.2, minPerSecond: math.NaN(), valid: false},
		{name: "infinite minimum", ratio: 0.2, minPerSecond: math.Inf(1), valid: false},
		{name: "less than one retry per window", ratio: 0.2, minPerSecond: 0.01, valid: false},
		{name: "window under a second", ratio: 0.2, opts: []RetryBudgetOption{WithBudgetWindow(500 * time.Millisecond)}, valid: false},
		{name: "no origins", ratio: 0.2, opts: []RetryBudgetOption{WithBudgetMaxOrigins(0)}, valid: false},
		{name: "no clock", ratio: 0.2, opts: []RetryBudgetOption{WithBudgetClock(nil)}, valid: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			budget, err := NewRetryBudget(tt.ratio, tt.minPerSecond, tt.opts...)
			if tt.valid {
				if err != nil || budget == nil {
					t.Fatalf("got %v, %v", budget, err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidConfig) || budget != nil {
				t.Fatalf("got %v, %v, want ErrInvalidConfig", budget, err)
			}
		})
	}
}

// With every request failing and asking for two retries, the origin is sent
// the ratio's share of retries and no more.
func TestRetryBudgetCutsOffRetriesAtTheRatio(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		budget := must(NewRetryBudget(0.2, 0, WithBudgetClock(clock.Now)))
		hook := &CountingHook{}
		upstream := newBudgetUpstream(0)
		rt := must(NewRetryTransport(upstream, WithRetryBudget(budget), WithRetryHook(hook)))

		for range 100 {
			status, err := budgetSend(t, rt, http.MethodGet, budgetHostA)
			if err != nil || status != http.StatusServiceUnavailable {
				t.Fatalf("got %d, %v, want the failed attempt's 503", status, err)
			}
		}

		retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.sent(budgetHostA)
		if retries != 20 || refused != 100 || sent != 120 {
			t.Errorf("retries=%d refused=%d attempts=%d, want 20, 100 and 120", retries, refused, sent)
		}
	})
}

// The minimum allows retries whatever the traffic, and comes back as the
// retries it paid for leave the window.
func TestRetryBudgetMinimumRefillsWithTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		budget := must(NewRetryBudget(0, 1, WithBudgetClock(clock.Now)))
		hook := &CountingHook{}
		rt := must(NewRetryTransport(newBudgetUpstream(0), WithMaxAttempts(2), WithRetryBudget(budget), WithRetryHook(hook)))

		steps := []struct {
			name        string
			wait        time.Duration
			requests    int
			wantRetries int64
			wantRefused int64
		}{
			{name: "the minimum over one window", requests: 12, wantRetries: 10, wantRefused: 2},
			{name: "still inside the window", wait: 9 * time.Second, requests: 1, wantRetries: 10, wantRefused: 3},
			{name: "a window later", wait: time.Second, requests: 12, wantRetries: 20, wantRefused: 5},
		}
		for _, step := range steps {
			clock.Advance(step.wait)
			budgetGets(t, rt, budgetHostA, step.requests)
			retries, refused := hook.Retries.Load(), hook.RetryBudgetExhausted.Load()
			if retries != step.wantRetries || refused != step.wantRefused {
				t.Fatalf("%s: retries=%d refused=%d, want %d and %d", step.name, retries, refused, step.wantRetries, step.wantRefused)
			}
		}
	})
}

// Requests allow retries only while they are inside the window.
func TestRetryBudgetForgetsRequestsOlderThanTheWindow(t *testing.T) {
	tests := []struct {
		name        string
		wait        time.Duration
		wantRetried bool
	}{
		{name: "at once", wait: 0, wantRetried: true},
		{name: "inside the window", wait: 9 * time.Second, wantRetried: true},
		{name: "a window later", wait: 10 * time.Second, wantRetried: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock := newBudgetClock()
				budget := must(NewRetryBudget(0.2, 0, WithBudgetClock(clock.Now)))
				hook := &CountingHook{}
				upstream := newBudgetUpstream(0)
				rt := must(NewRetryTransport(upstream, WithMaxAttempts(2), WithRetryBudget(budget), WithRetryHook(hook)))

				// Four answered requests and the failing one make the five
				// that allow one retry.
				upstream.answer(budgetHostA, http.StatusOK)
				budgetGets(t, rt, budgetHostA, 4)
				clock.Advance(tt.wait)
				upstream.answer(budgetHostA, http.StatusServiceUnavailable)
				budgetGets(t, rt, budgetHostA, 1)

				retried := hook.Retries.Load() == 1
				if retried != tt.wantRetried {
					t.Errorf("retried=%t refused=%d, want retried=%t", retried, hook.RetryBudgetExhausted.Load(), tt.wantRetried)
				}
			})
		})
	}
}

// An origin that has spent its budget does not take the retries another
// origin's requests allow.
func TestRetryBudgetIsPerOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		budget := must(NewRetryBudget(0.2, 0, WithBudgetClock(clock.Now)))
		upstream := newBudgetUpstream(0)
		rt := must(NewRetryTransport(upstream, WithMaxAttempts(2), WithRetryBudget(budget)))

		budgetGets(t, rt, budgetHostA, 10)
		upstream.answer(budgetHostB, http.StatusOK)
		budgetGets(t, rt, budgetHostB, 4)
		upstream.answer(budgetHostB, http.StatusServiceUnavailable)
		budgetGets(t, rt, budgetHostB, 1)
		budgetGets(t, rt, budgetHostA, 1)

		sentA, sentB := upstream.sent(budgetHostA), upstream.sent(budgetHostB)
		// A: eleven requests and the two retries its first ten allow.
		// B: five requests and the retry they allow.
		if sentA != 13 || sentB != 6 {
			t.Errorf("attempts: a=%d b=%d, want 13 and 6", sentA, sentB)
		}
	})
}

// An origin dropped to keep within the bound starts again with its minimum.
func TestRetryBudgetBoundsItsOrigins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		budget := must(NewRetryBudget(0, 0.1, WithBudgetClock(clock.Now), WithBudgetMaxOrigins(1)))
		hook := &CountingHook{}
		rt := must(NewRetryTransport(newBudgetUpstream(0), WithMaxAttempts(2), WithRetryBudget(budget), WithRetryHook(hook)))

		steps := []struct {
			name        string
			host        string
			wantRetries int64
		}{
			{name: "a spends its one retry", host: budgetHostA, wantRetries: 1},
			{name: "a has none left", host: budgetHostA, wantRetries: 1},
			{name: "b takes a's place", host: budgetHostB, wantRetries: 2},
			{name: "a starts again", host: budgetHostA, wantRetries: 3},
		}
		for _, step := range steps {
			budgetGets(t, rt, step.host, 1)
			retries := hook.Retries.Load()
			if retries != step.wantRetries {
				t.Fatalf("%s: retries=%d, want %d", step.name, retries, step.wantRetries)
			}
		}
	})
}

// The budget is asked last: a retry that the replay rules, Retry-After or
// the attempt limit would stop spends nothing and is not reported as
// refused.
func TestRetryBudgetIsNotSpentOnARetryThatIsNotSent(t *testing.T) {
	tests := []struct {
		name        string
		maxAttempts int
		replies     []retryReply
		methods     []string
		wantSent    int
		wantRetries int64
		wantRefused int64
	}{
		{
			name: "a request that cannot be replayed", maxAttempts: 3,
			replies: []retryReply{status(503)}, methods: []string{http.MethodPost, http.MethodGet},
			wantSent: 3, wantRetries: 1, wantRefused: 1,
		},
		{
			name: "a Retry-After longer than the retry waits", maxAttempts: 3,
			replies: []retryReply{retryAfterReply(503, "3600"), status(503)}, methods: []string{http.MethodGet, http.MethodGet},
			wantSent: 3, wantRetries: 1, wantRefused: 1,
		},
		{
			name: "the last attempt", maxAttempts: 2,
			replies: []retryReply{status(503)}, methods: []string{http.MethodGet},
			wantSent: 2, wantRetries: 1, wantRefused: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock := newBudgetClock()
				// One retry a window.
				budget := must(NewRetryBudget(0, 0.1, WithBudgetClock(clock.Now)))
				hook := &CountingHook{}
				upstream := newTimedUpstream(tt.replies...)
				rt := must(NewRetryTransport(upstream, WithMaxAttempts(tt.maxAttempts), WithRetryBudget(budget), WithRetryHook(hook)))

				for _, method := range tt.methods {
					_, err := budgetSend(t, rt, method, budgetHostA)
					if err != nil {
						t.Fatal(err)
					}
				}

				times := upstream.attemptTimes()
				sent := len(times)
				retries, refused := hook.Retries.Load(), hook.RetryBudgetExhausted.Load()
				if sent != tt.wantSent || retries != tt.wantRetries || refused != tt.wantRefused {
					t.Errorf("attempts=%d retries=%d refused=%d, want %d, %d and %d",
						sent, retries, refused, tt.wantSent, tt.wantRetries, tt.wantRefused)
				}
			})
		})
	}
}

// A hedge the budget does not allow is not sent, and the call is answered
// by the attempt already out.
func TestHedgingBudgetStopsHedgesWhenItIsSpent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		// One hedge a window.
		budget := must(NewRetryBudget(0, 0.1, WithBudgetClock(clock.Now)))
		hook := &CountingHook{}
		upstream := newBudgetUpstream(time.Second)
		upstream.answer(budgetHostA, http.StatusOK)
		rt := must(NewHedgingTransport(upstream, 100*time.Millisecond, WithHedgingBudget(budget), WithHedgingHook(hook)))

		for range 2 {
			status, err := budgetSend(t, rt, http.MethodGet, budgetHostA)
			if err != nil || status != http.StatusOK {
				t.Fatalf("got %d, %v, want 200", status, err)
			}
		}
		synctest.Wait()

		hedges, refused, sent := hook.Hedges.Load(), hook.HedgeBudgetExhausted.Load(), upstream.sent(budgetHostA)
		if hedges != 1 || refused != 1 || sent != 3 {
			t.Errorf("hedges=%d refused=%d attempts=%d, want 1, 1 and 3", hedges, refused, sent)
		}
	})
}

// A request deposits once whichever layers hold the budget, and a retry or
// a hedge passing a layer beneath never deposits. A ratio of 1 makes each
// counted request worth exactly one retry or hedge.
func TestBudgetCountsARequestOnceAndItsResendsNever(t *testing.T) {
	t.Run("one budget in the retry and hedging layers of a client", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			clock := newBudgetClock()
			budget := must(NewRetryBudget(1, 0, WithBudgetClock(clock.Now)))
			hook := &CountingHook{}
			upstream := newBudgetUpstream(0)
			client := must(NewClient(
				WithTransport(upstream),
				WithRetry(),
				WithHedging(time.Minute),
				WithBudget(budget),
				WithMetrics(hook),
			))

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+budgetHostA+"/x", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}

			retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.sent(budgetHostA)
			if retries != 1 || refused != 1 || sent != 2 {
				t.Errorf("retries=%d refused=%d attempts=%d, want 1, 1 and 2", retries, refused, sent)
			}
		})
	})

	t.Run("a hedge passing a retry layer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			clock := newBudgetClock()
			budget := must(NewRetryBudget(1, 0, WithBudgetClock(clock.Now)))
			hook := &CountingHook{}
			upstream := newBudgetUpstream(time.Second)
			retry := must(NewRetryTransport(upstream,
				WithMaxAttempts(2),
				WithBackoff(500*time.Millisecond, 500*time.Millisecond, 2),
				WithRetryBudget(budget),
				WithRetryHook(hook),
			))
			rt := must(NewHedgingTransport(retry, 100*time.Millisecond))

			// The first attempt's retry spends what the request allows. The
			// hedge fails a moment later and finds nothing, which it would
			// not if it had been counted as a request.
			_, err := budgetSend(t, rt, http.MethodGet, budgetHostA)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()

			retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.sent(budgetHostA)
			if retries != 1 || refused != 1 || sent != 2 {
				t.Errorf("retries=%d refused=%d attempts=%d, want 1, 1 and 2", retries, refused, sent)
			}
		})
	})

	t.Run("a retry passing a hedging layer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			clock := newBudgetClock()
			budget := must(NewRetryBudget(1, 0, WithBudgetClock(clock.Now)))
			hook := &CountingHook{}
			upstream := newBudgetUpstream(time.Second)
			hedging := must(NewHedgingTransport(upstream, 100*time.Millisecond, WithHedgingBudget(budget), WithHedgingHook(hook)))
			rt := must(NewRetryTransport(hedging))

			// The request allows the one hedge its first attempt sends. The
			// two retries are not requests, so neither gets a hedge.
			_, err := budgetSend(t, rt, http.MethodGet, budgetHostA)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()

			hedges, refused, sent := hook.Hedges.Load(), hook.HedgeBudgetExhausted.Load(), upstream.sent(budgetHostA)
			if hedges != 1 || refused != 2 || sent != 4 {
				t.Errorf("hedges=%d refused=%d attempts=%d, want 1, 2 and 4", hedges, refused, sent)
			}
		})
	})
}

func TestClientBudgetNeedsRetryOrHedging(t *testing.T) {
	budget := must(NewRetryBudget(0.2, 10))
	client, err := NewClient(WithBudget(budget))
	if !errors.Is(err, ErrInvalidConfig) || client != nil {
		t.Fatalf("got %v, %v, want ErrInvalidConfig", client, err)
	}
}

// Concurrent requests share the budget without exceeding the ratio.
func TestRetryBudgetHoldsItsRatioUnderConcurrentRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newBudgetClock()
		budget := must(NewRetryBudget(0.2, 0, WithBudgetClock(clock.Now)))
		hook := &CountingHook{}
		upstream := newBudgetUpstream(0)
		rt := must(NewRetryTransport(upstream, WithMaxAttempts(2), WithRetryBudget(budget), WithRetryHook(hook)))

		const workers, perWorker = 8, 25
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for range perWorker {
					_, err := budgetSend(t, rt, http.MethodGet, budgetHostA)
					if err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()

		// Every request asks for one retry, so the last to ask finds every
		// deposit made: the 200 requests allow exactly 40.
		retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.sent(budgetHostA)
		if retries != 40 || refused != 160 || sent != 240 {
			t.Errorf("retries=%d refused=%d attempts=%d, want 40, 160 and 240", retries, refused, sent)
		}
	})
}
