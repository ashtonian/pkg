package limit

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/originstate"
	"github.com/ashtonian/pkg/httpx/origin"
	"golang.org/x/time/rate"
)

// ErrRateLimited is returned when the rate limit is exceeded.
var ErrRateLimited = errors.New("httpx: rate limit exceeded")

// DefaultMaxBuckets is how many origins a RateTransport keeps a bucket for.
const DefaultMaxBuckets = 1024

// RateTransport throttles requests with one token bucket per origin
// (scheme, host and port): each origin may send rps requests per second with
// bursts up to burst. At most DefaultMaxBuckets buckets are kept
// (WithMaxBuckets); the least recently used origin is dropped beyond that and
// starts with a full bucket on its next request. A request over the limit
// fails with ErrRateLimited, or waits for a token under WithWait.
type RateTransport struct {
	base       http.RoundTripper
	rps        rate.Limit
	burst      int
	wait       bool
	maxBuckets int
	hook       RateHook

	buckets *originstate.States[*bucket]
}

// bucket is one origin's token bucket. Under WithWait its lock keeps a
// reservation and its cancellation together: the limiter gives back a
// cancelled token only as far as no reservation was made after it, so one
// made in between would cost the origin a token that no request used.
type bucket struct {
	mu      sync.Mutex
	limiter *rate.Limiter
}

// reserve takes a token at now for a request that can wait no longer than
// limit, and returns the reservation and how long the request waits for it.
// When that is longer than limit it takes nothing and reports false.
func (b *bucket) reserve(now time.Time, limit time.Duration) (*rate.Reservation, time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// NewRate refuses a burst below 1, so the limiter always grants one token.
	reservation := b.limiter.ReserveN(now, 1)
	wait := reservation.DelayFrom(now)
	if wait > limit {
		reservation.CancelAt(now)
		return nil, wait, false
	}
	return reservation, wait, true
}

// giveBack cancels the reservation of a request that stopped waiting. Its
// token returns to the bucket unless a later request reserved one behind it,
// which keeps its place.
func (b *bucket) giveBack(reservation *rate.Reservation) {
	b.mu.Lock()
	defer b.mu.Unlock()
	reservation.Cancel()
}

// RateOption configures a RateTransport.
type RateOption func(*RateTransport)

// NewRate creates a per-origin rate limiting transport.
func NewRate(base http.RoundTripper, rps float64, burst int, opts ...RateOption) (*RateTransport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("rate limit: base transport is nil")
		return nil, err
	}
	t := &RateTransport{
		base:       base,
		rps:        rate.Limit(rps),
		burst:      burst,
		maxBuckets: DefaultMaxBuckets,
	}
	for _, opt := range opts {
		opt(t)
	}
	var errs []error
	if !(rps > 0) {
		errs = append(errs, cfgerr.Invalid("rate limit: requests per second must be > 0, got %v", rps))
	}
	if burst < 1 {
		errs = append(errs, cfgerr.Invalid("rate limit: burst must be >= 1, got %d", burst))
	}
	if t.maxBuckets < 1 {
		errs = append(errs, cfgerr.Invalid("rate limit: WithMaxBuckets must be >= 1, got %d", t.maxBuckets))
	}
	err := errors.Join(errs...)
	if err != nil {
		return nil, err
	}
	if t.hook == nil {
		t.hook = noopRateHook{}
	}
	t.buckets = originstate.New(t.maxBuckets, func(origin.Origin) *bucket {
		b := &bucket{limiter: rate.NewLimiter(t.rps, t.burst)}
		return b
	}, nil)
	return t, nil
}

// WithWait makes a request over the limit wait for a token instead of
// failing. The wait honours the request context; a wait that would outlast
// the context's deadline fails with ErrRateLimited at once, and takes no
// token. RateHook's OnRateWait reports each wait and its length.
func WithWait() RateOption {
	rateLimitOption := func(t *RateTransport) { t.wait = true }
	return rateLimitOption
}

// WithMaxBuckets caps how many origins keep a token bucket.
func WithMaxBuckets(n int) RateOption {
	rateLimitOption := func(t *RateTransport) { t.maxBuckets = n }
	return rateLimitOption
}

// RateHook receives a RateTransport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook]
// includes it and says how a hook is called.
type RateHook interface {
	// OnRateLimited reports a request the rate limiter refused with
	// ErrRateLimited.
	OnRateLimited(req *http.Request)
	// OnRateWait reports a request that found no token free under WithWait,
	// before it waits. wait is how long the limiter holds the request,
	// unless its context ends first. A request whose wait would pass its
	// deadline does not wait: OnRateLimited reports it.
	OnRateWait(req *http.Request, wait time.Duration)
}

// noopRateHook is the hook of a transport given none.
type noopRateHook struct{}

func (noopRateHook) OnRateLimited(*http.Request) {}

func (noopRateHook) OnRateWait(*http.Request, time.Duration) {}

// WithRateHook sets the hook that receives refused and waiting requests.
func WithRateHook(hook RateHook) RateOption {
	rateLimitOption := func(t *RateTransport) { t.hook = hook }
	return rateLimitOption
}

// RoundTrip implements http.RoundTripper.
func (t *RateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := origin.Of(req.URL)
	b := t.buckets.Get(o)
	if !t.wait {
		if !b.limiter.Allow() {
			httpbody.CloseRequestBody(req)
			t.hook.OnRateLimited(req)
			err := fmt.Errorf("%w: %s", ErrRateLimited, o)
			return nil, err
		}
		roundTrip, err := t.base.RoundTrip(req)
		return roundTrip, err
	}
	err := t.waitForToken(req, o, b)
	if err != nil {
		httpbody.CloseRequestBody(req)
		if errors.Is(err, ErrRateLimited) {
			t.hook.OnRateLimited(req)
		}
		return nil, err
	}
	roundTrip, err := t.base.RoundTrip(req)
	return roundTrip, err
}

// waitForToken takes a token of b for req, waiting for it when none is free.
// Its error matches ErrRateLimited when the wait would pass req's deadline,
// and wraps the context's error when the context ended.
func (t *RateTransport) waitForToken(req *http.Request, o origin.Origin, b *bucket) error {
	ctx := req.Context()
	ctxErr := ctx.Err()
	if ctxErr != nil {
		err := fmt.Errorf("httpx: rate limit wait for %s: %w", o, ctxErr)
		return err
	}
	now := time.Now()
	limit := rate.InfDuration
	deadline, bounded := ctx.Deadline()
	if bounded {
		limit = deadline.Sub(now)
	}
	reservation, wait, reserved := b.reserve(now, limit)
	if !reserved {
		// The deadline can pass between the check above and the reservation.
		ctxErr = ctx.Err()
		if ctxErr != nil {
			err := fmt.Errorf("httpx: rate limit wait for %s: %w", o, ctxErr)
			return err
		}
		err := fmt.Errorf("%w: %s: the next token is %s away, past the request's deadline", ErrRateLimited, o, wait)
		return err
	}
	if wait == 0 {
		return nil
	}
	// The timer starts first, so the hook's own time is part of the wait it
	// reports and not added to it.
	timer := time.NewTimer(wait)
	defer timer.Stop()
	t.hook.OnRateWait(req, wait)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		b.giveBack(reservation)
		ctxErr = ctx.Err()
		err := fmt.Errorf("httpx: rate limit wait for %s: %w", o, ctxErr)
		return err
	}
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *RateTransport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *RateTransport) Unwrap() http.RoundTripper { return t.base }
