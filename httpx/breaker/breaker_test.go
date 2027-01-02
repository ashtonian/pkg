//go:build unit

package breaker

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/origin"
)

// A retired breaker's last change must be reported before any from its
// replacement. Otherwise a hook that keeps a gauge reports closed while the
// current breaker is open.
func TestCircuitReportsEvictionBeforeReplacement(t *testing.T) {
	var gauge atomic.Int32
	ct := callbackCircuit(t, func(_ origin.Origin, _, to State) { gauge.Store(int32(to)) })
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.OriginA, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := origin.Of(req.URL)
	err = httpxtest.Send(t, ct, httpxtest.OriginA)
	if err != nil {
		t.Fatal(err)
	}

	// Pause eviction after the registry removes A, before its change is
	// recorded.
	evicting, release := make(chan struct{}), make(chan struct{})
	original := ct.breakers.OnEvict
	ct.breakers.OnEvict = func(evicted origin.Origin, b *breaker) {
		if evicted == o {
			close(evicting)
			<-release
		}
		original(evicted, b)
	}
	evicted := circuitAttempt(t.Context(), ct, httpxtest.OriginB)
	<-evicting
	replaced := circuitAttempt(t.Context(), ct, httpxtest.OriginA)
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
	ct := callbackCircuit(t, func(o origin.Origin, from, to State) {
		if to == StateClosed {
			close(resetting)
			<-release
		}
		rec.record(o, from, to)
	})
	err := httpxtest.Send(t, ct, httpxtest.OriginA)
	if err != nil {
		t.Fatal(err)
	}
	o := httpxtest.Must(origin.Parse(httpxtest.OriginA))
	reset := make(chan struct{})
	go func() {
		ct.Reset(o)
		close(reset)
	}()
	<-resetting

	// The hook is paused on the reset. A request that trips the fresh
	// breaker completes all the same.
	select {
	case err = <-circuitAttempt(t.Context(), ct, httpxtest.OriginA):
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
	var ct *Transport
	var seen []State
	ct = callbackCircuit(t, func(o origin.Origin, _, _ State) { seen = append(seen, ct.State(o)) })
	err := httpxtest.Send(t, ct, httpxtest.OriginA)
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
	ct := callbackCircuit(t, func(o origin.Origin, from, to State) {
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
		_ = httpxtest.Send(t, ct, httpxtest.OriginA)
	}()
	o := httpxtest.Must(origin.Parse(httpxtest.OriginA))
	ct.Reset(o)
	want := []transition{{o, StateOpen, StateClosed}}
	got := rec.list()
	if !slices.Equal(got, want) {
		t.Fatalf("changes reported after the panic = %v, want %v", got, want)
	}
}

func callbackCircuit(t *testing.T, hook func(origin.Origin, State, State)) *Transport {
	t.Helper()
	circuit := httpxtest.Must(New(httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		status := http.StatusOK
		if r.URL.Host == "a.example.com" {
			status = http.StatusServiceUnavailable
		}
		response := &http.Response{StatusCode: status, Body: http.NoBody, Request: r}
		return response, nil
	}), WithFailureThreshold(1), WithMaxBreakers(1), WithHook(stateHook{fn: hook})))
	return circuit
}

