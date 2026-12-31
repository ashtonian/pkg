// Package retry sends a request again when an attempt fails, and bounds how
// often.
//
// [New] retries with exponential backoff, jitter and Retry-After handling:
// three attempts by default, within the request's deadline.
// [WithAttemptTimeout] bounds each attempt, so that one a server never answers
// leaves time for the next.
//
// A request is sent again only when that is safe. It needs a body that can be
// replayed, and an idempotent method, an Idempotency-Key header, a context
// declared replay-safe ([WithReplaySafe]) or [WithNonIdempotent]. The server
// must deduplicate by the idempotency key for a write to be safe. A body of
// unknown length is recorded as it is sent, up to [WithMaxReplayBytes], and
// not buffered first.
//
// [NewHedging] sends a second copy of a request that is slow to answer and
// takes the first response; [NewAdaptiveHedging] takes its delay from the
// latency it observes. A [Budget] caps retries and hedges as a share of the
// requests an origin is sent, so that one which starts failing is not sent
// several times its normal load. [ResendCount] numbers each resend for the
// transports below.
package retry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/replay"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
	"github.com/ashtonian/pkg/httpx/transport"
)

// ErrAttemptTimeout is returned when the last attempt of a request outlasts
// WithAttemptTimeout.
var ErrAttemptTimeout = errors.New("httpx: attempt timeout")

// DefaultMaxReplayBytes is the largest request body Transport records,
// as the first attempt sends it, so it can re-send it. Requests that set
// GetBody are replayed without recording; a larger body without GetBody, or
// one the first attempt did not read to its end, is not retried.
const DefaultMaxReplayBytes int64 = 1 << 20

// IdempotencyKeyHeader is the request header that permits Transport to
// replay a non-idempotent request. The server must implement deduplication
// for that key; setting it alone does not make a write safe.
const IdempotencyKeyHeader = semantics.IdempotencyKeyHeader

// WithReplaySafe returns a copy of ctx declaring that a request made with it
// may be sent more than once: Transport replays it on a retryable
// failure whatever its method, as it replays an idempotent one. Declare it
// for a request whose repetition the server makes harmless, such as a read
// sent as a POST because its criteria do not fit in a URL. It deduplicates
// nothing: a write it declares runs once per attempt. The declaration holds
// for every request made with ctx or a context derived from it, so derive
// it for the one request; a token refresh the request starts
// (auth.RefreshingTokenSource) is a request of its own and does not inherit it.
func WithReplaySafe(ctx context.Context) context.Context {
	declared := replay.DeclareSafe(ctx)
	return declared
}

// Transport implements exponential backoff with jitter.
//
// Replay requires a replayable body and an idempotent method (including QUERY),
// Idempotency-Key, [WithReplaySafe] or [WithNonIdempotent]. The server
// must deduplicate writes. Attempts clone metadata and close their bodies.
// [WithAttemptTimeout] bounds each attempt.
type Transport struct {
	base           http.RoundTripper
	maxAttempts    int
	initialWait    time.Duration
	maxWait        time.Duration
	multiplier     float64
	jitter         float64
	attemptTimeout time.Duration
	retryIf        func(*http.Response, error) bool
	hook           Hook
	budget         *Budget
	nonIdempotent  bool
	maxReplayBytes int64
	configErrs     []error
}

// Option configures a Transport.
type Option func(*Transport)

// New creates a new retry transport.
//
// Defaults: 3 attempts, 100ms initial wait, 10s max wait, 2x multiplier, 10% jitter,
// 1 MiB recording bound for bodies without GetBody, no attempt timeout. Retries
// on 502, 503, 504, 429, connection reset/refused/aborted, broken pipe, EOF and
// timeouts: dial, TLS handshake, response header and [WithAttemptTimeout]. The
// end of the request's own context, by cancellation, deadline or
// http.Client.Timeout, is never retried.
//
// A server's Retry-After is the least the next attempt waits: the backoff
// applies when it is longer, and the jitter only adds to it.
//
// Without WithAttemptTimeout only the base transport's timeouts bound an
// attempt. Where they are as long as the overall timeout, as [github.com/ashtonian/pkg/httpx.NewClient]'s are
// by default, a server that never answers uses it all on the first attempt.
func New(base http.RoundTripper, opts ...Option) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("retry: base transport is nil")
		return nil, err
	}

	t := &Transport{
		base:           base,
		maxAttempts:    3,
		initialWait:    100 * time.Millisecond,
		maxWait:        10 * time.Second,
		multiplier:     2.0,
		jitter:         0.1,
		maxReplayBytes: DefaultMaxReplayBytes,
	}
	t.retryIf = IsRetryable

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
	return t, nil
}

