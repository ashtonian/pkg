//go:build unit

package limit

import (
	"context"
	"errors"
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