func circuitAttempt(ctx context.Context, ct *Transport, target string) <-chan error {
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
	states := make(map[origin.Origin]State)
	ct := httpxtest.Must(New(httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: r}
		return response, nil
	}), WithMaxBreakers(2), WithFailureThreshold(1), WithHook(stateHook{fn: func(o origin.Origin, _, to State) {
		mu.Lock()
		states[o] = to
		mu.Unlock()
	}})))
	origins := []string{httpxtest.OriginA, httpxtest.OriginB, httpxtest.OriginC}
	var wg sync.WaitGroup
	for _, target := range origins {
		wg.Go(func() {
			o, err := origin.Parse(target)
			if err != nil {
				t.Error(err)
				return
			}
			for range 100 {
				ct.Reset(o)
				resp, err := ct.RoundTrip(httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)))
				if resp != nil {
					closeErr := resp.Body.Close()
					if closeErr != nil {
						t.Error(closeErr)
					}
				}
				if err != nil && !errors.Is(err, ErrOpen) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	for _, target := range origins {
		o := httpxtest.Must(origin.Parse(target))
		got, want := states[o], ct.State(o)
		if got != want {
			t.Errorf("%s: last change reported = %s, retained breaker = %s", o, got, want)
		}
	}
}

// stateHook hands breaker state changes to fn.
type stateHook struct {
	fn func(origin.Origin, State, State)
}

func (h stateHook) OnCircuitStateChange(o origin.Origin, from, to State) { h.fn(o, from, to) }

func TestCircuitIsPerOrigin(t *testing.T) {
	p := httpxtest.NewPathUpstream()
	p.Respond("/fail", http.StatusInternalServerError)
	ct := httpxtest.Must(New(p, WithFailureThreshold(2)))

	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	err := httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
	if !errors.Is(err, ErrOpen) {
		t.Fatalf("a should be open, got %v", err)
	}
	text := err.Error()
	if text != "httpx: circuit breaker is open: https://a.example.com:443" {
		t.Errorf("the rejection reads %q, want it to name the origin", text)
	}
	count := p.Count("a.example.com")
	if count != 2 {
		t.Errorf("an open circuit must not reach the origin, sent %d", p.Count("a.example.com"))
	}
	err = httpxtest.Send(t, ct, httpxtest.OriginB+"/ok")
	if err != nil {
		t.Fatalf("b must be unaffected by a, got %v", err)
	}
	a, b := ct.State(httpxtest.Must(origin.Parse(httpxtest.OriginA))), ct.State(httpxtest.Must(origin.Parse(httpxtest.OriginB)))
	if a != StateOpen || b != StateClosed {
		t.Errorf("states: a=%s b=%s", a, b)
	}
}

func TestCircuitSuccessResetsConsecutiveFailures(t *testing.T) {
	p := httpxtest.NewPathUpstream()
	p.Respond("/fail", http.StatusInternalServerError)
	ct := httpxtest.Must(New(p, WithFailureThreshold(2)))
	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	s := ct.State(httpxtest.Must(origin.Parse(httpxtest.OriginA)))
	if s != StateClosed {
		t.Fatalf("failures are consecutive, state %s", s)
	}
}

// outcomesOf sends one request to origin A for each letter of script: "f" fails,
// "s" succeeds, and "." lets a second pass instead.
func outcomesOf(t *testing.T, ct *Transport, script string) {
	t.Helper()
	for _, outcome := range script {
		switch outcome {
		case 'f':
			_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
		case 's':
			_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
		case '.':
			time.Sleep(time.Second)
		}
	}
}

func TestCircuitOpensOnAFailureRatio(t *testing.T) {
	half := WithFailureRatio(0.5, 10)
	tests := []struct {
		name   string
		opts   []Option
		script string
		want   State
	}{
		{"every other request, without a ratio", nil, "sfsfsfsfsfsf", StateClosed},
		{"every other request", []Option{half}, "sfsfsfsfsf", StateOpen},
		{"too few requests", []Option{half}, "sfsfsfsff", StateClosed},
		{"below the ratio", []Option{half}, "ssfssfssfssfssf", StateClosed},
		{"exactly 7 of 100", []Option{WithFailureRatio(0.07, 100)}, strings.Repeat("s", 87) + "fsfsfsfsfsfsf", StateOpen},
		{"failures left the window", []Option{half}, "sfsfsfsf...........sf", StateClosed},
		{"failures within the window", []Option{half}, "sfsfsfsf........sf", StateOpen},
		{"a longer window", []Option{half, WithFailureWindow(time.Minute)}, "sfsfsfsf...........sf", StateOpen},
		{"a long silence", []Option{half}, "sfsfsfsf" + strings.Repeat(".", 1000) + "sf", StateClosed},
		{"consecutive failures still open it", []Option{half}, "fffff", StateOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := httpxtest.NewPathUpstream()
				p.Respond("/fail", http.StatusInternalServerError)
				ct := httpxtest.Must(New(p, tt.opts...))
				outcomesOf(t, ct, tt.script)
				s := ct.State(httpxtest.Must(origin.Parse(httpxtest.OriginA)))
				if s != tt.want {
					t.Errorf("after %q the circuit is %s, want %s", tt.script, s, tt.want)
				}
			})
		})
	}
}

