//go:build unit

package retry

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// Accepted numeric configuration and header values never wrap around: the
// largest backoff stays at its cap, and a delay too large for a Duration
// saturates instead of being ignored.
func TestBackoffBoundsSaturate(t *testing.T) {
	t.Run("largest duration cap", func(t *testing.T) {
		// Large durations lose precision as float64; return the exact
		// integer cap instead of a rounded or negative delay.
		for _, limit := range []time.Duration{math.MaxInt64, math.MaxInt64 - 512} {
			rt := httpxtest.Must(New(http.DefaultTransport, WithBackoff(time.Second, limit, math.MaxFloat64), WithJitter(0)))
			got := rt.exponential(2)
			if got != limit {
				t.Errorf("max wait %d: backoff = %d, want %d", limit, got, limit)
			}
		}
	})
	t.Run("huge finite multiplier", func(t *testing.T) {
		rt := httpxtest.Must(New(http.DefaultTransport, WithBackoff(time.Nanosecond, time.Second, math.MaxFloat64), WithJitter(0.1)))
		for attempt := 2; attempt <= 4; attempt++ {
			d := rt.exponential(attempt)
			if d <= 0 || d > time.Second {
				t.Errorf("attempt %d backoff = %s, want within (0, 1s]", attempt, d)
			}
		}
	})
	t.Run("Retry-After beyond int64", func(t *testing.T) {
		resp := &http.Response{Header: http.Header{"Retry-After": {"9223372036854775808"}}}
		d, retryAfterOK := retryAfter(resp)
		if !retryAfterOK || d != time.Duration(math.MaxInt64) {
			t.Errorf("retryAfter = (%s, %v), want the longest Duration", d, retryAfterOK)
		}
	})
	t.Run("jitter on the longest Retry-After", func(t *testing.T) {
		longest := time.Duration(math.MaxInt64)
		for _, asked := range []time.Duration{longest, longest - 1, longest / 2, longest/2 + 1} {
			for range 100 {
				d := addJitter(asked, 1)
				if d < asked {
					t.Fatalf("addJitter(%d) = %d, want no less than was asked", asked, d)
				}
			}
		}
	})
}

// getThrough performs a GET through rt and returns the status of its
// response.
func getThrough(t *testing.T, rt http.RoundTripper) int {
	t.Helper()
	resp, err := rt.RoundTrip(httpxtest.NewGet(t, "https://api.example.com/x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// Each retry waits exactly its backoff: the initial wait, multiplied per
// attempt and capped at the max wait, or what the server's Retry-After asks
// for, as delay-seconds or an HTTP-date, when that is longer.
func TestRetryWaitsItsBackoff(t *testing.T) {
	tests := []struct {
		name     string
		backoff  [2]time.Duration // initial, max
		attempts int
		replies  func() []httpxtest.TimedReply
		want     []time.Duration
		status   int
	}{
		{
			name: "doubles from the initial wait", backoff: [2]time.Duration{100 * time.Millisecond, 10 * time.Second}, attempts: 4,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.StatusReply(503), httpxtest.StatusReply(503), httpxtest.StatusReply(503), httpxtest.StatusReply(200)}
				return replies
			},
			want: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 700 * time.Millisecond}, status: 200,
		},
		{
			name: "capped at the max wait", backoff: [2]time.Duration{time.Second, 3 * time.Second}, attempts: 5,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.StatusReply(503)}
				return replies
			},
			want: []time.Duration{0, time.Second, 3 * time.Second, 6 * time.Second, 9 * time.Second}, status: 503,
		},
		{
			name: "Retry-After seconds", backoff: [2]time.Duration{time.Millisecond, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(429, "2"), httpxtest.StatusReply(200)}
				return replies
			},
			want: []time.Duration{0, 2 * time.Second}, status: 200,
		},
		{
			name: "Retry-After date", backoff: [2]time.Duration{time.Millisecond, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(503, time.Now().Add(5*time.Second).UTC().Format(http.TimeFormat)), httpxtest.StatusReply(200)}
				return replies
			},
			want: []time.Duration{0, 5 * time.Second}, status: 200,
		},
		{
			name: "Retry-After zero", backoff: [2]time.Duration{200 * time.Millisecond, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(429, "0")}
				return replies
			},
			want: []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond}, status: 429,
		},
		{
			name: "Retry-After negative", backoff: [2]time.Duration{200 * time.Millisecond, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(429, "-5")}
				return replies
			},
			want: []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond}, status: 429,
		},
		{
			name: "Retry-After date in the past", backoff: [2]time.Duration{200 * time.Millisecond, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(503, time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))}
				return replies
			},
			want: []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond}, status: 503,
		},
		{
			name: "Retry-After shorter than the backoff", backoff: [2]time.Duration{3 * time.Second, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(503, "1"), httpxtest.StatusReply(200)}
				return replies
			},
			want: []time.Duration{0, 3 * time.Second}, status: 200,
		},
		{
			name: "Retry-After unreadable", backoff: [2]time.Duration{time.Second, 10 * time.Second}, attempts: 3,
			replies: func() []httpxtest.TimedReply {
				replies := []httpxtest.TimedReply{httpxtest.RetryAfterReply(503, "soon"), httpxtest.StatusReply(200)}
				return replies
			},
			want: []time.Duration{0, time.Second}, status: 200,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := httpxtest.NewTimedUpstream(tt.replies()...)
				rt := httpxtest.Must(New(up, WithMaxAttempts(tt.attempts), WithJitter(0),
					WithBackoff(tt.backoff[0], tt.backoff[1], 2)))
				status := getThrough(t, rt)
				if status != tt.status {
					t.Errorf("status = %d, want %d", status, tt.status)
				}
				got := up.AttemptTimes()
				if !slices.Equal(got, tt.want) {
					t.Errorf("attempts at %v, want %v", got, tt.want)
				}
			})
		})
	}
}

