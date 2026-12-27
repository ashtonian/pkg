//go:build unit

package limit

import (
	"context"
	"errors"
	"slices"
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
