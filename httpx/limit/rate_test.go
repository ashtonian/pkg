//go:build unit

package limit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestRateLimitIsPerOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(p, 1, 1, WithRateHook(hook)))

		err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		err = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a's bucket is empty, got %v", err)
		}
		refused := hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want the one request refused", refused)
		}
		count := p.Count("a.example.com")
		if count != 1 {
			t.Errorf("a limited request must not reach the origin, sent %d", p.Count("a.example.com"))
		}
		err = httpxtest.Send(t, rl, httpxtest.OriginB+"/x")
		if err != nil {
			t.Fatalf("b has its own bucket, got %v", err)
		}

		time.Sleep(time.Second)
		err = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatalf("a's bucket refills at 1 rps, got %v", err)
		}
		refused = hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want none for a request that was sent", refused)
		}
	})
}

func TestRateLimitWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(p, 1, 1, WithWait(), WithRateHook(hook)))
		_ = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")

		start := time.Now()
		err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		waited := time.Since(start)
		if waited != time.Second {
			t.Fatalf("waited %s, want the 1s refill", waited)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start = time.Now()
		err = <-httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a wait longer than the deadline fails as rate limited, got %v", err)
		}
		elapsed := time.Since(start)
		if elapsed != 0 {
			t.Fatal("a wait that cannot fit the deadline must fail at once")
		}

		ctx, cancelNow := context.WithCancel(context.Background())
		res := httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		cancelNow()
		err = <-res
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled wait returns the cancellation, got %v", err)
		}
		// The wait that could not fit its deadline was refused. The one that
		// was served and the one its caller cancelled were not.
		refused := hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want 1", refused)
		}
		// The served request and the cancelled one each waited for the refill.
		waits := hook.RateWaits()
		want := []time.Duration{time.Second, time.Second}
		if !slices.Equal(waits, want) {
			t.Errorf("waits reported = %v, want %v", waits, want)
		}
	})
}

// A request that waits for a token reports the wait once, with its length.
// One that finds a token free, one refused and one whose context has ended
// report none, and the last two take no token.
func TestRateLimitWaitReportsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(p, 1, 1, WithWait(), WithRateHook(hook)))

		err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		waits := hook.RateWaits()
		if len(waits) != 0 {
			t.Fatalf("a request that found a token free reported waits %v", waits)
		}

		err = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		waits = hook.RateWaits()
		want := []time.Duration{time.Second}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits reported = %v, want the one 1s refill", waits)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		err = <-httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a wait longer than the deadline fails as rate limited, got %v", err)
		}
		ended, end := context.WithCancel(context.Background())
		end()
		err = <-httpxtest.SendAsync(ended, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a request whose context has ended returns that, got %v", err)
		}
		waits = hook.RateWaits()
		if !slices.Equal(waits, want) {
			t.Fatalf("waits reported = %v, want none for a refused request or an ended context", waits)
		}
		refused := hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want the one whose wait passed its deadline", refused)
		}

		err = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		waits = hook.RateWaits()
		want = []time.Duration{time.Second, time.Second}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits reported = %v, want %v: a refused request and an ended context take no token", waits, want)
		}
	})
}

// A request whose caller stops waiting gives its token back: the next
// request waits for the same refill, not for the one after it.
func TestRateLimitCancelledWaitReturnsItsToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(p, 1, 1, WithWait(), WithRateHook(hook)))
		_ = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")

		ctx, cancel := context.WithCancel(context.Background())
		cancelled := httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		cancel()
		err := <-cancelled
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled wait returns the cancellation, got %v", err)
		}

		err = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		waits := hook.RateWaits()
		want := []time.Duration{time.Second, time.Second}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits reported = %v, want %v", waits, want)
		}
	})
}