// Jitter moves each wait within its fraction of the nominal backoff, and
// does move it.
func TestRetryJitterStaysWithinItsRange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const jitter = 0.5
		up := httpxtest.NewTimedUpstream(httpxtest.StatusReply(503))
		rt := httpxtest.Must(New(up, WithMaxAttempts(8), WithJitter(jitter),
			WithBackoff(100*time.Millisecond, time.Hour, 2)))
		getThrough(t, rt)

		at := up.AttemptTimes()
		if len(at) != 8 {
			t.Fatalf("%d attempts, want 8", len(at))
		}
		moved := false
		for i := 1; i < len(at); i++ {
			nominal := 100 * time.Millisecond << (i - 1)
			wait := at[i] - at[i-1]
			lo, hi := time.Duration(float64(nominal)*(1-jitter)), time.Duration(float64(nominal)*(1+jitter))
			if wait < lo || wait > hi {
				t.Errorf("wait %d = %v, want within [%v, %v]", i, wait, lo, hi)
			}
			moved = moved || wait != nominal
		}
		if !moved {
			t.Error("every wait was its nominal backoff: jitter had no effect")
		}
	})
}

// Jitter only lengthens the wait a server asks for: clients it answered
// together come back spread out, and none before the time it named. The max wait
// bounds what the server asks, not the jitter on top.
func TestRetryJitterOnlyAddsToRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const asked = 2 * time.Second
		waits := map[time.Duration]bool{}
		for range 50 {
			up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(503, "2"), httpxtest.StatusReply(200))
			rt := httpxtest.Must(New(up, WithJitter(0.5), WithBackoff(time.Millisecond, asked, 2)))
			_, _, err := httpxtest.GetBody(t.Context(), &http.Client{Transport: rt}, httpxtest.ExampleURL)
			if err != nil {
				t.Fatal(err)
			}
			at := up.AttemptTimes()
			if len(at) != 2 {
				t.Fatalf("%d attempts, want 2: the jitter pushed the wait past the max", len(at))
			}
			wait := at[1]
			if wait < asked || wait > asked+asked/2 {
				t.Errorf("waited %v, want within [2s, 3s]", wait)
			}
			waits[wait] = true
		}
		if len(waits) < 2 {
			t.Error("every client waited the same time: jitter had no effect")
		}
	})
}

