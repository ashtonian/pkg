//go:build unit

package limit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestLimiterHoldsSlotUntilBodyDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("stream")), Request: r}
			return response, nil
		})
		lt := httpxtest.Must(NewConcurrency(base, 1, WithAcquireTimeout(time.Second)))

		get := func() (*http.Response, error) {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
			roundTrip, err := lt.RoundTrip(req)
			return roundTrip, err
		}
		first, err := get()
		if err != nil {
			t.Fatal(err)
		}
		inFlight := lt.InFlight()
		if inFlight != 1 {
			t.Fatalf("in flight = %d while the body is open", lt.InFlight())
		}
		unexpectedResponse, err := get()
		if unexpectedResponse != nil {
			closeErr := unexpectedResponse.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		if !errors.Is(err, ErrAcquireTimeout) {
			t.Fatalf("second request should wait out the timeout while the first body is open, got %v", err)
		}
		_ = first.Body.Close()
		inFlight = lt.InFlight()
		if inFlight != 0 {
			t.Fatalf("in flight = %d after close", lt.InFlight())
		}
		second, err := get()
		if err != nil {
			t.Fatal(err)
		}
		_ = second.Body.Close()
	})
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
	lt := httpxtest.Must(NewConcurrency(http.DefaultTransport, 5))
	unexpected := lt.Capacity() != 5 || lt.Available() != 5 || lt.InFlight() != 0
	if unexpected {
		t.Fatalf("capacity %d, available %d, in flight %d; want 5, 5, 0", lt.Capacity(), lt.Available(), lt.InFlight())
	}
}

// Ten requests through three slots run three at a time: they finish in four
// rounds of the upstream's latency, and every wait for a slot is reported.
func TestLimiterRunsAtMostItsCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := &httpxtest.SlowUpstream{Latency: 50 * time.Millisecond}
		hook := &limitEvents{}
		lt := httpxtest.Must(NewConcurrency(up, 3, WithConcurrencyHook(hook)))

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

		p := up.Peak.Load()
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
		opts     []ConcurrencyOption
		deadline time.Duration
		want     error
	}{
		{"at the acquire timeout", []ConcurrencyOption{WithAcquireTimeout(50 * time.Millisecond)}, 0, ErrAcquireTimeout},
		{"with the request context", nil, 50 * time.Millisecond, context.DeadlineExceeded},
		{"with the request context before the acquire timeout", []ConcurrencyOption{WithAcquireTimeout(time.Second)}, 50 * time.Millisecond, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				lt := httpxtest.Must(NewConcurrency(&httpxtest.SlowUpstream{Latency: time.Hour}, 1, tt.opts...))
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

// limitEvents counts what a ConcurrencyTransport and a RateTransport report.
type limitEvents struct {
	LimiterBlocked atomic.Int64
	RateLimited    atomic.Int64

	mu        sync.Mutex
	rateWaits []time.Duration
}

func (e *limitEvents) OnLimiterBlocked(*http.Request) { e.LimiterBlocked.Add(1) }

func (e *limitEvents) OnRateLimited(*http.Request) { e.RateLimited.Add(1) }

func (e *limitEvents) OnRateWait(_ *http.Request, wait time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rateWaits = append(e.rateWaits, wait)
}

// RateWaits is the length of each wait a RateTransport reported, in order.
func (e *limitEvents) RateWaits() []time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	waits := slices.Clone(e.rateWaits)
	return waits
}