func (t *Transport) validate() error {
	var errs []error
	if t.maxAttempts < 1 {
		errs = append(errs, cfgerr.Invalid("retry: WithMaxAttempts must be >= 1, got %d", t.maxAttempts))
	}
	if t.initialWait <= 0 {
		errs = append(errs, cfgerr.Invalid("retry: WithBackoff initial wait must be > 0, got %s", t.initialWait))
	}
	if t.maxWait < t.initialWait {
		errs = append(errs, cfgerr.Invalid("retry: WithBackoff max wait %s is below initial wait %s", t.maxWait, t.initialWait))
	}
	if !(t.multiplier >= 1) || math.IsInf(t.multiplier, 0) {
		errs = append(errs, cfgerr.Invalid("retry: WithBackoff multiplier must be a finite value >= 1, got %v", t.multiplier))
	}
	if !(t.jitter >= 0 && t.jitter <= 1) {
		errs = append(errs, cfgerr.Invalid("retry: WithJitter must be within [0, 1], got %v", t.jitter))
	}
	if t.attemptTimeout < 0 {
		errs = append(errs, cfgerr.Invalid("retry: WithAttemptTimeout must be >= 0, got %s", t.attemptTimeout))
	}
	if t.retryIf == nil {
		errs = append(errs, cfgerr.Invalid("retry: WithRetryIf requires a non-nil function"))
	}
	if t.maxReplayBytes < 0 {
		errs = append(errs, cfgerr.Invalid("retry: WithMaxReplayBytes must be >= 0, got %d", t.maxReplayBytes))
	}
	errs = append(errs, t.configErrs...)
	err := errors.Join(errs...)
	return err
}

// WithMaxAttempts sets the maximum number of attempts.
func WithMaxAttempts(n int) Option {
	retryOption := func(t *Transport) { t.maxAttempts = n }
	return retryOption
}

// WithBackoff sets the backoff parameters. max also bounds a server's
// Retry-After: a response asking for a longer pause is returned to the
// caller instead of retried.
func WithBackoff(initial, max time.Duration, multiplier float64) Option {
	retryOption := func(t *Transport) {
		t.initialWait = initial
		t.maxWait = max
		t.multiplier = multiplier
	}
	return retryOption
}

// WithJitter sets the jitter factor (0.0-1.0): how far a wait may move from
// its computed backoff, either way, or beyond a server's Retry-After, only up.
func WithJitter(jitter float64) Option {
	retryOption := func(t *Transport) { t.jitter = jitter }
	return retryOption
}

// WithAttemptTimeout bounds each attempt, the only one of a request that may
// not be replayed included, from when it is sent until its response headers
// arrive; reading the body is not bounded. Uploading the request body counts,
// as does time an attempt spends waiting in a layer inside the retry, such as
// httpx.WithConcurrencyLimit's for a slot. An attempt that runs out is retried like any other
// timeout, and the last one fails with ErrAttemptTimeout. Leave room for every
// attempt and its backoff within the overall timeout. The default, 0, sets no
// bound; [github.com/ashtonian/pkg/httpx.NewStandard] sets 9 seconds.
func WithAttemptTimeout(d time.Duration) Option {
	retryOption := func(t *Transport) { t.attemptTimeout = d }
	return retryOption
}

// WithRetryOn sets the status codes that trigger a retry, replacing the
// default 429, 502, 503 and 504; transient network errors still retry. It
// sets the same predicate as WithRetryIf, so the last of the two applies.
func WithRetryOn(codes ...int) Option {
	retryOption := func(t *Transport) {
		codeSet := make(map[int]bool, len(codes))
		for _, code := range codes {
			if code < 100 || code > 599 {
				t.configErrs = append(t.configErrs, cfgerr.Invalid("retry: WithRetryOn status %d is not an HTTP status code", code))
				continue
			}
			codeSet[code] = true
		}
		t.retryIf = func(resp *http.Response, err error) bool {
			if err != nil {
				retryable := isRetryableError(err)
				return retryable
			}
			ok := codeSet[resp.StatusCode]
			return ok
		}
	}
	return retryOption
}