// Cancelling the request during a backoff ends the wait at once with the
// context's error, and no further attempt is sent.
func TestRetryBackoffEndsWithTheRequestContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.StatusReply(503))
		rt := httpxtest.Must(New(up, WithMaxAttempts(10), WithJitter(0),
			WithBackoff(100*time.Millisecond, time.Second, 2)))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(50*time.Millisecond, cancel)

		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		elapsed := time.Since(start)
		if elapsed != 50*time.Millisecond {
			t.Errorf("returned %v after the start, want the 50ms the cancel came at", elapsed)
		}
		n := len(up.AttemptTimes())
		if n != 1 {
			t.Errorf("%d attempts, want 1", n)
		}
	})
}

// Which responses are retried: the default statuses, or those WithRetryOn or
// WithRetryIf name; never a client error by default. Each retry is reported
// to the hook, and the last response comes back once attempts run out.
func TestRetryConditions(t *testing.T) {
	retry409 := func(resp *http.Response, err error) bool {
		retry409 := err == nil && resp.StatusCode == http.StatusConflict
		return retry409
	}
	tests := []struct {
		name     string
		opts     []Option
		replies  []httpxtest.TimedReply
		attempts int
		status   int
	}{
		{"success is not retried", nil, []httpxtest.TimedReply{httpxtest.StatusReply(200)}, 1, 200},
		{"503 is retried", nil, []httpxtest.TimedReply{httpxtest.StatusReply(503), httpxtest.StatusReply(503), httpxtest.StatusReply(200)}, 3, 200},
		{"502, 504 and 429 are retried", nil, []httpxtest.TimedReply{httpxtest.StatusReply(502), httpxtest.StatusReply(504), httpxtest.StatusReply(429), httpxtest.StatusReply(200)}, 4, 200},
		{"400 is not retried", nil, []httpxtest.TimedReply{httpxtest.StatusReply(400)}, 1, 400},
		{"attempts run out", nil, []httpxtest.TimedReply{httpxtest.StatusReply(503)}, 4, 503},
		{"WithRetryOn", []Option{WithRetryOn(http.StatusConflict)}, []httpxtest.TimedReply{httpxtest.StatusReply(409), httpxtest.StatusReply(200)}, 2, 200},
		{"WithRetryIf", []Option{WithRetryIf(retry409)}, []httpxtest.TimedReply{httpxtest.StatusReply(409), httpxtest.StatusReply(409), httpxtest.StatusReply(200)}, 3, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hook := &retryEvents{}
				up := httpxtest.NewTimedUpstream(tt.replies...)
				opts := append([]Option{WithMaxAttempts(4), WithHook(hook)}, tt.opts...)
				status := getThrough(t, httpxtest.Must(New(up, opts...)))
				if status != tt.status {
					t.Errorf("status = %d, want %d", status, tt.status)
				}
				n := len(up.AttemptTimes())
				if n != tt.attempts {
					t.Errorf("%d attempts, want %d", n, tt.attempts)
				}
				got := hook.Retries.Load()
				if got != int64(tt.attempts-1) {
					t.Errorf("hook saw %d retries, want %d", got, tt.attempts-1)
				}
			})
		})
	}
}

// retryEvents counts what a Transport and a HedgingTransport report.
type retryEvents struct {
	Retries              atomic.Int64
	RetryBudgetExhausted atomic.Int64
	Hedges               atomic.Int64
	HedgeWins            atomic.Int64
	HedgeBudgetExhausted atomic.Int64
}

func (e *retryEvents) OnRetry(*http.Request, int, Cause, error) { e.Retries.Add(1) }

func (e *retryEvents) OnAttempt(*http.Request, int, *http.Response, time.Duration, error) {}

func (e *retryEvents) OnRetryBudgetExhausted(*http.Request) { e.RetryBudgetExhausted.Add(1) }

func (e *retryEvents) OnHedge(*http.Request, int) { e.Hedges.Add(1) }

func (e *retryEvents) OnHedgeWon(*http.Request, int) { e.HedgeWins.Add(1) }

func (e *retryEvents) OnHedgeBudgetExhausted(*http.Request) { e.HedgeBudgetExhausted.Add(1) }