// A failure counts when it completes, so one that took longer than the window
// does, and one admitted before the circuit last changed state does not.
func TestCircuitRatioCountsAtCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		p.Respond("/slow", http.StatusInternalServerError)
		ct := httpxtest.Must(New(p, WithFailureRatio(0.5, 4), WithFailureThreshold(100), WithSuccessThreshold(1), WithOpenTimeout(time.Second)))
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))

		release := p.Gate("/slow")
		slow := httpxtest.SendAsync(t.Context(), ct, httpxtest.OriginA+"/slow")
		late := httpxtest.SendAsync(t.Context(), ct, httpxtest.OriginA+"/slow")
		outcomesOf(t, ct, strings.Repeat(".", 60)+"ssf")
		s := ct.State(a)
		if s != StateClosed {
			t.Fatalf("three requests are below the minimum, state %s", s)
		}
		release()
		_, _ = <-slow, <-late
		s = ct.State(a)
		if s != StateOpen {
			t.Fatalf("a failure that took a minute counts, state %s", s)
		}

		// Closed again by a probe, it has counted nothing: neither what opened
		// it nor a request from before.
		outcomesOf(t, ct, "..s")
		outcomesOf(t, ct, "sff")
		s = ct.State(a)
		if s != StateClosed {
			t.Errorf("the count starts again with the closed circuit, state %s", s)
		}
	})
}

func TestCircuitHalfOpenAdmitsSuccessThresholdProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithSuccessThreshold(2), WithOpenTimeout(10*time.Second)))
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))
		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")

		time.Sleep(10 * time.Second)
		err := httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
		if !errors.Is(err, ErrOpen) {
			t.Fatalf("still open until the timeout has passed, got %v", err)
		}
		time.Sleep(time.Second)

		open1, open2 := p.Gate("/p1"), p.Gate("/p2")
		p1 := httpxtest.SendAsync(context.Background(), ct, httpxtest.OriginA+"/p1")
		p2 := httpxtest.SendAsync(context.Background(), ct, httpxtest.OriginA+"/p2")
		synctest.Wait()
		err = httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
		if !errors.Is(err, ErrOpen) {
			t.Fatalf("a third probe must be rejected while two are in flight, got %v", err)
		}
		open1()
		err = <-p1
		if err != nil {
			t.Fatalf("the first probe: %v", err)
		}
		s := ct.State(a)
		if s != StateHalfOpen {
			t.Fatalf("one success of two must not close, state %s", s)
		}
		open2()
		err = <-p2
		if err != nil {
			t.Fatalf("the second probe: %v", err)
		}
		s = ct.State(a)
		if s != StateClosed {
			t.Fatalf("two consecutive successes close the circuit, state %s", s)
		}
	})
}

func TestCircuitProbeFailureReopens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithOpenTimeout(10*time.Second)))
		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
		time.Sleep(11 * time.Second) // past the open timeout
		err := httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
		if err != nil {
			t.Fatalf("the probe should be sent, got %v", err)
		}
		s := ct.State(httpxtest.Must(origin.Parse(httpxtest.OriginA)))
		if s != StateOpen {
			t.Fatalf("a failed probe reopens, state %s", s)
		}
	})
}

func TestCircuitIgnoresOutcomesFromAnEarlierState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithSuccessThreshold(1), WithOpenTimeout(10*time.Second)))
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))

		release := p.Gate("/slow")
		slow := httpxtest.SendAsync(context.Background(), ct, httpxtest.OriginA+"/slow") // admitted while closed
		synctest.Wait()
		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail") // opens the circuit
		time.Sleep(11 * time.Second)                         // past the open timeout
		s := ct.State(a)
		if s != StateHalfOpen {
			t.Fatalf("setup: want half-open, got %s", s)
		}

		release()
		err := <-slow
		if err != nil {
			t.Fatal(err)
		}
		s = ct.State(a)
		if s != StateHalfOpen {
			t.Fatalf("a success admitted before the circuit opened must not close it, state %s", s)
		}
	})
}

func TestCircuitCallerCancellationIsNotAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		ct := httpxtest.Must(New(p, WithFailureThreshold(1)))
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))
		p.Gate("/slow")

		ctx, cancel := context.WithCancel(context.Background())
		res := httpxtest.SendAsync(ctx, ct, httpxtest.OriginA+"/slow")
		synctest.Wait()
		cancel()
		err := <-res
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want the cancellation back, got %v", err)
		}
		s := ct.State(a)
		if s != StateClosed {
			t.Fatalf("a cancelled request says nothing about the origin, state %s", s)
		}

		ctx, cancelTimeout := context.WithTimeout(context.Background(), time.Second)
		defer cancelTimeout()
		err = <-httpxtest.SendAsync(ctx, ct, httpxtest.OriginA+"/slow")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the deadline back, got %v", err)
		}
		s = ct.State(a)
		if s != StateOpen {
			t.Fatalf("an origin too slow for the deadline is failing, state %s", s)
		}
	})
}

