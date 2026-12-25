// Package breaker fails requests fast while an origin is unhealthy.
//
// [New] wraps a transport with a circuit breaker per origin (scheme, host and
// port). Consecutive failures open an origin's breaker, and its requests fail
// with [ErrOpen] until the open timeout has passed. Then a few probe requests
// decide whether it closes again. An error, a missing response or a 5xx counts
// as a failure unless [WithIsFailure] decides otherwise; a request its caller
// cancelled counts as neither.
package breaker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/originstate"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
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
	// DefaultMaxBreakers is how many origins keep a breaker.
	DefaultMaxBreakers = 1024
)

// Outcomes reported to a breaker. A nil outcome is a success.
var (
	errBreakerFailure  = errors.New("httpx: circuit breaker failure")
	errBreakerExcluded = errors.New("httpx: circuit breaker excluded")
)

type breaker = gobreaker.TwoStepCircuitBreaker[struct{}]

// Transport fails fast when an origin (scheme, host and port) is
// unhealthy. Each origin has its own breaker: consecutive failures open it,
// after the open timeout it admits up to the success threshold of probe
// requests, and that many consecutive successes close it again; any probe
// failure reopens it. A request cancelled by its caller counts as neither
// success nor failure, and an outcome that completes after its breaker
// changed state is ignored. A rejected request fails with ErrOpen,
// both while open and beyond the probe count while half-open. At most
// DefaultMaxBreakers breakers are kept
// (WithMaxBreakers); the least recently used origin is dropped beyond that
// and starts closed on its next request.
type Transport struct {
	base             http.RoundTripper
	failureThreshold int
	successThreshold int
	openTimeout      time.Duration
	maxBreakers      int
	isFailure        func(*http.Response, error) bool
	hook             Hook

	// Serialize state operations and the recording of their changes. The
	// registry and individual breakers also lock internally, but alone
	// cannot keep an eviction/reset change ahead of a replacement breaker's
	// transitions. Network requests and the hook never run under this lock.
	stateMu  sync.Mutex
	breakers *originstate.States[*breaker]
	// changes are state changes recorded and not yet reported; reporting is
	// set while a goroutine reports them. One reports at a time, so the hook
	// sees them in the order they were recorded.
	changes   []stateChange
	reporting bool
}

// stateChange is one breaker transition, as OnCircuitStateChange receives
// it.
type stateChange struct {
	origin   origin.Origin
	from, to State
}

// Option configures a Transport.
type Option func(*Transport)

// New creates a per-origin circuit breaker transport.
// Defaults: DefaultFailureThreshold, DefaultSuccessThreshold,
// DefaultOpenTimeout, DefaultMaxBreakers breakers; any error, nil response or
// 5xx from the wrapped transport is a failure, except caller cancellation.
// Deadline errors and retry.WithAttemptTimeout's count as failures. Put local
// admission layers outside the breaker to keep their refusals out of these
// outcomes.
func New(base http.RoundTripper, opts ...Option) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("circuit breaker: base transport is nil")
		return nil, err
	}
	t := &Transport{
		base:             base,
		failureThreshold: DefaultFailureThreshold,
		successThreshold: DefaultSuccessThreshold,
		openTimeout:      DefaultOpenTimeout,
		maxBreakers:      DefaultMaxBreakers,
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
		t.hook = noopHook{}
	}
	t.breakers = originstate.New(t.maxBreakers, t.newBreaker, t.evicted)
	return t, nil
}

