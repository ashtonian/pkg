package retry

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/replay"
)

// HedgingTransport implements request hedging for tail latency reduction.
type HedgingTransport struct {
	base    http.RoundTripper
	delay   time.Duration
	max     int
	hedgeIf func(*http.Request) bool
	hook    HedgingHook
	budget  *Budget
}

// HedgingOption configures a HedgingTransport.
type HedgingOption func(*HedgingTransport)

// NewHedging creates a new hedging transport.
//
// delay is the time to wait before sending a hedge request.
// By default, up to 2 concurrent requests are allowed.
func NewHedging(base http.RoundTripper, delay time.Duration, opts ...HedgingOption) (*HedgingTransport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("hedging: base transport is nil")
		return nil, err
	}
	if delay <= 0 {
		err := cfgerr.Invalid("hedging: delay must be > 0, got %s", delay)
		return nil, err
	}

	t := &HedgingTransport{
		base:  base,
		delay: delay,
		max:   2,
	}

	// Default: only hedge GET requests
	t.hedgeIf = func(req *http.Request) bool {
		ok := req.Method == http.MethodGet
		return ok
	}

	for _, opt := range opts {
		opt(t)
	}
	err := t.validate()
	if err != nil {
		return nil, err
	}
	if t.hook == nil {
		t.hook = noopHedgingHook{}
	}

	return t, nil
}

func (t *HedgingTransport) validate() error {
	var errs []error
	if t.max < 2 {
		errs = append(errs, cfgerr.Invalid("hedging: WithMaxHedgedRequests must be >= 2, got %d", t.max))
	}
	if t.hedgeIf == nil {
		errs = append(errs, cfgerr.Invalid("hedging: WithHedgeIf requires a non-nil function"))
	}
	err := errors.Join(errs...)
	return err
}

// WithMaxHedgedRequests sets how many attempts one call may launch, the
// first included; at least 2, the default.
func WithMaxHedgedRequests(n int) HedgingOption {
	hedgingOption := func(t *HedgingTransport) {
		t.max = n
	}
	return hedgingOption
}

// WithHedgeIf sets a function to determine whether to hedge a request.
func WithHedgeIf(fn func(*http.Request) bool) HedgingOption {
	hedgingOption := func(t *HedgingTransport) {
		t.hedgeIf = fn
	}
	return hedgingOption
}

// HedgingHook receives a HedgingTransport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook] includes
// it and says how a hook is called.
type HedgingHook interface {
	// OnHedge reports a hedge sent for req. attempt counts the attempts
	// launched for the call, so the first hedge is 2.
	OnHedge(req *http.Request, attempt int)
	// OnHedgeWon reports that the response returned for req came from a
	// hedge, the attempt-th attempt, and not from the first.
	OnHedgeWon(req *http.Request, attempt int)
	// OnHedgeBudgetExhausted reports a hedge of req that its Budget
	// did not allow: the call goes on with the attempts already sent.
	OnHedgeBudgetExhausted(req *http.Request)
}

// noopHedgingHook is the hook of a transport given none.
type noopHedgingHook struct{}

func (noopHedgingHook) OnHedge(*http.Request, int) {}

func (noopHedgingHook) OnHedgeWon(*http.Request, int) {}

func (noopHedgingHook) OnHedgeBudgetExhausted(*http.Request) {}

// WithHedgingHook sets the hook that receives hedging events.
func WithHedgingHook(hook HedgingHook) HedgingOption {
	hedgingOption := func(t *HedgingTransport) {
		t.hook = hook
	}
	return hedgingOption
}

// WithHedgingBudget makes every hedge spend from budget, and sends none for
// a request when its origin's budget has none left: the call goes on with
// the attempts already sent, and the hook receives OnHedgeBudgetExhausted.
// Every request this transport sends counts towards the budget, hedged or
// not. A nil budget is none.
func WithHedgingBudget(budget *Budget) HedgingOption {
	hedgingOption := func(t *HedgingTransport) {
		t.budget = budget
	}
	return hedgingOption
}

// counted is req counted as a request by the budget, when there is one.
func (t *HedgingTransport) counted(req *http.Request) *http.Request {
	if t.budget == nil {
		return req
	}
	counted := t.budget.count(req)
	return counted
}

