package httpx

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/sony/gobreaker/v2"
)

// State represents the circuit breaker state.
type State int

const (
	// StateClosed is the normal operating state.
	StateClosed State = iota
	// StateOpen is when the circuit is tripped and failing fast.
	StateOpen
	// StateHalfOpen is when the circuit is testing if the backend is healthy.
	StateHalfOpen
)

// String returns the string representation of the state.
func (s State) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half-open"
	default:
		return "unknown"
	}
}

func stateOf(s gobreaker.State) State {
	switch s {
	case gobreaker.StateOpen:
		return StateOpen
	case gobreaker.StateHalfOpen:
		return StateHalfOpen
	default:
		return StateClosed
	}
}

// Circuit breaker defaults.
const (
	DefaultFailureThreshold = 5
	DefaultSuccessThreshold = 2
	DefaultOpenTimeout      = 30 * time.Second
)

// Outcomes reported to a breaker. A nil outcome is a success.
var (
	errBreakerFailure  = errors.New("httpx: circuit breaker failure")
	errBreakerExcluded = errors.New("httpx: circuit breaker excluded")
)

type breaker = gobreaker.TwoStepCircuitBreaker[struct{}]

// CircuitTransport fails fast when an origin (scheme, host and port) is
// unhealthy. Each origin has its own breaker: consecutive failures open it,
// after the open timeout it admits up to the success threshold of probe
// requests, and that many consecutive successes close it again; any probe
// failure reopens it. A request cancelled by its caller counts as neither
// success nor failure, and an outcome that completes after its breaker
// changed state is ignored. A rejected request fails with ErrCircuitOpen,
// both while open and beyond the probe count while half-open. At most
// DefaultMaxOrigins breakers are kept
// (WithMaxBreakers); the least recently used origin is dropped beyond that
// and starts closed on its next request.
type CircuitTransport struct {
	base             http.RoundTripper
	failureThreshold int
	successThreshold int
	openTimeout      time.Duration
	maxBreakers      int
	isFailure        func(*http.Response, error) bool
	hook             CircuitHook

	// Serialize state operations and the recording of their changes. The
	// registry and individual breakers also lock internally, but alone
	// cannot keep an eviction/reset change ahead of a replacement breaker's
	// transitions. Network requests and the hook never run under this lock.
	stateMu  sync.Mutex
	breakers *originStates[*breaker]
	// changes are state changes recorded and not yet reported; reporting is
	// set while a goroutine reports them. One reports at a time, so the hook
	// sees them in the order they were recorded.
	changes   []stateChange
	reporting bool
}

// stateChange is one breaker transition, as OnCircuitStateChange receives
// it.
type stateChange struct {
	origin   Origin
	from, to State
}

// CircuitOption configures a CircuitTransport.
type CircuitOption func(*CircuitTransport)

// NewCircuitTransport creates a per-origin circuit breaker transport.
// Defaults: DefaultFailureThreshold, DefaultSuccessThreshold,
// DefaultOpenTimeout, DefaultMaxOrigins breakers; any error, nil response or
// 5xx from the wrapped transport is a failure, except caller cancellation.
// Deadline errors and WithAttemptTimeout's count as failures. Put local
// admission layers outside the breaker to keep their refusals out of these
// outcomes.
func NewCircuitTransport(base http.RoundTripper, opts ...CircuitOption) (*CircuitTransport, error) {
	if isNil(base) {
		err := invalidConfig("circuit breaker: base transport is nil")
		return nil, err
	}
	t := &CircuitTransport{
		base:             base,
		failureThreshold: DefaultFailureThreshold,
		successThreshold: DefaultSuccessThreshold,
		openTimeout:      DefaultOpenTimeout,
		maxBreakers:      DefaultMaxOrigins,
		isFailure:        serverFailure,
	}
	for _, opt := range opts {
		opt(t)
	}
	err := t.validate()
	if err != nil {
		return nil, err
	}
	if t.hook == nil {
		t.hook = noopCircuitHook{}
	}
	t.breakers = newOriginStates(t.maxBreakers, t.newBreaker, t.evicted)
	return t, nil
}

