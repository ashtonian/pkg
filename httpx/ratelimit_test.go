//go:build unit

package httpx

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRateLimitIsPerOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPathOrigin()
		hook := &CountingHook{}
		rl := must(NewRateLimitTransport(p, 1, 1, WithRateLimitHook(hook)))

		err := send(t, rl, originA+"/x")
		if err != nil {
			t.Fatal(err)
		}
		err = send(t, rl, originA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a's bucket is empty, got %v", err)
		}
		refused := hook.RateLimited.Load()
		if refused != 1 {
			t.Errorf("%d refusals reported, want the one request refused", refused)
		}
		count := p.count("a.example.com")
		if count != 1 {
			t.Errorf("a limited request must not reach the origin, sent %d", p.count("a.example.com"))
		}
		err = send(t, rl, originB+"/x")
		if err != nil {
			t.Fatalf("b has its own bucket, got %v", err)
		}

		time.Sleep(time.Second)
		err = send(t, rl, originA+"/x")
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
		p := newPathOrigin()
		hook := &CountingHook{}
		rl := must(NewRateLimitTransport(p, 1, 1, WithWait(), WithRateLimitHook(hook)))
		send(t, rl, originA+"/x")

		start := time.Now()
		err := send(t, rl, originA+"/x")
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
		err = <-sendAsync(ctx, rl, originA+"/x")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("a wait longer than the deadline fails as rate limited, got %v", err)
		}
		elapsed := time.Since(start)
		if elapsed != 0 {
			t.Fatal("a wait that cannot fit the deadline must fail at once")
		}

		ctx, cancelNow := context.WithCancel(context.Background())
		res := sendAsync(ctx, rl, originA+"/x")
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
	p := newPathOrigin()
	rl := must(NewRateLimitTransport(p, 1, 1, WithMaxBuckets(1)))
	send(t, rl, originA+"/x")
	send(t, rl, originB+"/x") // a's bucket is dropped
	n := rl.buckets.len()
	if n != 1 {
		t.Fatalf("buckets = %d, want 1", n)
	}
	err := send(t, rl, originA+"/x")
	if err != nil {
		t.Fatalf("a dropped origin starts with a full bucket, got %v", err)
	}
}