type transition struct {
	origin   origin.Origin
	from, to State
}

type transitions struct {
	mu  sync.Mutex
	got []transition
}

func (r *transitions) record(o origin.Origin, from, to State) {
	r.mu.Lock()
	r.got = append(r.got, transition{o, from, to})
	r.mu.Unlock()
}

func (r *transitions) list() []transition {
	r.mu.Lock()
	defer r.mu.Unlock()
	values := append([]transition(nil), r.got...)
	return values
}

func TestCircuitReportsTransitions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		var rec transitions
		ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithSuccessThreshold(1),
			WithOpenTimeout(10*time.Second), WithHook(stateHook{fn: rec.record})))
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))

		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
		time.Sleep(11 * time.Second) // past the open timeout
		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")

		want := []transition{{a, StateClosed, StateOpen}, {a, StateOpen, StateHalfOpen}, {a, StateHalfOpen, StateClosed}}
		got := rec.list()
		if len(got) != len(want) {
			t.Fatalf("transitions = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("transitions = %v, want %v", got, want)
			}
		}
	})
}

func TestCircuitResetClearsFailures(t *testing.T) {
	p := httpxtest.NewPathUpstream()
	p.Respond("/fail", http.StatusInternalServerError)
	var rec transitions
	ct := httpxtest.Must(New(p, WithFailureThreshold(2), WithHook(stateHook{fn: rec.record})))
	a := httpxtest.Must(origin.Parse(httpxtest.OriginA))

	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	ct.Reset(a)
	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	s := ct.State(a)
	if s != StateClosed {
		t.Fatalf("Reset must clear the failure count, state %s", s)
	}

	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	s = ct.State(a)
	if s != StateOpen {
		t.Fatalf("setup: want open, got %s", s)
	}
	ct.Reset(a)
	s = ct.State(a)
	if s != StateClosed {
		t.Fatalf("Reset closes an open circuit, state %s", s)
	}
	err := httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
	if err != nil {
		t.Fatalf("a reset circuit admits requests, got %v", err)
	}
	got := rec.list()
	if len(got) != 2 || got[1] != (transition{a, StateOpen, StateClosed}) {
		t.Fatalf("Reset of an open circuit must report open→closed, got %v", got)
	}
}

func TestCircuitBoundsBreakers(t *testing.T) {
	p := httpxtest.NewPathUpstream()
	p.Respond("/fail", http.StatusInternalServerError)
	var rec transitions
	ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithMaxBreakers(2), WithHook(stateHook{fn: rec.record})))
	a := httpxtest.Must(origin.Parse(httpxtest.OriginA))

	_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
	_ = httpxtest.Send(t, ct, httpxtest.OriginB+"/ok")
	_ = httpxtest.Send(t, ct, httpxtest.OriginC+"/ok") // a is least recently used and is dropped

	n := ct.breakers.Len()
	if n != 2 {
		t.Fatalf("breakers = %d, want 2", n)
	}
	got := rec.list()
	if len(got) != 2 || got[1] != (transition{a, StateOpen, StateClosed}) {
		t.Fatalf("dropping an open breaker must report open→closed, got %v", got)
	}
	err := httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
	unexpected := err != nil || p.Count("a.example.com") != 2
	if unexpected {
		t.Fatalf("a dropped origin starts closed, err %v sent %d", err, p.Count("a.example.com"))
	}
}

func TestCircuitPanickingOriginReleasesTheProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := httpxtest.NewPathUpstream()
		p.Respond("/fail", http.StatusInternalServerError)
		p.Panics["/boom"] = true
		ct := httpxtest.Must(New(p, WithFailureThreshold(1), WithSuccessThreshold(1), WithOpenTimeout(10*time.Second)))

		_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/fail")
		time.Sleep(11 * time.Second) // past the open timeout
		func() {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("the origin's panic must propagate")
				}
			}()
			_ = httpxtest.Send(t, ct, httpxtest.OriginA+"/boom")
		}()

		time.Sleep(11 * time.Second) // past the open timeout
		err := httpxtest.Send(t, ct, httpxtest.OriginA+"/ok")
		if err != nil {
			t.Fatalf("the panicked probe must count as a failure, not hold the slot: %v", err)
		}
	})
}

func TestStateString(t *testing.T) {
	for state, want := range map[State]string{StateClosed: "closed", StateOpen: "open", StateHalfOpen: "half-open", State(99): "unknown"} {
		got := state.String()
		if got != want {
			t.Errorf("%d.String() = %q, want %q", state, got, want)
		}
	}
}

