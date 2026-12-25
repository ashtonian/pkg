package httpx

import (
	"net/http"
	"time"
)

// LimiterTransport limits concurrent in-flight requests. A request holds its
// slot from before it is sent until its response body is read to the end or
// closed; callers must close response bodies to free their slot.
type LimiterTransport struct {
	base    http.RoundTripper
	sem     chan struct{}
	timeout time.Duration
	hook    LimiterHook
}

// LimiterOption configures a LimiterTransport.
type LimiterOption func(*LimiterTransport)

// NewLimiterTransport creates a new concurrency limiter transport.
func NewLimiterTransport(base http.RoundTripper, maxConcurrent int, opts ...LimiterOption) (*LimiterTransport, error) {
	if isNil(base) {
		err := invalidConfig("limiter: base transport is nil")
		return nil, err
	}
	if maxConcurrent < 1 {
		err := invalidConfig("limiter: max concurrent requests must be >= 1, got %d", maxConcurrent)
		return nil, err
	}

	t := &LimiterTransport{
		base: base,
		sem:  make(chan struct{}, maxConcurrent),
	}

	for _, opt := range opts {
		opt(t)
	}
	if t.timeout < 0 {
		err := invalidConfig("limiter: WithAcquireTimeout must be >= 0, got %s", t.timeout)
		return nil, err
	}
	if t.hook == nil {
		t.hook = noopLimiterHook{}
	}

	return t, nil
}

// WithAcquireTimeout sets the timeout for acquiring a slot.
// Default is 0 (wait until a slot is available or the request context ends).
func WithAcquireTimeout(d time.Duration) LimiterOption {
	limiterOption := func(t *LimiterTransport) {
		t.timeout = d
	}
	return limiterOption
}

// LimiterHook receives a LimiterTransport's events. [MetricsHook] includes
// it and says how a hook is called.
type LimiterHook interface {
	// OnLimiterBlocked reports a request that found every concurrency slot
	// taken and waits for one. A wait that WithAcquireTimeout ends returns
	// ErrLimiterTimeout.
	OnLimiterBlocked(req *http.Request)
}

// noopLimiterHook is the hook of a transport given none.
type noopLimiterHook struct{}

func (noopLimiterHook) OnLimiterBlocked(*http.Request) {}

// WithLimiterHook sets the hook that receives blocked requests.
func WithLimiterHook(hook LimiterHook) LimiterOption {
	limiterOption := func(t *LimiterTransport) {
		t.hook = hook
	}
	return limiterOption
}

// RoundTrip implements http.RoundTripper.
func (t *LimiterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Try to acquire a slot
	err := t.acquire(req)
	if err != nil {
		closeRequestBody(req)
		return nil, err
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		t.release()
		return nil, err
	}
	// The slot is held until the caller is done with the body, so the cap
	// bounds concurrent downloads, not just requests awaiting headers.
	roundTrip := releaseWhenBodyDone(resp, t.release)
	return roundTrip, nil
}

func (t *LimiterTransport) acquire(req *http.Request) error {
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
			return ErrLimiterTimeout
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

func (t *LimiterTransport) release() {
	<-t.sem
}

// Available returns the number of available slots.
func (t *LimiterTransport) Available() int {
	available := cap(t.sem) - len(t.sem)
	return available
}

// InFlight returns the number of in-flight requests.
func (t *LimiterTransport) InFlight() int {
	n := len(t.sem)
	return n
}

// Capacity returns the maximum number of concurrent requests.
func (t *LimiterTransport) Capacity() int {
	capacity := cap(t.sem)
	return capacity
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *LimiterTransport) CloseIdleConnections() { closeIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *LimiterTransport) Unwrap() http.RoundTripper { return t.base }