// WithRetryIf sets a custom retry condition, replacing the default statuses
// and network-error rule. It sets the same predicate as WithRetryOn, so the
// last of the two applies. Safe replay and body availability still decide
// whether a retry can be sent. Call [IsRetryable] from fn to extend the default.
func WithRetryIf(fn func(*http.Response, error) bool) Option {
	retryOption := func(t *Transport) { t.retryIf = fn }
	return retryOption
}

// WithNonIdempotent also replays non-idempotent requests (POST, PATCH,
// ...) that carry no Idempotency-Key. Use it only when the server
// deduplicates repeated requests; otherwise an ambiguous failure can execute
// the operation more than once.
func WithNonIdempotent() Option {
	retryOption := func(t *Transport) { t.nonIdempotent = true }
	return retryOption
}

// WithMaxReplayBytes caps how much of a request body without GetBody is
// recorded, as the first attempt sends it, for replay. A larger body is sent
// once.
func WithMaxReplayBytes(n int64) Option {
	retryOption := func(t *Transport) { t.maxReplayBytes = n }
	return retryOption
}

// Hook receives a Transport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook] includes it
// and says how a hook is called.
type Hook interface {
	// OnRetry reports a scheduled retry before the cancellable backoff.
	// cause groups the failure; err is nil for a retried status.
	OnRetry(req *http.Request, attempt int, cause Cause, err error)
	// OnRetryBudgetExhausted reports a retry of req that its Budget
	// did not allow: the caller gets the failed attempt's response or error.
	OnRetryBudgetExhausted(req *http.Request)
	// OnAttempt reports attempt number attempt of req ending, the first being
	// 1, with how long it took to return response headers or fail. Every request
	// has at least one, those never retried included, and it is reported before
	// the OnRetry it causes. A hook must not read or close resp.Body.
	OnAttempt(req *http.Request, attempt int, resp *http.Response, duration time.Duration, err error)
}

// noopHook is the hook of a transport given none.
type noopHook struct{}

func (noopHook) OnRetry(*http.Request, int, Cause, error) {}

func (noopHook) OnRetryBudgetExhausted(*http.Request) {}

func (noopHook) OnAttempt(*http.Request, int, *http.Response, time.Duration, error) {}

// WithHook sets the hook that receives retry events.
func WithHook(hook Hook) Option {
	retryOption := func(t *Transport) { t.hook = hook }
	return retryOption
}

// WithBudget makes every retry spend from budget, and stops retrying a
// request when its origin's budget has none left: the caller gets the
// response or error of the attempt that failed, and the hook receives
// OnRetryBudgetExhausted. Every request this transport sends counts towards
// the budget. The attempt limit, the replay rules, Retry-After and the
// deadline are checked first, so a retry that would not be sent spends
// nothing. A nil budget is none.
func WithBudget(budget *Budget) Option {
	retryOption := func(t *Transport) { t.budget = budget }
	return retryOption
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	counted := req
	if t.budget != nil {
		counted = t.budget.count(req)
	}
	resp, err := t.retry(counted)
	return resp, err
}

// retry sends req, and again while its failures can and may be retried.
func (t *Transport) retry(req *http.Request) (*http.Response, error) {
	if t.maxAttempts == 1 || len(req.Trailer) != 0 || !t.replaySafe(req) {
		resp, err := t.sendAttempt(req, 1)
		return resp, err
	}

	sends := trackResends(req.Context())
	first := req.Clone(sends)
	body := replay.NewBody(first, t.maxReplayBytes)

	attemptReq := first
	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			var err error
			// A retry repeats a request: a budget below must not count it
			// as one, and a transport below can tell which resend it is.
			resendCtx := asResend(sends)
			resend := req.WithContext(resendCtx)
			attemptReq, err = body.Next(resend)
			if err != nil {
				err = fmt.Errorf("httpx: retry: %w", err)
				return nil, err
			}
		}

		resp, err := t.sendAttempt(attemptReq, attempt)
		if errors.Is(err, transport.ErrDestinationRefused) || !t.retryIf(resp, err) {
			return resp, err
		}
		ctxErr := req.Context().Err()
		if ctxErr != nil {
			if err != nil {
				// The attempt's own error says where the time went.
				return resp, err
			}
			if resp != nil {
				httpbody.DrainAndClose(req.Context(), resp.Body, httpbody.MaxDiscardBytes)
			}
			return nil, ctxErr
		}
		if attempt >= t.maxAttempts {
			return resp, err
		}
		if !body.Ready() {
			// The first attempt did not read the whole body within the
			// replay limit — it was larger, or the server answered before
			// reading it — so there is nothing to send again.
			return resp, err
		}
		wait, ok := t.backoff(req.Context(), attempt, resp)
		if !ok {
			// The server asked for a longer pause than this transport or the
			// request deadline allows; hand the response back unretried.
			return resp, err
		}
		if t.budget != nil {
			allowed := t.budget.allow(req)
			if !allowed {
				t.hook.OnRetryBudgetExhausted(req)
				return resp, err
			}
		}

		cause := classifyRetryCause(resp, err)
		t.hook.OnRetry(req, attempt, cause, err)
		httpbody.DrainResponse(req.Context(), resp)
		err = sleep(req.Context(), wait)
		if err != nil {
			return nil, err
		}
	}
}