// RoundTrip implements http.RoundTripper.
//
// Each attempt runs under its own cancellable context. The first attempt to
// return a response wins: every other attempt is cancelled and its response,
// if one still arrives, is drained and closed. The winner's context stays
// alive until the caller finishes with its body, so a delayed or streaming
// body stays readable.
func (t *HedgingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	counted := t.counted(req)
	if !t.eligible(counted) {
		roundTrip, err := t.base.RoundTrip(counted)
		return roundTrip, err
	}
	roundTrip, err := t.hedge(counted, t.delay)
	return roundTrip, err
}

func (t *HedgingTransport) eligible(req *http.Request) bool {
	eligible := t.hedgeIf(req) && replay.CanReplayImmediately(req)
	return eligible
}

// hedge sends an eligible req, launching a further attempt each delay
// while one is pending, up to the cap.
func (t *HedgingTransport) hedge(req *http.Request, delay time.Duration) (*http.Response, error) {
	sends := trackResends(req.Context())

	type result struct {
		attempt int
		resp    *http.Response
		err     error
	}
	results := make(chan result, t.max)   // one slot per attempt: senders never block
	var cancels []context.CancelCauseFunc // indexed by attempt; only this goroutine touches it
	// open returns the context of one more attempt, which launch then sends.
	open := func(parent context.Context) context.Context {
		ctx, cancel := context.WithCancelCause(parent)
		cancels = append(cancels, cancel)
		return ctx
	}
	launch := func(attemptReq *http.Request) {
		attempt := len(cancels) - 1
		go func() {
			resp, err := t.base.RoundTrip(attemptReq) //nolint:bodyclose // the caller closes the winner, abandon the others
			results <- result{attempt: attempt, resp: resp, err: err}
		}()
	}
	// abandon cancels every attempt except keep and cleans up the responses
	// still in flight, so no loser's body or context outlives the call.
	abandon := func(keep, pending int) {
		// When the request's context has ended, this can overtake its own
		// cancellation of the attempts, so pass on its cause: a breaker below
		// tells WithAttemptTimeout from the caller by it. Nil until then.
		cause := context.Cause(req.Context())
		for i, cancel := range cancels {
			if i != keep {
				cancel(cause)
			}
		}
		go func() {
			for range pending {
				r := <-results
				httpbody.DrainResponse(req.Context(), r.resp)
			}
		}()
	}

	firstCtx := open(sends)
	first := req.Clone(firstCtx)
	body := replay.NewBody(first, 0)
	launch(first)
	pending := 1
	timer := time.NewTimer(delay)
	defer timer.Stop()

	for {
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				abandon(r.attempt, pending)
				if r.attempt > 0 {
					t.hook.OnHedgeWon(req, r.attempt+1)
				}
				release := func() { cancels[r.attempt](nil) }
				hedge := httpbody.ReleaseWhenDone(r.resp, release)
				return hedge, nil
			}
			cancels[r.attempt](nil)
			if pending == 0 {
				return nil, r.err
			}

		case <-timer.C:
			if len(cancels) >= t.max {
				continue
			}
			if t.budget != nil {
				allowed := t.budget.allow(req)
				if !allowed {
					// The timer is not set again: this call gets no further
					// hedge.
					t.hook.OnHedgeBudgetExhausted(req)
					continue
				}
			}
			next, err := body.Next(req.Context(), req)
			if err != nil {
				// No further hedge can be built; keep waiting on those in flight.
				continue
			}
			// A hedge repeats a request: a budget below must not count it
			// as one, and a transport below can tell which resend it is.
			resend := asResend(sends)
			hedgeCtx := open(resend)
			launch(next.WithContext(hedgeCtx))
			pending++
			t.hook.OnHedge(req, len(cancels))
			if len(cancels) < t.max {
				timer.Reset(delay)
			}

		case <-req.Context().Done():
			abandon(-1, pending)
			err := req.Context().Err()
			return nil, err
		}
	}
}

// AdaptiveHedgingTransport adjusts hedge delay based on observed latencies.
type AdaptiveHedgingTransport struct {
	*HedgingTransport
	window *latencyWindow
}

// The adaptive delay starts at adaptiveInitialDelay and, once
// adaptiveMinSamples latencies are recorded, is the configured percentile
// of the last adaptiveWindow, recomputed every adaptiveRecomputeEvery
// samples.
const (
	adaptiveInitialDelay   = 100 * time.Millisecond
	adaptiveWindow         = 1000
	adaptiveMinSamples     = 10
	adaptiveRecomputeEvery = 64
)