// Requests refused while another waits leave the bucket as they found it,
// however many arrive at once.
func TestRateLimitRefusalsTakeNoToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(p, 1, 1, WithWait(), WithRateHook(hook)))
		_ = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		waiting := httpxtest.SendAsync(context.Background(), rl, httpxtest.OriginA+"/x")
		synctest.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		refusals := make([]<-chan error, 50)
		for i := range refusals {
			refusals[i] = httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		}
		for _, refusal := range refusals {
			err := <-refusal
			if !errors.Is(err, ErrRateLimited) {
				t.Fatalf("a wait longer than the deadline fails as rate limited, got %v", err)
			}
		}

		err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		err = <-waiting
		if err != nil {
			t.Fatal(err)
		}
		// The waiting request has the first refill, so the last one waits
		// for the second.
		waits := hook.RateWaits()
		want := []time.Duration{time.Second, 2 * time.Second}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits reported = %v, want %v", waits, want)
		}
	})
}

func TestRateLimitBoundsBuckets(t *testing.T) {
	p := httpxtest.NewPathUpstream()
	rl := httpxtest.Must(NewRate(p, 1, 1, WithMaxBuckets(1)))
	_ = httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
	_ = httpxtest.Send(t, rl, httpxtest.OriginB+"/x") // a's bucket is dropped
	n := rl.buckets.Len()
	if n != 1 {
		t.Fatalf("buckets = %d, want 1", n)
	}
	err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
	if err != nil {
		t.Fatalf("a dropped origin starts with a full bucket, got %v", err)
	}
}

// sentAt sends a request to origin A through rl and returns when, after start,
// up received it.
func sentAt(t *testing.T, rl *RateTransport, up *httpxtest.TimedUpstream) time.Duration {
	t.Helper()
	err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
	if err != nil {
		t.Fatal(err)
	}
	times := up.AttemptTimes()
	last := times[len(times)-1]
	return last
}

// answersAfter is up with each answer coming back delay after its request
// arrived, so that a test can have requests out or waiting when it does.
func answersAfter(up http.RoundTripper, delay time.Duration) http.RoundTripper {
	delayed := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := up.RoundTrip(r)
		time.Sleep(delay)
		return resp, err
	})
	return delayed
}

// A 429 closes its origin's bucket for every caller: those already waiting for
// a token and those that come later. After the pause they leave at the
// bucket's rate. Another origin is not held back.
func TestServerPauseHoldsEveryCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		slow := answersAfter(up, 500*time.Millisecond)
		rl := httpxtest.Must(NewRate(slow, 1, 1, WithWait(), WithServerPause(time.Minute)))

		var results []<-chan error
		send := func(n int) {
			for range n {
				results = append(results, httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x"))
				synctest.Wait()
			}
		}
		send(4) // one is sent, three wait for tokens at 1s, 2s and 3s
		time.Sleep(10 * time.Second)
		send(2)

		err := httpxtest.Send(t, rl, httpxtest.OriginB+"/x")
		if err != nil {
			t.Fatalf("another origin has its own bucket, got %v", err)
		}
		for _, result := range results {
			err = <-result
			if err != nil {
				t.Fatal(err)
			}
		}
		// The 429 arrives after 500ms and asks for 60s.
		const end = 60*time.Second + 500*time.Millisecond
		want := []time.Duration{
			0, 10 * time.Second,
			end, end + time.Second, end + 2*time.Second, end + 3*time.Second, end + 4*time.Second,
		}
		got := up.AttemptTimes()
		if !slices.Equal(got, want) {
			t.Fatalf("requests arrived at %v, want %v", got, want)
		}
	})
}