// sendAttempt sends req as the attempt-th attempt and reports how it ended.
func (t *Transport) sendAttempt(req *http.Request, attempt int) (*http.Response, error) {
	start := time.Now()
	resp, err := t.sendWithin(req, attempt)
	t.hook.OnAttempt(req, attempt, resp, time.Since(start), err)
	return resp, err
}

// sendWithin sends req, within the attempt timeout when there is one. The
// timeout ends with the response headers, but the attempt's context lives until
// the caller is done with the body, which could not be read once it is
// cancelled.
func (t *Transport) sendWithin(req *http.Request, attempt int) (*http.Response, error) {
	if t.attemptTimeout == 0 {
		resp, err := t.base.RoundTrip(req)
		return resp, err
	}

	timeoutErr := &attemptTimeoutError{attempt: attempt, timeout: t.attemptTimeout}
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(t.attemptTimeout, func() { cancel(timeoutErr) })
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	stopped := timer.Stop()
	if !stopped {
		// The timer's own cancel may still be on its way; this one settles the cause.
		cancel(timeoutErr)
	}

	timedOut := errors.Is(context.Cause(ctx), timeoutErr)
	if timedOut {
		if resp != nil {
			httpbody.DrainAndClose(ctx, resp.Body, httpbody.MaxDiscardBytes)
		}
		callerErr := req.Context().Err()
		if callerErr != nil {
			return nil, callerErr
		}
		return nil, timeoutErr
	}
	if err != nil {
		cancel(nil)
		return resp, err
	}
	resp = httpbody.ReleaseWhenDone(resp, func() { cancel(nil) })
	return resp, nil
}

// attemptTimeoutError is the failure of an attempt that WithAttemptTimeout
// ended. Like net/http's own timeouts it is a net.Error that matches
// context.DeadlineExceeded.
type attemptTimeoutError struct {
	attempt int
	timeout time.Duration
}

func (e *attemptTimeoutError) Error() string {
	msg := fmt.Sprintf("%s: attempt %d had no response headers after %s", ErrAttemptTimeout, e.attempt, e.timeout)
	return msg
}

func (e *attemptTimeoutError) Is(target error) bool {
	ok := target == ErrAttemptTimeout || target == context.DeadlineExceeded
	return ok
}

func (e *attemptTimeoutError) Timeout() bool { return true }

func (e *attemptTimeoutError) Temporary() bool { return true }

// replaySafe reports whether req may be sent more than once.
func (t *Transport) replaySafe(req *http.Request) bool {
	replaySafe := t.nonIdempotent || isIdempotent(req.Method) || req.Header.Get(IdempotencyKeyHeader) != "" || replay.DeclaredSafe(req.Context())
	return replaySafe
}

// IsRetryable is the condition a Transport retries on unless [WithRetryIf] or
// [WithRetryOn] sets another: a 429, 502, 503 or 504, or a transient network
// failure. That is a connection reset, refused or aborted, a broken pipe, an EOF
// or a timeout; a cancellation is none. resp is not read, and is nil when err is
// not.
//
// It cannot tell the end of the request's own context, which matches
// context.DeadlineExceeded as the transport's timeouts do. A Transport checks
// that itself.
func IsRetryable(resp *http.Response, err error) bool {
	if err != nil {
		retryable := isRetryableError(err)
		return retryable
	}
	if resp == nil {
		return false
	}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable,
		http.StatusGatewayTimeout, http.StatusTooManyRequests:
		return true
	}
	return false
}

// isRetryableError reports whether err is a transient network failure.
func isRetryableError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}

	// Typed comparisons: syscall.ECONNRESET / ECONNREFUSED / EPIPE cover the
	// kernel-level connection failures net/http surfaces wrapped, and
	// errors.Is unwraps through net.OpError → os.SyscallError → syscall.Errno.
	if errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	netErr, ok := errors.AsType[net.Error](err)
	if ok {
		isRetryableError := netErr.Timeout()
		return isRetryableError
	}
	return false
}

