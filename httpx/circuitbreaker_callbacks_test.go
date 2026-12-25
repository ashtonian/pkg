//go:build unit

package httpx

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A retired breaker's last change must be reported before any from its
// replacement. Otherwise a hook that keeps a gauge reports closed while the
// current breaker is open.
func TestCircuitReportsEvictionBeforeReplacement(t *testing.T) {
	var gauge atomic.Int32
	ct := callbackCircuit(t, func(_ Origin, _, to State) { gauge.Store(int32(to)) })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, originA, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := OriginOf(req.URL)
	err = send(t, ct, originA)
	if err != nil {
		t.Fatal(err)
	}

	// Pause eviction after the registry removes A, before its change is
	// recorded.
	evicting, release := make(chan struct{}), make(chan struct{})
	original := ct.breakers.onEvict
	ct.breakers.onEvict = func(origin Origin, b *breaker) {
		if origin == o {
			close(evicting)
			<-release
		}
		original(origin, b)
	}
	evicted := circuitAttempt(t.Context(), ct, originB)
	<-evicting
	replaced := circuitAttempt(t.Context(), ct, originA)
	releaseCircuitTransition(t, release, replaced)
	err = <-evicted
	if err != nil {
		t.Fatal(err)
	}
	got, want := State(gauge.Load()), ct.State(o)
	if got != want || want != StateOpen {
		t.Fatalf("last change reported = %s, retained breaker = %s; want open", got, want)
	}
}

// A hook that is still handling one change holds back neither the breaker
// nor the request that causes the next change, and still receives the
// changes in the order they happened.
func TestCircuitHookDoesNotHoldBackStateChanges(t *testing.T) {
	var rec transitions
	resetting, release := make(chan struct{}), make(chan struct{})
	ct := callbackCircuit(t, func(o Origin, from, to State) {
		if to == StateClosed {
			close(resetting)
			<-release
		}
		rec.record(o, from, to)
	})
	err := send(t, ct, originA)
	if err != nil {
		t.Fatal(err)
	}
	o := must(ParseOrigin(originA))
	reset := make(chan struct{})
	go func() {
		ct.Reset(o)
		close(reset)
	}()
	<-resetting

	// The hook is paused on the reset. A request that trips the fresh
	// breaker completes all the same.
	select {
	case err = <-circuitAttempt(t.Context(), ct, originA):
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a paused hook held back another request")
	}
	state := ct.State(o)
	if state != StateOpen {
		t.Fatalf("state while the hook is paused = %s, want open", state)
	}
	close(release)
	<-reset

	want := []transition{{o, StateClosed, StateOpen}, {o, StateOpen, StateClosed}, {o, StateClosed, StateOpen}}
	got := rec.list()
	if !slices.Equal(got, want) {
		t.Fatalf("changes reported = %v, want %v", got, want)
	}
}

// The hook runs outside the breaker's lock, so it may read the state it was
// told about.
func TestCircuitHookMayCallBackIntoTheTransport(t *testing.T) {
	var ct *CircuitTransport
	var seen []State
	ct = callbackCircuit(t, func(o Origin, _, _ State) { seen = append(seen, ct.State(o)) })
	err := send(t, ct, originA)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []State{StateOpen}) {
		t.Fatalf("states read inside the hook = %v, want [open]", seen)
	}
}

// A hook that panics takes its request down, and the changes after it are
// still reported.
func TestCircuitReportsAfterAHookPanic(t *testing.T) {
	var rec transitions
	panicked := false
	ct := callbackCircuit(t, func(o Origin, from, to State) {
		if !panicked {
			panicked = true
			panic("hook failed")
		}
		rec.record(o, from, to)
	})
	func() {
		defer func() {
			p := recover()
			if p == nil {
				t.Error("the hook's panic did not reach the request")
			}
		}()
		_ = send(t, ct, originA)
	}()
	o := must(ParseOrigin(originA))
	ct.Reset(o)
	want := []transition{{o, StateOpen, StateClosed}}
	got := rec.list()
	if !slices.Equal(got, want) {
		t.Fatalf("changes reported after the panic = %v, want %v", got, want)
	}
}

func callbackCircuit(t *testing.T, hook func(Origin, State, State)) *CircuitTransport {
	t.Helper()
	circuit := must(NewCircuitTransport(stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if r.URL.Host == "a.example.com" {
			status = http.StatusServiceUnavailable
		}
		response := &http.Response{StatusCode: status, Body: http.NoBody, Request: r}
		return response, nil
	}), WithFailureThreshold(1), WithMaxBreakers(1), WithCircuitHook(stateHook{fn: hook})))
	return circuit
}

func circuitAttempt(ctx context.Context, ct *CircuitTransport, target string) <-chan error {
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			done <- err
			return
		}
		resp, err := ct.RoundTrip(req)
		if resp != nil {
			err = errors.Join(err, resp.Body.Close())
		}
		done <- err
	}()
	return done
}

func releaseCircuitTransition(t *testing.T, release chan<- struct{}, attempt <-chan error) {
	t.Helper()
	// The breaker's lock holds the replacement back while the eviction is
	// paused. Give an unsynchronized replacement a chance to complete before
	// releasing it, reproducing the change reported out of order.
	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-attempt:
		close(release)
		if err != nil {
			t.Fatal(err)
		}
	case <-timer.C:
		close(release)
		err := <-attempt
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCircuitReportsMatchStateAfterConcurrentChurn(t *testing.T) {
	var mu sync.Mutex
	states := make(map[Origin]State)
	ct := must(NewCircuitTransport(stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: r}
		return response, nil
	}), WithMaxBreakers(2), WithFailureThreshold(1), WithCircuitHook(stateHook{fn: func(o Origin, _, to State) {
		mu.Lock()
		states[o] = to
		mu.Unlock()
	}})))
	origins := []string{originA, originB, originC}
	var wg sync.WaitGroup
	for _, target := range origins {
		wg.Go(func() {
			o, err := ParseOrigin(target)
			if err != nil {
				t.Error(err)
				return
			}
			for range 100 {
				ct.Reset(o)
				resp, err := ct.RoundTrip(must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)))
				if resp != nil {
					closeErr := resp.Body.Close()
					if closeErr != nil {
						t.Error(closeErr)
					}
				}
				if err != nil && !errors.Is(err, ErrCircuitOpen) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	for _, target := range origins {
		o := must(ParseOrigin(target))
		got, want := states[o], ct.State(o)
		if got != want {
			t.Errorf("%s: last change reported = %s, retained breaker = %s", o, got, want)
		}
	}
}