// The pause is as long as Retry-After asks, in either form, and the fallback
// where the header names none. Only a 429 sets one, and only with the option.
func TestServerPauseLength(t *testing.T) {
	const fallback = 30 * time.Second
	paused := []RateOption{WithServerPause(fallback)}
	inHTTPDate := func(d time.Duration) string {
		date := time.Now().Add(d).UTC().Format(http.TimeFormat)
		return date
	}
	seconds := func(value string) func() httpxtest.TimedReply {
		reply := func() httpxtest.TimedReply {
			r := httpxtest.RetryAfterReply(429, value)
			return r
		}
		return reply
	}
	tests := []struct {
		name  string
		opts  []RateOption
		reply func() httpxtest.TimedReply
		want  time.Duration
	}{
		{name: "seconds", opts: paused, reply: seconds("60"), want: time.Minute},
		{name: "date", opts: paused, reply: func() httpxtest.TimedReply {
			r := httpxtest.RetryAfterReply(429, inHTTPDate(90*time.Second))
			return r
		}, want: 90 * time.Second},
		{name: "zero", opts: paused, reply: seconds("0")},
		{name: "date in the past", opts: paused, reply: func() httpxtest.TimedReply {
			r := httpxtest.RetryAfterReply(429, inHTTPDate(-time.Hour))
			return r
		}},
		{name: "missing", opts: paused, reply: func() httpxtest.TimedReply {
			r := httpxtest.StatusReply(429)
			return r
		}, want: fallback},
		{name: "unreadable", opts: paused, reply: seconds("soon"), want: fallback},
		{name: "negative", opts: paused, reply: seconds("-5"), want: fallback},
		{name: "missing with no fallback", opts: []RateOption{WithServerPause(0)}, reply: func() httpxtest.TimedReply {
			r := httpxtest.StatusReply(429)
			return r
		}},
		{name: "503", opts: paused, reply: func() httpxtest.TimedReply {
			r := httpxtest.RetryAfterReply(503, "60")
			return r
		}},
		{name: "without the option", reply: seconds("60")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := httpxtest.NewTimedUpstream(tt.reply(), httpxtest.StatusReply(200))
				opts := append([]RateOption{WithWait()}, tt.opts...)
				rl := httpxtest.Must(NewRate(up, 100, 100, opts...))
				first := sentAt(t, rl, up)
				if first != 0 {
					t.Fatalf("the first request arrived at %s, want 0s", first)
				}
				second := sentAt(t, rl, up)
				if second != tt.want {
					t.Fatalf("the next request arrived at %s, want %s", second, tt.want)
				}
			})
		})
	}
}

// Without WithWait a request inside the pause is refused, whatever tokens the
// bucket holds, and one after it is sent.
func TestServerPauseRefusesWithoutWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(up, 100, 100, WithServerPause(0), WithRateHook(hook)))
		sentAt(t, rl, up)

		time.Sleep(59 * time.Second)
		err := httpxtest.Send(t, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a request inside the pause must be refused, got %v", err)
		}
		message := err.Error()
		if !strings.Contains(message, "ends in 1s") {
			t.Errorf("error = %q, want how long the pause still runs", err)
		}
		refused := hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want 1", refused)
		}

		time.Sleep(time.Second)
		at := sentAt(t, rl, up)
		if at != time.Minute {
			t.Fatalf("the next request arrived at %s, want the pause's end", at)
		}
	})
}

// A request whose deadline comes before the pause ends is refused at once. One
// that was already waiting is refused when its token comes inside the pause.
// Neither costs the origin a token.
func TestServerPausePastTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		slow := answersAfter(up, 500*time.Millisecond)
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(slow, 1, 1, WithWait(), WithServerPause(0), WithRateHook(hook)))
		start := time.Now()
		first := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
		synctest.Wait()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		err := <-httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a request paused past its deadline must be refused, got %v", err)
		}
		elapsed := time.Since(start)
		if elapsed != time.Second {
			t.Errorf("the waiting request was refused after %s, want when its token came at 1s", elapsed)
		}
		err = <-httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a request inside the pause must be refused, got %v", err)
		}
		elapsed = time.Since(start)
		if elapsed != time.Second {
			t.Errorf("the new request was refused after %s, want at once", elapsed-time.Second)
		}
		refused := hook.RateLimited.Load()
		if refused != 2 {
			t.Errorf("%d refusals reported, want 2", refused)
		}
		err = <-first
		if err != nil {
			t.Fatal(err)
		}

		at := sentAt(t, rl, up)
		want := 60*time.Second + 500*time.Millisecond
		if at != want {
			t.Fatalf("the next request arrived at %s, want the pause's end at %s", at, want)
		}
	})
}

