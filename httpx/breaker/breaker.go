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
	// DefaultFailureWindow is how far back WithFailureRatio counts.
	DefaultFailureWindow = 10 * time.Second
	// DefaultMaxBreakers is how many origins keep a breaker.
	DefaultMaxBreakers = 1024
)

// Outcomes reported to a breaker. A nil outcome is a success.
var (
	errBreakerFailure  = errors.New("httpx: circuit breaker failure")
	errBreakerExcluded = errors.New("httpx: circuit breaker excluded")
)

type breaker struct {
	*gobreaker.TwoStepCircuitBreaker[struct{}]
	// State() can advance the circuit. Retire it from the state the
	// hook saw, without probing a breaker that has left the registry.
	recorded State
	// window counts the outcomes since the last state change, nil without
	// WithFailureRatio. epoch numbers the state changes, so that an outcome
	// of a request admitted before the last one is not counted.
	window *outcomeWindow
	epoch  uint64
}

// counting returns done, a request's completion, with the outcome counted
// first: done decides from the count whether the circuit opens.
func (b *breaker) counting(done func(error)) func(error) {
	admitted := b.epoch
	complete := func(outcome error) {
		excluded := errors.Is(outcome, errBreakerExcluded)
		if admitted == b.epoch && !excluded {
			b.window.add(outcome != nil)
		}
		done(outcome)
	}
	return complete
}