// backoff returns how long to wait before the next attempt: the exponential
// backoff, or the server's Retry-After when that is longer, with jitter on top
// so that the clients it was sent to do not all come back at once. It reports
// false when the Retry-After itself exceeds the configured max wait, or when
// the wait would outlast the request's deadline.
func (t *Transport) backoff(ctx context.Context, attempt int, resp *http.Response) (time.Duration, bool) {
	wait := t.exponential(attempt)
	least, ok := retryAfter(resp)
	if ok && least > t.maxWait {
		return 0, false
	}
	if ok && least > wait {
		wait = addJitter(least, t.jitter)
	}
	deadline, ok := ctx.Deadline()
	matched := ok && time.Until(deadline) < wait
	if matched {
		return 0, false
	}
	return wait, true
}

func (t *Transport) exponential(attempt int) time.Duration {
	wait := float64(t.initialWait) * math.Pow(t.multiplier, float64(attempt-1))
	if !(wait <= float64(t.maxWait)) { // also true for +Inf and NaN, which no conversion survives
		wait = float64(t.maxWait)
	}
	if t.jitter > 0 {
		jitterRange := wait * t.jitter
		wait = wait - jitterRange + (rand.Float64() * 2 * jitterRange)
	}
	if wait < 0 {
		wait = 0
	}
	if wait >= float64(t.maxWait) {
		// Large durations round up when converted to float64; MaxInt64
		// becomes 1<<63, which cannot be converted back to a Duration.
		// Return the original integer cap before converting the delay.
		return t.maxWait
	}
	exponential := time.Duration(wait)
	return exponential
}

// addJitter returns d plus a random part of d × jitter, at most the longest
// Duration.
func addJitter(d time.Duration, jitter float64) time.Duration {
	extra := float64(d) * jitter * rand.Float64()
	room := math.MaxInt64 - d
	if extra >= float64(room) {
		return math.MaxInt64
	}
	jittered := d + time.Duration(extra)
	return jittered
}

// ParseRetryAfter returns how long the Retry-After header of a response asks its
// caller to wait, given as seconds or as an HTTP-date. It reports false when
// there is none or it is neither. A date in the past is no wait, and a delay too
// long for a time.Duration is the longest one, so bound what you wait for: the
// server chose it.
func ParseRetryAfter(h http.Header) (time.Duration, bool) {
	wait, ok := semantics.RetryAfter(h)
	return wait, ok
}

// retryAfter returns the wait resp's Retry-After header asks for, if any. An
// attempt that failed without a response asks for none.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	wait, ok := ParseRetryAfter(resp.Header)
	return wait, ok
}

// classifyRetryCause buckets the (resp, err) pair into one of the
// Cause labels for hook reporting. Status checks are evaluated
// before err checks so a 502/503/504 with a downstream EOF still
// counts as a status retry, not a network retry.
func classifyRetryCause(resp *http.Response, err error) Cause {
	if resp != nil {
		switch resp.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable,
			http.StatusGatewayTimeout, http.StatusTooManyRequests:
			return CauseStatus
		}
	}
	if err == nil {
		return CauseUnknown
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return CauseTimeout
	}
	if errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return CauseNetwork
	}
	return CauseUnknown
}

func isIdempotent(method string) bool {
	idempotent := semantics.IsSafeMethod(method) || method == http.MethodPut || method == http.MethodDelete
	return idempotent
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		err := ctx.Err()
		return err
	case <-timer.C:
		return nil
	}
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }

// Cause groups retries into status, network, timeout or unknown causes.
// The status category combines HTTP 429, 502, 503 and 504; it does not
// distinguish rate-limit responses from server failures.
type Cause string

// Cause values.
const (
	// CauseStatus — server returned a retryable HTTP status
	// (502/503/504/429).
	CauseStatus Cause = "status"
	// CauseNetwork — network-level error (connection reset,
	// connection refused, broken pipe, EOF).
	CauseNetwork Cause = "network"
	// CauseTimeout — net.Error.Timeout() was true: a dial, TLS
	// handshake or response header timeout, or WithAttemptTimeout's.
	CauseTimeout Cause = "timeout"
	// CauseUnknown — retryIf returned true but the cause didn't
	// match any of the above. Caller's custom retry condition.
	CauseUnknown Cause = "unknown"
)
