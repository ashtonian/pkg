//go:build unit

package httpx

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// slowUpstream holds every request for latency and counts how many it holds
// at once.
type slowUpstream struct {
	latency time.Duration
	active  atomic.Int32
	peak    atomic.Int32
}

func (u *slowUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	n := u.active.Add(1)
	defer u.active.Add(-1)
	for old := u.peak.Load(); old < n && !u.peak.CompareAndSwap(old, n); old = u.peak.Load() {
	}
	select {
	case <-time.After(u.latency):
		roundTrip := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
		return roundTrip, nil
	case <-r.Context().Done():
		err := r.Context().Err()
		return nil, err
	}
}

func limitedGet(ctx context.Context, rt http.RoundTripper) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
	resp, err := rt.RoundTrip(req)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func TestLimiterReportsItsSlots(t *testing.T) {
	lt := must(NewLimiterTransport(http.DefaultTransport, 5))
	unexpected := lt.Capacity() != 5 || lt.Available() != 5 || lt.InFlight() != 0
	if unexpected {
		t.Fatalf("capacity %d, available %d, in flight %d; want 5, 5, 0", lt.Capacity(), lt.Available(), lt.InFlight())
	}
}

// Ten requests through three slots run three at a time: they finish in four
// rounds of the upstream's latency, and every wait for a slot is reported.
func TestLimiterRunsAtMostItsCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := &slowUpstream{latency: 50 * time.Millisecond}
		hook := &limitEvents{}
		lt := must(NewLimiterTransport(up, 3, WithLimiterHook(hook)))

		start := time.Now()
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				err := limitedGet(context.Background(), lt)
				if err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()

		p := up.peak.Load()
		if p != 3 {
			t.Errorf("peak concurrency %d, want 3", p)
		}
		took := time.Since(start)
		if took != 200*time.Millisecond {
			t.Errorf("ten requests took %v, want four 50ms rounds", took)
		}
		n := hook.LimiterBlocked.Load()
		if n != 7 {
			t.Errorf("%d waits for a slot reported, want 7", n)
		}
	})
}

// A request waiting for a slot gives up exactly at its acquire timeout, or
// when its own context ends first.
func TestLimiterWaitEnds(t *testing.T) {
	tests := []struct {
		name     string
		opts     []LimiterOption
		deadline time.Duration
		want     error
	}{
		{"at the acquire timeout", []LimiterOption{WithAcquireTimeout(50 * time.Millisecond)}, 0, ErrLimiterTimeout},
		{"with the request context", nil, 50 * time.Millisecond, context.DeadlineExceeded},
		{"with the request context before the acquire timeout", []LimiterOption{WithAcquireTimeout(time.Second)}, 50 * time.Millisecond, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				lt := must(NewLimiterTransport(&slowUpstream{latency: time.Hour}, 1, tt.opts...))
				holder, release := context.WithCancel(context.Background())
				held := make(chan error, 1)
				go func() { held <- limitedGet(holder, lt) }()
				synctest.Wait() // the slot is taken

				ctx := context.Background()
				if tt.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.deadline)
					defer cancel()
				}
				start := time.Now()
				err := limitedGet(ctx, lt)
				if !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
				took := time.Since(start)
				if took != 50*time.Millisecond {
					t.Errorf("gave up after %v, want 50ms", took)
				}
				release()
				<-held
			})
		})
	}
}

// limitEvents counts what a LimiterTransport and a RateLimitTransport report.
type limitEvents struct {
	LimiterBlocked atomic.Int64
	RateLimited    atomic.Int64
}

func (e *limitEvents) OnLimiterBlocked(*http.Request) { e.LimiterBlocked.Add(1) }
func (e *limitEvents) OnRateLimited(*http.Request)    { e.RateLimited.Add(1) }