func (t *CircuitTransport) validate() error {
	var errs []error
	if t.failureThreshold < 1 || uint64(t.failureThreshold) > math.MaxUint32 {
		errs = append(errs, invalidConfig("circuit breaker: WithFailureThreshold must be within [1, %d], got %d", uint64(math.MaxUint32), t.failureThreshold))
	}
	if t.successThreshold < 1 || uint64(t.successThreshold) > math.MaxUint32 {
		errs = append(errs, invalidConfig("circuit breaker: WithSuccessThreshold must be within [1, %d], got %d", uint64(math.MaxUint32), t.successThreshold))
	}
	if t.openTimeout <= 0 {
		errs = append(errs, invalidConfig("circuit breaker: WithOpenTimeout must be > 0, got %s", t.openTimeout))
	}
	if t.maxBreakers < 1 {
		errs = append(errs, invalidConfig("circuit breaker: WithMaxBreakers must be >= 1, got %d", t.maxBreakers))
	}
	if t.isFailure == nil {
		errs = append(errs, invalidConfig("circuit breaker: WithIsFailure requires a non-nil function"))
	}
	err := errors.Join(errs...)
	return err
}

func serverFailure(resp *http.Response, err error) bool {
	ok := err != nil || resp == nil || resp.StatusCode >= 500
	return ok
}

// WithFailureThreshold sets how many consecutive failures open an origin's
// circuit. n must be within [1, math.MaxUint32].
func WithFailureThreshold(n int) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.failureThreshold = n }
	return circuitOption
}

// WithSuccessThreshold sets how many probes a half-open circuit admits and
// how many consecutive successes close it. n must be within [1, math.MaxUint32].
func WithSuccessThreshold(n int) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.successThreshold = n }
	return circuitOption
}

// WithOpenTimeout sets how long a circuit stays open before admitting
// probes.
func WithOpenTimeout(d time.Duration) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.openTimeout = d }
	return circuitOption
}

// WithMaxBreakers caps how many origins keep a breaker. The least recently
// used origin beyond the cap loses its breaker and starts again closed; a
// request already admitted by the dropped breaker still completes, so the
// cap bounds the origins retained, not the requests in flight.
func WithMaxBreakers(n int) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.maxBreakers = n }
	return circuitOption
}

// WithIsFailure sets how a response or transport error is classified.
func WithIsFailure(fn func(*http.Response, error) bool) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.isFailure = fn }
	return circuitOption
}

// CircuitHook receives a CircuitTransport's events. [MetricsHook] includes
// it and says how a hook is called.
type CircuitHook interface {
	// OnCircuitStateChange reports an origin's breaker changing state. A
	// Reset, and dropping a breaker that was not closed, report a change to
	// closed. Changes arrive one at a time, in the order they happened.
	OnCircuitStateChange(origin Origin, from, to State)
}

// noopCircuitHook is the hook of a transport given none.
type noopCircuitHook struct{}

func (noopCircuitHook) OnCircuitStateChange(Origin, State, State) {}

// WithCircuitHook sets the hook that receives state changes. The hook runs after the change, outside the
// breaker's lock, so it may call State and Reset.
func WithCircuitHook(hook CircuitHook) CircuitOption {
	circuitOption := func(t *CircuitTransport) { t.hook = hook }
	return circuitOption
}

func (t *CircuitTransport) newBreaker(o Origin) *breaker {
	var self *breaker
	st := gobreaker.Settings{
		Name:        o.String(),
		MaxRequests: uint32(t.successThreshold),
		Timeout:     t.openTimeout,
		ReadyToTrip: func(c gobreaker.Counts) bool {
			readyToTrip := c.ConsecutiveFailures >= uint32(t.failureThreshold)
			return readyToTrip
		},
		IsSuccessful: func(err error) bool {
			isSuccessful := err == nil
			return isSuccessful
		},
		IsExcluded: func(err error) bool {
			isExcluded := errors.Is(err, errBreakerExcluded)
			return isExcluded
		},
	}
	st.OnStateChange = func(_ string, from, to gobreaker.State) {
		// A request admitted before its breaker was evicted or Reset
		// completes against the old breaker; its transitions describe
		// a state the origin no longer has, so they are not reported.
		current, ok := t.breakers.peek(o)
		if ok && current == self {
			t.record(o, stateOf(from), stateOf(to))
		}
	}
	self = gobreaker.NewTwoStepCircuitBreaker[struct{}](st)
	return self
}