// NewAdaptiveHedging creates a hedging transport that adapts delay based on latency.
//
// percentile selects the observed latency used as the hedge delay and must be
// within (0, 1]. The latencies are those of the requests the transport
// hedges, from the first attempt until a response arrives; requests it does
// not hedge, and calls that end in an error or cancellation, are not
// counted.
func NewAdaptiveHedging(base http.RoundTripper, percentile float64, opts ...HedgingOption) (*AdaptiveHedgingTransport, error) {
	if !(percentile > 0 && percentile <= 1) {
		err := cfgerr.Invalid("adaptive hedging: percentile must be within (0, 1], got %v", percentile)
		return nil, err
	}
	inner, err := NewHedging(base, adaptiveInitialDelay, opts...)
	if err != nil {
		return nil, err
	}
	adaptiveHedgingTransport := &AdaptiveHedgingTransport{
		HedgingTransport: inner,
		window:           newLatencyWindow(percentile, adaptiveWindow, adaptiveInitialDelay),
	}
	return adaptiveHedgingTransport, nil
}

// RoundTrip implements http.RoundTripper with adaptive delay.
func (t *AdaptiveHedgingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	counted := t.counted(req)
	// The delay controls only eligible requests, so only they train it.
	if !t.eligible(counted) {
		roundTrip, err := t.base.RoundTrip(counted)
		return roundTrip, err
	}
	start := time.Now()
	resp, err := t.hedge(counted, t.window.delay())
	if err == nil {
		t.window.record(time.Since(start))
	}
	return resp, err
}

// latencyWindow holds the last len(samples) latencies and publishes their
// percentile, so a request reads its delay with one atomic load and
// recording never waits on it. A recording claims its slot with an atomic
// counter. Every adaptiveRecomputeEvery samples (every sample until then)
// the recording that reaches the boundary asks for a recomputation. Only one
// runs at a time, into an owned scratch buffer; a request made while one runs
// is taken up by the running computer when it finishes, so none is lost.
type latencyWindow struct {
	percentile float64
	samples    []atomic.Int64 // nanoseconds; negative until first written
	recorded   atomic.Uint64
	published  atomic.Int64 // nanoseconds
	pending    atomic.Bool  // a recomputation was requested and not yet begun

	mu      sync.Mutex // held while computing; guards scratch
	scratch []time.Duration
}

func newLatencyWindow(percentile float64, size int, initial time.Duration) *latencyWindow {
	w := &latencyWindow{
		percentile: percentile,
		samples:    make([]atomic.Int64, size),
		scratch:    make([]time.Duration, 0, size),
	}
	for i := range w.samples {
		w.samples[i].Store(-1)
	}
	w.published.Store(int64(initial))
	return w
}

func (w *latencyWindow) delay() time.Duration {
	delay := time.Duration(w.published.Load())
	return delay
}

func (w *latencyWindow) record(d time.Duration) {
	n := w.recorded.Add(1)
	w.samples[(n-1)%uint64(len(w.samples))].Store(int64(d))
	if n < adaptiveMinSamples || (n > adaptiveRecomputeEvery && n%adaptiveRecomputeEvery != 0) {
		return
	}
	w.pending.Store(true)
	// Whoever holds mu checks pending again after unlocking, so a request
	// that finds mu held is never stranded.
	for w.pending.Load() {
		if !w.mu.TryLock() {
			return
		}
		for w.pending.Swap(false) {
			w.recompute()
		}
		w.mu.Unlock()
	}
}

// recompute publishes the window's percentile: the sample at 0-based index
// ⌊percentile·n⌋ of the n sorted samples, the largest when that is n. The
// caller holds mu.
func (w *latencyWindow) recompute() {
	w.scratch = w.scratch[:0]
	for i := range w.samples {
		// A slot claimed but not yet written still reads negative or its
		// previous value; either is at most one in-flight sample per
		// concurrent recording.
		v := w.samples[i].Load()
		if v >= 0 {
			w.scratch = append(w.scratch, time.Duration(v))
		}
	}
	if len(w.scratch) < adaptiveMinSamples {
		return
	}
	slices.Sort(w.scratch)
	w.published.Store(int64(w.scratch[min(int(float64(len(w.scratch))*w.percentile), len(w.scratch)-1)]))
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *HedgingTransport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *HedgingTransport) Unwrap() http.RoundTripper { return t.base }
