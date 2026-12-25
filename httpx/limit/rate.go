package limit

import (
	"errors"
	"fmt"
	"net/http"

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

	buckets *originstate.States[*rate.Limiter]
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
	t.buckets = originstate.New(t.maxBuckets, func(origin.Origin) *rate.Limiter {
		limiter := rate.NewLimiter(t.rps, t.burst)
		return limiter
	}, nil)
	return t, nil
}

// WithWait makes a request over the limit wait for a token instead of
// failing. The wait honours the request context; a wait that would outlast
// the context's deadline fails with ErrRateLimited at once.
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
}

// noopRateHook is the hook of a transport given none.
type noopRateHook struct{}

func (noopRateHook) OnRateLimited(*http.Request) {}

// WithRateHook sets the hook that receives refused requests.
func WithRateHook(hook RateHook) RateOption {
	rateLimitOption := func(t *RateTransport) { t.hook = hook }
	return rateLimitOption
}

// RoundTrip implements http.RoundTripper.
func (t *RateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	o := origin.Of(req.URL)
	bucket := t.buckets.Get(o)
	if !t.wait {
		if !bucket.Allow() {
			httpbody.CloseRequestBody(req)
			t.hook.OnRateLimited(req)
			err := fmt.Errorf("%w: %s", ErrRateLimited, o)
			return nil, err
		}
		roundTrip, err := t.base.RoundTrip(req)
		return roundTrip, err
	}
	err := bucket.Wait(req.Context())
	if err != nil {
		httpbody.CloseRequestBody(req)
		ctxErr := req.Context().Err()
		if ctxErr != nil {
			err = fmt.Errorf("httpx: rate limit wait for %s: %w", o, ctxErr)
			return nil, err
		}
		t.hook.OnRateLimited(req)
		err = fmt.Errorf("%w: %s: %s", ErrRateLimited, o, err.Error())
		return nil, err
	}
	roundTrip, err := t.base.RoundTrip(req)
	return roundTrip, err
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *RateTransport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *RateTransport) Unwrap() http.RoundTripper { return t.base }
