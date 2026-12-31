// Package limit bounds what a client sends: [NewConcurrency] the requests in
// flight at once, [NewRate] the requests per second to each origin.
//
// A request beyond the concurrency limit waits for a slot until its context
// ends, or fails with [ErrAcquireTimeout] after [WithAcquireTimeout]. It holds
// the slot until its response body is read to the end or closed.
//
// A request over the rate fails with [ErrRateLimited], or waits for a token
// under [WithWait]. [WithServerPause] holds an origin's requests back for as
// long as its 429 asks.
package limit

import (
	"errors"
	"net/http"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
)

// ErrAcquireTimeout is returned when acquiring a slot times out.
var ErrAcquireTimeout = errors.New("httpx: limiter acquire timeout")

// ConcurrencyTransport limits concurrent in-flight requests. A request holds its
// slot from before it is sent until its response body is read to the end or
// closed; callers must close response bodies to free their slot.
type ConcurrencyTransport struct {
	base    http.RoundTripper
	sem     chan struct{}
	timeout time.Duration
	hook    ConcurrencyHook
}

// ConcurrencyOption configures a ConcurrencyTransport.
type ConcurrencyOption func(*ConcurrencyTransport)

// NewConcurrency creates a new concurrency limiter transport.
func NewConcurrency(base http.RoundTripper, maxConcurrent int, opts ...ConcurrencyOption) (*ConcurrencyTransport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("limiter: base transport is nil")
		return nil, err
	}
	if maxConcurrent < 1 {
		err := cfgerr.Invalid("limiter: max concurrent requests must be >= 1, got %d", maxConcurrent)
		return nil, err
	}

	t := &ConcurrencyTransport{
		base: base,
		sem:  make(chan struct{}, maxConcurrent),
	}

	for _, opt := range opts {
		opt(t)
	}
	if t.timeout < 0 {
		err := cfgerr.Invalid("limiter: WithAcquireTimeout must be >= 0, got %s", t.timeout)
		return nil, err
	}
	if t.hook == nil {
		t.hook = noopConcurrencyHook{}
	}

	return t, nil
}

// WithAcquireTimeout sets the timeout for acquiring a slot.
// Default is 0 (wait until a slot is available or the request context ends).
func WithAcquireTimeout(d time.Duration) ConcurrencyOption {
	limiterOption := func(t *ConcurrencyTransport) {
		t.timeout = d
	}
	return limiterOption
}

// ConcurrencyHook receives a ConcurrencyTransport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook] includes
// it and says how a hook is called.
type ConcurrencyHook interface {
	// OnLimiterBlocked reports a request that found every concurrency slot
	// taken and waits for one. A wait that WithAcquireTimeout ends returns
	// ErrAcquireTimeout.
	OnLimiterBlocked(req *http.Request)
}

// noopConcurrencyHook is the hook of a transport given none.
type noopConcurrencyHook struct{}

func (noopConcurrencyHook) OnLimiterBlocked(*http.Request) {}

// WithConcurrencyHook sets the hook that receives blocked requests.
func WithConcurrencyHook(hook ConcurrencyHook) ConcurrencyOption {
	limiterOption := func(t *ConcurrencyTransport) {
		t.hook = hook
	}
	return limiterOption
}

// RoundTrip implements http.RoundTripper.
func (t *ConcurrencyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Try to acquire a slot
	err := t.acquire(req)
	if err != nil {
		httpbody.CloseRequestBody(req)
		return nil, err
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		t.release()
		return nil, err
	}
	// The slot is held until the caller is done with the body, so the cap
	// bounds concurrent downloads, not just requests awaiting headers.
	roundTrip := httpbody.ReleaseWhenDone(resp, t.release)
	return roundTrip, nil
}

func (t *ConcurrencyTransport) acquire(req *http.Request) error {
	// Fast path: try to acquire immediately
	select {
	case t.sem <- struct{}{}:
		return nil
	default:
		// Need to wait
	}

	t.hook.OnLimiterBlocked(req)
	ctx := req.Context()

	// Wait for a slot with optional timeout
	if t.timeout > 0 {
		timer := time.NewTimer(t.timeout)
		defer timer.Stop()

		select {
		case t.sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			err := ctx.Err()
			return err
		case <-timer.C:
			return ErrAcquireTimeout
		}
	}

	// No timeout - wait indefinitely
	select {
	case t.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		err := ctx.Err()
		return err
	}
}

func (t *ConcurrencyTransport) release() {
	<-t.sem
}

// Available returns the number of available slots.
func (t *ConcurrencyTransport) Available() int {
	available := cap(t.sem) - len(t.sem)
	return available
}

// InFlight returns the number of in-flight requests.
func (t *ConcurrencyTransport) InFlight() int {
	n := len(t.sem)
	return n
}

// Capacity returns the maximum number of concurrent requests.
func (t *ConcurrencyTransport) Capacity() int {
	capacity := cap(t.sem)
	return capacity
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *ConcurrencyTransport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *ConcurrencyTransport) Unwrap() http.RoundTripper { return t.base }