func (t *Transport) validate() error {
	var errs []error
	if t.failureThreshold < 1 || uint64(t.failureThreshold) > math.MaxUint32 {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithFailureThreshold must be within [1, %d], got %d", uint64(math.MaxUint32), t.failureThreshold))
	}
	if t.successThreshold < 1 || uint64(t.successThreshold) > math.MaxUint32 {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithSuccessThreshold must be within [1, %d], got %d", uint64(math.MaxUint32), t.successThreshold))
	}
	if t.openTimeout <= 0 {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithOpenTimeout must be > 0, got %s", t.openTimeout))
	}
	if t.maxBreakers < 1 {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithMaxBreakers must be >= 1, got %d", t.maxBreakers))
	}
	if t.isFailure == nil {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithIsFailure requires a non-nil function"))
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
func WithFailureThreshold(n int) Option {
	circuitOption := func(t *Transport) { t.failureThreshold = n }
	return circuitOption
}

// WithSuccessThreshold sets how many probes a half-open circuit admits and
// how many consecutive successes close it. n must be within [1, math.MaxUint32].
func WithSuccessThreshold(n int) Option {
	circuitOption := func(t *Transport) { t.successThreshold = n }
	return circuitOption
}

// WithOpenTimeout sets how long a circuit stays open before admitting
// probes.
func WithOpenTimeout(d time.Duration) Option {
	circuitOption := func(t *Transport) { t.openTimeout = d }
	return circuitOption
}

// WithMaxBreakers caps how many origins keep a breaker. The least recently
// used origin beyond the cap loses its breaker and starts again closed; a
// request already admitted by the dropped breaker still completes, so the
// cap bounds the origins retained, not the requests in flight.
func WithMaxBreakers(n int) Option {
	circuitOption := func(t *Transport) { t.maxBreakers = n }
	return circuitOption
}

// WithIsFailure sets how a response or transport error is classified.
func WithIsFailure(fn func(*http.Response, error) bool) Option {
	circuitOption := func(t *Transport) { t.isFailure = fn }
	return circuitOption
}

// Hook receives a Transport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook] includes
// it and says how a hook is called.
type Hook interface {
	// OnCircuitStateChange reports an origin's breaker changing state. A
	// Reset, and dropping a breaker that was not closed, report a change to
	// closed. Changes arrive one at a time, in the order they happened.
	OnCircuitStateChange(o origin.Origin, from, to State)
}

// noopHook is the hook of a transport given none.
type noopHook struct{}

func (noopHook) OnCircuitStateChange(origin.Origin, State, State) {}

// WithHook sets the hook that receives state changes. The hook runs after the change, outside the
// breaker's lock, so it may call State and Reset.
func WithHook(hook Hook) Option {
	circuitOption := func(t *Transport) { t.hook = hook }
	return circuitOption
}

func (t *Transport) newBreaker(o origin.Origin) *breaker {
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
		current, ok := t.breakers.Peek(o)
		if ok && current == self {
			t.record(o, stateOf(from), stateOf(to))
		}
	}
	self = gobreaker.NewTwoStepCircuitBreaker[struct{}](st)
	return self
}

// evicted records a dropped breaker's implicit return to closed.
func (t *Transport) evicted(o origin.Origin, b *breaker) {
	s := stateOf(b.State())
	if s != StateClosed {
		t.record(o, s, StateClosed)
	}
}

// record queues a state change for the hook. The caller holds stateMu, as
// every breaker operation does.
func (t *Transport) record(o origin.Origin, from, to State) {
	t.changes = append(t.changes, stateChange{origin: o, from: from, to: to})
}

// report hands the recorded changes to the hook, outside stateMu, so a slow
// hook holds only the request that reports. A caller that finds another
// goroutine reporting leaves its changes to it: that goroutine takes them
// on its next pass, and the order they were recorded in is kept.
func (t *Transport) report() {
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
func (t *Transport) takeChanges() []stateChange {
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

func (t *Transport) deliver(changes []stateChange) {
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
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := origin.Of(req.URL)
	done, err := t.admit(o)
	if err != nil {
		httpbody.CloseRequestBody(req)
		err = fmt.Errorf("%w: %s", ErrOpen, o)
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

func (t *Transport) admit(o origin.Origin) (func(error), error) {
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	admit, err := t.breakers.Get(o).Allow()
	return admit, err
}

func (t *Transport) complete(done func(error), outcome error) {
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	done(outcome)
}

// outcome classifies a completed request for its breaker. A caller's
// cancellation says nothing about the origin's health; a caller's deadline
// expiring does, and counts as a failure, as does retry.WithAttemptTimeout's, which
// cancels the attempt's context.
func (t *Transport) outcome(req *http.Request, resp *http.Response, err error) error {
	ctx := req.Context()
	cancelled := errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), retry.ErrAttemptTimeout)
	excluded := errors.Is(err, transport.ErrDestinationRefused) || (err != nil && cancelled)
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
func (t *Transport) State(o origin.Origin) State {
	// Reading an open breaker past its timeout moves it to half-open.
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	b, ok := t.breakers.Peek(o)
	if !ok {
		return StateClosed
	}
	state := stateOf(b.State())
	return state
}

// Reset gives origin a fresh, closed breaker.
func (t *Transport) Reset(o origin.Origin) {
	defer t.report()
	t.stateMu.Lock()
	defer t.stateMu.Unlock()
	old, ok := t.breakers.Replace(o)
	if ok {
		t.evicted(o, old)
	}
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }

// ErrOpen is returned when the circuit breaker is open.
var ErrOpen = errors.New("httpx: circuit breaker is open")