// Transport fails fast when an origin (scheme, host and port) is
// unhealthy. Each origin has its own breaker: consecutive failures open it,
// and with WithFailureRatio so does the share of requests that fail;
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
	failureRatio     float64
	ratioRequests    int
	ratioSet         bool // WithFailureRatio was applied
	failureWindow    time.Duration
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
	room      chan struct{}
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
// DefaultOpenTimeout, DefaultMaxBreakers breakers and no failure ratio; any error, nil response or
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
		failureWindow:    DefaultFailureWindow,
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
	if t.ratioSet && !(t.failureRatio > 0 && t.failureRatio <= 1) {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithFailureRatio ratio must be within (0, 1], got %v", t.failureRatio))
	}
	if t.ratioSet && t.ratioRequests < 1 {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithFailureRatio minimum requests must be >= 1, got %d", t.ratioRequests))
	}
	if t.failureWindow < time.Second {
		errs = append(errs, cfgerr.Invalid("circuit breaker: WithFailureWindow must be >= 1s, got %s", t.failureWindow))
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

// WithFailureRatio also opens an origin's circuit when at least ratio of the
// requests that completed within the failure window failed, once minRequests of
// them have. It finds the origin that fails some requests and never enough in a
// row for WithFailureThreshold, which still applies: raise that to open on the
// ratio alone. The ratio is judged at each failure. ratio must be within (0, 1]
// and minRequests at least 1.
//
// A caller's cancellation counts as neither a request nor a failure. The count
// starts again whenever the circuit changes state.
func WithFailureRatio(ratio float64, minRequests int) Option {
	circuitOption := func(t *Transport) {
		t.failureRatio = ratio
		t.ratioRequests = minRequests
		t.ratioSet = true
	}
	return circuitOption
}

// WithFailureWindow sets how far back WithFailureRatio counts, at least a
// second. A request counts when it completes, however long it took.
func WithFailureWindow(d time.Duration) Option {
	circuitOption := func(t *Transport) { t.failureWindow = d }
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
// At n pending hook notifications, new requests wait for space or their
// context to end. In-flight outcomes, State and Reset can still progress.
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
	// closed. Changes arrive one at a time, in order, on whichever caller
	// is delivering. The hook may call State and Reset but must not wait
	// on a request through this transport (see WithMaxBreakers).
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
	self := &breaker{}
	if t.ratioSet {
		self.window = newOutcomeWindow(t.failureWindow)
	}
	st := gobreaker.Settings{
		Name:        o.String(),
		MaxRequests: uint32(t.successThreshold),
		Timeout:     t.openTimeout,
		ReadyToTrip: func(c gobreaker.Counts) bool {
			readyToTrip := c.ConsecutiveFailures >= uint32(t.failureThreshold) || t.failsTooOften(self)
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
		self.epoch++
		if self.window != nil {
			self.window.clear()
		}
		// A request admitted before its breaker was evicted or Reset
		// completes against the old breaker; its transitions describe
		// a state the origin no longer has, so they are not reported.
		current, ok := t.breakers.Peek(o)
		if ok && current == self {
			self.recorded = stateOf(to)
			t.record(o, stateOf(from), self.recorded)
		}
	}
	self.TwoStepCircuitBreaker = gobreaker.NewTwoStepCircuitBreaker[struct{}](st)
	return self
}

// failsTooOften reports whether b's window has reached the failure ratio.
func (t *Transport) failsTooOften(b *breaker) bool {
	if b.window == nil {
		return false
	}
	total := b.window.total()
	if total.requests < t.ratioRequests {
		return false
	}
	failing := float64(total.failures) / float64(total.requests)
	reached := failing >= t.failureRatio
	return reached
}

// evicted records a dropped breaker's implicit return to closed.
func (t *Transport) evicted(o origin.Origin, b *breaker) {
	if b.recorded != StateClosed {
		t.record(o, b.recorded, StateClosed)
	}
}

// record queues a state change for the hook. The caller holds stateMu, as
// every breaker operation does.
func (t *Transport) record(o origin.Origin, from, to State) {
	t.changes = append(t.changes, stateChange{origin: o, from: from, to: to})
}

// A single caller drains the queue outside stateMu. Claim one change at
// a time so that a panicking hook cannot discard the rest of the queue.
func (t *Transport) report() {
	for {
		t.stateMu.Lock()
		if t.reporting || len(t.changes) == 0 {
			t.stateMu.Unlock()
			return
		}
		t.reporting = true
		change := t.changes[0]
		t.changes[0] = stateChange{}
		t.changes = t.changes[1:]
		t.stateMu.Unlock()
		t.deliver(change)
	}
}

func (t *Transport) deliver(change stateChange) {
	defer func() {
		t.stateMu.Lock()
		t.reporting = false
		if t.room != nil {
			close(t.room)
			t.room = nil
		}
		t.stateMu.Unlock()
	}()
	t.hook.OnCircuitStateChange(change.origin, change.from, change.to)
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := origin.Of(req.URL)
	done, err := t.admit(req.Context(), o)
	if err != nil {
		httpbody.CloseRequestBody(req)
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

// Stop admitting before the backlog can grow with request count. With
// admissions paused, each retained breaker can finish only its current
// generation, time out to half-open and be reset. Later completions from
// that generation are ignored. State and Reset never wait on the hook.
func (t *Transport) admit(ctx context.Context, o origin.Origin) (func(error), error) {
	for {
		t.stateMu.Lock()
		if len(t.changes) < t.maxBreakers {
			b := t.breakers.Get(o)
			done, err := b.Allow()
			if err == nil && b.window != nil {
				done = b.counting(done)
			}
			t.stateMu.Unlock()
			t.report()
			if err != nil {
				err = &openError{origin: o}
			}
			return done, err
		}
		if !t.reporting {
			t.stateMu.Unlock()
			t.report()
			continue
		}
		if t.room == nil {
			t.room = make(chan struct{})
		}
		room := t.room
		t.stateMu.Unlock()
		select {
		case <-room:
		case <-ctx.Done():
		}
		err := ctx.Err()
		if err != nil {
			return nil, err
		}
	}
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

// openError is ErrOpen for one origin. It builds its text when read: an open
// circuit rejects every request, and few of those errors are printed.
type openError struct{ origin origin.Origin }

func (e *openError) Error() string {
	text := ErrOpen.Error() + ": " + e.origin.String()
	return text
}

func (e *openError) Unwrap() error { return ErrOpen }