// A request admitted by a breaker that has since been evicted completes
// without reporting transitions of a state the origin no longer has.
func TestCircuitEvictedBreakerReportsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var opens atomic.Int32
		o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
			if n == 1 {
				close(started)
				<-release
				respond := httpxtest.Reply(503, "")
				return respond
			}
			respond := httpxtest.Reply(200, "")
			return respond
		}}
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		a := origin.Of(r.URL)
		ct := httpxtest.Must(New(o, WithMaxBreakers(1), WithFailureThreshold(1), WithHook(stateHook{fn: func(changed origin.Origin, _, to State) {
			if changed == a && to == StateOpen {
				opens.Add(1)
			}
		}})))
		go func() {
			resp, _ := ct.RoundTrip(r)
			if resp != nil {
				_ = resp.Body.Close()
			}
			close(done)
		}()
		<-started
		httpxtest.Get(t, ct, "https://other.example/items") // evicts a's breaker
		httpxtest.Get(t, ct, httpxtest.ItemsURL)            // a gets a fresh one
		close(release)
		<-done
		unexpected := opens.Load() != 0 || ct.State(a) != StateClosed
		if unexpected {
			t.Fatalf("the evicted breaker reported %d open transition(s); current state %s", opens.Load(), ct.State(a))
		}
	})
}

func TestCircuitRejectsThresholdsThatOverflowItsCounters(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("an int on this architecture cannot exceed a uint32")
	}
	for name, option := range map[string]func(int) Option{
		"failures":  WithFailureThreshold,
		"successes": WithSuccessThreshold,
	} {
		t.Run(name, func(t *testing.T) {
			maxThreshold := uint64(math.MaxUint32)
			_, err := New(http.DefaultTransport, option(int(maxThreshold)))
			if err != nil {
				t.Fatalf("largest supported threshold: %v", err)
			}
			for _, n := range []uint64{maxThreshold + 1, maxThreshold + 2} {
				_, err = New(http.DefaultTransport, option(int(n)))
				if !errors.Is(err, cfgerr.ErrInvalid) {
					t.Errorf("threshold %d: error = %v, want ErrInvalidConfig", n, err)
				}
			}
		})
	}
}

func TestCircuitRetiresTheLastReportedState(t *testing.T) {
	for _, action := range []string{"reset", "evict"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var rec transitions
				ct := callbackCircuit(t, rec.record)
				a := httpxtest.Must(origin.Parse(httpxtest.OriginA))
				err := httpxtest.Send(t, ct, httpxtest.OriginA)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(DefaultOpenTimeout + time.Second)
				if action == "reset" {
					ct.Reset(a)
				} else {
					err = httpxtest.Send(t, ct, httpxtest.OriginB)
					if err != nil {
						t.Fatal(err)
					}
				}
				want := []transition{{a, StateClosed, StateOpen}, {a, StateOpen, StateClosed}}
				got := rec.list()
				if !slices.Equal(got, want) {
					t.Fatalf("changes = %v, want %v", got, want)
				}
			})
		})
	}
}

func TestCircuitHookBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec transitions
		var once sync.Once
		release := make(chan struct{})
		var ct *Transport
		ct = callbackCircuit(t, func(o origin.Origin, from, to State) {
			rec.record(o, from, to)
			once.Do(func() {
				ct.Reset(o)
				<-release
			})
		})
		first := circuitAttempt(t.Context(), ct, httpxtest.OriginA)
		synctest.Wait()
		a := httpxtest.Must(origin.Parse(httpxtest.OriginA))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		canceled := circuitAttempt(ctx, ct, httpxtest.OriginA)
		next := circuitAttempt(t.Context(), ct, httpxtest.OriginA)
		synctest.Wait()
		state := ct.State(a)
		cancel()
		err := <-canceled
		close(release)
		if state != StateClosed || !errors.Is(err, context.Canceled) {
			t.Errorf("saturated breaker state %v, canceled request %v", state, err)
		}
		for _, result := range []<-chan error{first, next} {
			err = <-result
			if err != nil {
				t.Error(err)
			}
		}
		want := []transition{{a, StateClosed, StateOpen}, {a, StateOpen, StateClosed}, {a, StateClosed, StateOpen}}
		got := rec.list()
		if !slices.Equal(got, want) {
			t.Fatalf("changes = %v, want %v", got, want)
		}
	})
}
