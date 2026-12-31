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
	"github.com/ashtonian/pkg/httpx/internal/semantics"
	"github.com/ashtonian/pkg/httpx/origin"
	"golang.org/x/time/rate"
)

// ErrRateLimited is returned when the rate limit is exceeded, or when the
// server's pause still runs (WithServerPause).
var ErrRateLimited = errors.New("httpx: rate limit exceeded")

// DefaultMaxBuckets is how many origins a RateTransport keeps a bucket for.
const DefaultMaxBuckets = 1024

// RateTransport throttles requests with one token bucket per origin
// (scheme, host and port): each origin may send rps requests per second with
// bursts up to burst. At most DefaultMaxBuckets buckets are kept
// (WithMaxBuckets); the least recently used origin is dropped beyond that and
// starts with a full bucket on its next request. A request over the limit
// fails with ErrRateLimited, or waits for a token under WithWait. Under
// WithServerPause a 429 also closes its origin's bucket for as long as the
// server asks.
type RateTransport struct {
	base       http.RoundTripper
	rps        rate.Limit
	burst      int
	wait       bool
	maxBuckets int
	hook       RateHook

	serverPause   bool
	fallbackPause time.Duration // for a 429 that names no pause

	buckets *originstate.States[*bucket]
}

// bucket is one origin's token bucket. Under WithWait its lock keeps a
// reservation and its cancellation together: the limiter gives back a
// cancelled token only as far as no reservation was made after it, so one
// made in between would cost the origin a token that no request used.
//
// While the server's pause runs, the limiter's clock stands at its end: tokens
// are reserved and given back as of that time, so the requests that waited out
// the pause leave at the bucket's rate and burst, not all at once.
type bucket struct {
	mu          sync.Mutex
	limiter     *rate.Limiter
	pausedUntil time.Time // only ever moves later
}

// opens is when the bucket can next grant a token: now, or the end of a pause
// that still runs. The caller holds mu.
func (b *bucket) opens(now time.Time) time.Time {
	if b.pausedUntil.After(now) {
		return b.pausedUntil
	}
	return now
}

// pause closes the bucket until until, or until a pause already set ends when
// that is later.
func (b *bucket) pause(until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if until.After(b.pausedUntil) {
		b.pausedUntil = until
	}
}

// pauseLeft is how much of a pause still runs at now.
func (b *bucket) pauseLeft(now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	left := b.opens(now).Sub(now)
	return left
}

// allow takes a token at now, and reports whether there was one to take.
func (b *bucket) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pausedUntil.After(now) {
		return false
	}
	allowed := b.limiter.AllowN(now, 1)
	return allowed
}

// reserve takes a token at now for a request that can wait no longer than
// limit, and returns the reservation and how long the request waits for it.
// When that is longer than limit it takes nothing and reports false.
func (b *bucket) reserve(now time.Time, limit time.Duration) (*rate.Reservation, time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	opens := b.opens(now)
	// NewRate refuses a burst below 1, so the limiter always grants one token.
	reservation := b.limiter.ReserveN(opens, 1)
	wait := reservation.DelayFrom(now)
	if wait > limit {
		reservation.CancelAt(opens)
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
	opens := b.opens(time.Now())
	reservation.CancelAt(opens)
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
	if t.fallbackPause < 0 {
		errs = append(errs, cfgerr.Invalid("rate limit: WithServerPause must be >= 0, got %s", t.fallbackPause))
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

// WithServerPause makes a 429 (Too Many Requests) hold back every request to
// its origin, not only the one it answered: the origin's bucket stays closed
// for as long as the Retry-After header asks, in seconds or as a date, or for
// fallback when the header is missing or cannot be read. A fallback of 0 sets
// no pause for such a 429. A later 429 can only make the pause end later.
// Nothing caps a pause the server names.
//
// A request that comes during the pause is one over the limit: it fails with
// ErrRateLimited, or under WithWait waits for a token after the pause. One
// that was already waiting for a token looks again when that token comes, and
// waits on or is refused then. Requests already sent are not affected. The
// pause is kept with the origin's bucket, so an origin dropped at the
// WithMaxBuckets bound loses it.
//
// Only a 429 pauses. A 503 with Retry-After says that the server is down, not
// that this client is over its limit: the retry layer and the breaker handle
// it.
func WithServerPause(fallback time.Duration) RateOption {
	rateLimitOption := func(t *RateTransport) {
		t.serverPause = true
		t.fallbackPause = fallback
	}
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
	// deadline does not wait: OnRateLimited reports it. When a 429 pauses the
	// origin while a request waits (WithServerPause), that request reports a
	// second time, with the time added to its wait.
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
	err := t.takeToken(req, o, b)
	if err != nil {
		httpbody.CloseRequestBody(req)
		if errors.Is(err, ErrRateLimited) {
			t.hook.OnRateLimited(req)
		}
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if t.serverPause && err == nil && resp.StatusCode == http.StatusTooManyRequests {
		t.pause(o, resp)
	}
	return resp, err
}

// pause closes o's bucket for as long as resp, a 429, asks.
func (t *RateTransport) pause(o origin.Origin, resp *http.Response) {
	length, named := semantics.RetryAfter(resp.Header)
	if !named {
		length = t.fallbackPause
	}
	until := time.Now().Add(length)
	// Looked up again: the bucket the request took its token from can have
	// been dropped while the request was out.
	b := t.buckets.Get(o)
	b.pause(until)
}

// takeToken takes a token of b for req, waiting for one under WithWait. Its
// error matches ErrRateLimited when req may not be sent.
func (t *RateTransport) takeToken(req *http.Request, o origin.Origin, b *bucket) error {
	if t.wait {
		err := t.waitForToken(req, o, b)
		return err
	}
	now := time.Now()
	if b.allow(now) {
		return nil
	}
	left := b.pauseLeft(now)
	if left > 0 {
		err := fmt.Errorf("%w: %s: the server asked for a pause, which ends in %s", ErrRateLimited, o, left)
		return err
	}
	err := fmt.Errorf("%w: %s", ErrRateLimited, o)
	return err
}

// waitForToken takes a token of b for req, waiting for it when none is free.
// Its error matches ErrRateLimited when the wait would pass req's deadline,
// and wraps the context's error when the context ended.
func (t *RateTransport) waitForToken(req *http.Request, o origin.Origin, b *bucket) error {
	for {
		err := t.waitForReservation(req, o, b)
		if err != nil {
			return err
		}
		// A 429 can pause the origin while the request waits. Its token then
		// came inside the pause, and it takes another for after it.
		left := b.pauseLeft(time.Now())
		if left == 0 {
			return nil
		}
	}
}

// waitForReservation reserves a token of b for req and waits until it comes.
func (t *RateTransport) waitForReservation(req *http.Request, o origin.Origin, b *bucket) error {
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