// A later 429 can lengthen the pause and never shortens it.
func TestServerPauseNeverEndsEarlier(t *testing.T) {
	tests := []struct {
		name          string
		first, second string
	}{
		{name: "longer first", first: "60", second: "5"},
		{name: "longer second", first: "5", second: "60"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, tt.first),
					httpxtest.RetryAfterReply(429, tt.second), httpxtest.StatusReply(200))
				slow := answersAfter(up, time.Second)
				rl := httpxtest.Must(NewRate(slow, 100, 100, WithWait(), WithServerPause(0)))
				// Both are out before the first 429 comes back.
				first := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
				synctest.Wait()
				second := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
				for _, result := range []<-chan error{first, second} {
					err := <-result
					if err != nil {
						t.Fatal(err)
					}
				}
				at := sentAt(t, rl, up)
				if at != 61*time.Second {
					t.Fatalf("the next request arrived at %s, want the longer pause's end at 61s", at)
				}
			})
		})
	}
}

// A request held for its token when the pause begins reports the time the
// pause adds, so that its reports sum to how long it was held.
func TestServerPauseReportsTheAddedWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		slow := answersAfter(up, 500*time.Millisecond)
		hook := &limitEvents{}
		rl := httpxtest.Must(NewRate(slow, 1, 1, WithWait(), WithServerPause(0), WithRateHook(hook)))
		first := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		at := sentAt(t, rl, up)
		err := <-first
		if err != nil {
			t.Fatal(err)
		}
		waits := hook.RateWaits()
		want := []time.Duration{time.Second, 59*time.Second + 500*time.Millisecond}
		if !slices.Equal(waits, want) {
			t.Errorf("waits reported = %v, want %v", waits, want)
		}
		if at != want[0]+want[1] {
			t.Errorf("the request was held for %s, want the sum of its reports", at)
		}
	})
}

// A request that stops waiting inside the pause gives its token back: the next
// one leaves when the pause ends, not a refill later.
func TestServerPauseCancelledWaitReturnsItsToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		rl := httpxtest.Must(NewRate(up, 1, 1, WithWait(), WithServerPause(0)))
		sentAt(t, rl, up)

		waiting := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancelled := httpxtest.SendAsync(ctx, rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		time.Sleep(10 * time.Second)
		cancel()
		err := <-cancelled
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled wait returns the cancellation, got %v", err)
		}

		at := sentAt(t, rl, up)
		err = <-waiting
		if err != nil {
			t.Fatal(err)
		}
		if at != 61*time.Second {
			t.Fatalf("the next request arrived at %s, want one refill after the request ahead of it, at 61s", at)
		}
	})
}

// A 429 pauses its origin even when the bucket its request took a token from
// was dropped while the request was out.
func TestServerPauseOutlivesADroppedBucket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(429, "60"), httpxtest.StatusReply(200))
		slow := answersAfter(up, time.Second)
		rl := httpxtest.Must(NewRate(slow, 100, 100, WithWait(), WithServerPause(0), WithMaxBuckets(1)))
		first := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginA+"/x")
		synctest.Wait()
		other := httpxtest.SendAsync(t.Context(), rl, httpxtest.OriginB+"/x") // a's bucket is dropped
		for _, result := range []<-chan error{first, other} {
			err := <-result
			if err != nil {
				t.Fatal(err)
			}
		}
		at := sentAt(t, rl, up)
		if at != 61*time.Second {
			t.Fatalf("the next request arrived at %s, want the pause's end at 61s", at)
		}
	})
}