// evicted records a dropped breaker's implicit return to closed.
func (t *CircuitTransport) evicted(o Origin, b *breaker) {
	s := stateOf(b.State())
	if s != StateClosed {
		t.record(o, s, StateClosed)
	}
}

// record queues a state change for the hook. The caller holds stateMu, as
// every breaker operation does.
func (t *CircuitTransport) record(o Origin, from, to State) {
	t.changes = append(t.changes, stateChange{origin: o, from: from, to: to})
}

// report hands the recorded changes to the hook, outside stateMu, so a slow
// hook holds only the request that reports. A caller that finds another
// goroutine reporting leaves its changes to it: that goroutine takes them
// on its next pass, and the order they were recorded in is kept.
func (t *CircuitTransport) report() {
	for {
		changes := t.takeChanges()
		if len(changes) == 0 {
			return
		}
		t.deliver(changes)
	}
}

// takeChanges claims the recorded changes for the caller to deliver, or
// returns none while another goroutine is delivering.
func (t *CircuitTransport) takeChanges() []stateChange {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	if t.reporting || len(t.changes) == 0 {
		return nil
	}
	t.reporting = true
	changes := t.changes
	t.changes = nil
	return changes
}

func (t *CircuitTransport) deliver(changes []stateChange) {
	// Deferred, so a hook that panics does not leave every later change
	// unreported.
	defer func() {
		t.stateMu.Lock()
		t.reporting = false
		t.stateMu.Unlock()
	}()
	for _, c := range changes {
		t.hook.OnCircuitStateChange(c.origin, c.from, c.to)
	}
}

// RoundTrip implements http.RoundTripper.
func (t *CircuitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	origin := OriginOf(req.URL)
	done, err := t.admit(origin)
	if err != nil {
		closeRequestBody(req)
		err = fmt.Errorf("%w: %s", ErrCircuitOpen, origin)
		return nil, err
	}
	// Deferred first, so it runs last and past the recovery below: a hook
	// that panics must not be counted as the origin failing.
	defer t.report()
	defer func() {
		// A panicking base must still release a half-open probe slot.
		p := recover()
		if p != nil {
			t.complete(done, errBreakerFailure)
			panic(p)
		}
	}()
	resp, err := t.base.RoundTrip(req)
	t.complete(done, t.outcome(req, resp, err))
	return resp, err
}

// admit, State and Reset report the changes they recorded once they have
// released stateMu: the deferred report runs after the deferred unlock.
// RoundTrip reports for complete.

func (t *CircuitTransport) admit(origin Origin) (func(error), error) {
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	admit, err := t.breakers.get(origin).Allow()
	return admit, err
}

func (t *CircuitTransport) complete(done func(error), outcome error) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	done(outcome)
}

// outcome classifies a completed request for its breaker. A caller's
// cancellation says nothing about the origin's health; a caller's deadline
// expiring does, and counts as a failure, as does WithAttemptTimeout's, which
// cancels the attempt's context.
func (t *CircuitTransport) outcome(req *http.Request, resp *http.Response, err error) error {
	ctx := req.Context()
	cancelled := errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), ErrAttemptTimeout)
	excluded := errors.Is(err, ErrDestinationRefused) || (err != nil && cancelled)
	if excluded {
		return errBreakerExcluded
	}
	if t.isFailure(resp, err) {
		return errBreakerFailure
	}
	return nil
}

// State returns origin's circuit state; an origin with no breaker is
// closed.
func (t *CircuitTransport) State(origin Origin) State {
	// Reading an open breaker past its timeout moves it to half-open.
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	b, ok := t.breakers.peek(origin)
	if !ok {
		return StateClosed
	}
	state := stateOf(b.State())
	return state
}

// Reset gives origin a fresh, closed breaker.
func (t *CircuitTransport) Reset(origin Origin) {
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	old, ok := t.breakers.replace(origin)
	if ok {
		t.evicted(origin, old)
	}
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *CircuitTransport) CloseIdleConnections() { closeIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *CircuitTransport) Unwrap() http.RoundTripper { return t.base }
