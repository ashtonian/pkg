package httpx

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sync"
	"time"
)

// DefaultBudgetWindow is the window a RetryBudget counts over.
const DefaultBudgetWindow = 10 * time.Second

const (
	// budgetSlices is how many slices the window is counted in: a tenth of
	// it leaves the count at a time.
	budgetSlices = 10
	// budgetScale is the tokens a request deposits. A retry or hedge costs
	// budgetScale/ratio, which keeps the count in whole tokens.
	budgetScale = 1000
	// minBudgetRatio is the smallest ratio above 0: one retry per thousand
	// requests.
	minBudgetRatio = 1.0 / budgetScale
	// maxBudgetCost is the most tokens a retry costs, at minBudgetRatio.
	maxBudgetCost = budgetScale / minBudgetRatio
)

// RetryBudget bounds the retries and hedges sent on top of the requests a
// caller makes, so an origin that starts failing is not sent several times
// its normal load. For each origin, over a window of ten seconds
// (WithBudgetWindow), it allows
//
//	retries + hedges <= ratio × requests + minPerSecond × window
//
// A retry or hedge beyond that is not sent. The caller gets the response or
// error it would get with no attempt left, and the metrics hook receives
// OnRetryBudgetExhausted or OnHedgeBudgetExhausted.
//
// Each origin has its own count, so one that fails cannot spend what the
// requests to another allow. Counts are kept for DefaultMaxOrigins origins
// (WithBudgetMaxOrigins); beyond that the least recently used is dropped and
// starts again with its minimum.
//
// A budget may be shared: [WithBudget] hands one to a client's retry and
// hedging layers, and several clients may use the same one. A request is
// counted once whichever layers it passes, and a retry or a hedge is never
// counted as a request.
//
// A circuit breaker protects differently. It stops every request to an
// origin after consecutive failures; a budget lets requests through and caps
// what failures add, which also covers an origin that fails some requests
// and never enough in a row to open the breaker.
type RetryBudget struct {
	window     time.Duration
	maxOrigins int
	now        func() time.Time

	deposit int64         // tokens a request adds
	cost    int64         // tokens a retry or hedge takes
	reserve int64         // tokens that are always there: minPerSecond over a window
	slice   time.Duration // window / budgetSlices
	start   time.Time
	origins *originStates[*budgetWindow]
}

// RetryBudgetOption configures a RetryBudget.
type RetryBudgetOption func(*RetryBudget)

// NewRetryBudget creates a budget that allows ratio retries and hedges per
// request, and minPerSecond of them whatever the traffic, so a client that
// sends little can still retry.
//
// ratio is 0 or within [0.001, 1000]: 0.2 allows one retry for every five
// requests. minPerSecond is 0 or enough for one retry per window. They
// cannot both be 0.
func NewRetryBudget(ratio, minPerSecond float64, opts ...RetryBudgetOption) (*RetryBudget, error) {
	b := &RetryBudget{
		window:     DefaultBudgetWindow,
		maxOrigins: DefaultMaxOrigins,
		now:        time.Now,
	}
	for _, opt := range opts {
		opt(b)
	}
	err := b.validate(ratio, minPerSecond)
	if err != nil {
		return nil, err
	}

	b.cost = 1
	if ratio > 0 {
		b.deposit = budgetScale
		b.cost = int64(budgetScale / ratio)
	}
	reserve := math.Round(minPerSecond * b.window.Seconds() * float64(b.cost))
	b.reserve = int64(reserve)
	b.slice = b.window / budgetSlices
	b.start = b.now()
	b.origins = newOriginStates(b.maxOrigins, func(Origin) *budgetWindow {
		window := &budgetWindow{}
		return window
	}, nil)
	return b, nil
}

func (b *RetryBudget) validate(ratio, minPerSecond float64) error {
	var errs []error
	ratioValid := ratio == 0 || (ratio >= minBudgetRatio && ratio <= budgetScale)
	if !ratioValid {
		errs = append(errs, invalidConfig("retry budget: ratio must be 0 or within [%v, %v], got %v", minBudgetRatio, budgetScale, ratio))
	}
	// Written so that NaN fails it.
	if !(minPerSecond >= 0) {
		errs = append(errs, invalidConfig("retry budget: minimum per second must be >= 0, got %v", minPerSecond))
	}
	if b.window < time.Second {
		errs = append(errs, invalidConfig("retry budget: WithBudgetWindow must be >= 1s, got %s", b.window))
	}
	if b.maxOrigins < 1 {
		errs = append(errs, invalidConfig("retry budget: WithBudgetMaxOrigins must be >= 1, got %d", b.maxOrigins))
	}
	if b.now == nil {
		errs = append(errs, invalidConfig("retry budget: WithBudgetClock requires a non-nil function"))
	}
	err := errors.Join(errs...)
	if err != nil {
		return err
	}

	if ratio == 0 && minPerSecond == 0 {
		err = invalidConfig("retry budget: a ratio of 0 with a minimum per second of 0 allows no retry")
		return err
	}
	minPerWindow := minPerSecond * b.window.Seconds()
	if minPerSecond > 0 && minPerWindow < 1 {
		err = invalidConfig("retry budget: a minimum per second of %v allows less than one retry in a window of %s", minPerSecond, b.window)
		return err
	}
	// The reserve is this many retries in tokens, which an int64 has to hold.
	if minPerWindow > math.MaxInt64/(2*maxBudgetCost) {
		err = invalidConfig("retry budget: a minimum per second of %v is too large", minPerSecond)
		return err
	}
	return nil
}

// WithBudgetWindow sets the window the budget counts over, at least one
// second. A longer window lets a short burst of failures be retried in full
// and takes longer to forget one.
func WithBudgetWindow(d time.Duration) RetryBudgetOption {
	retryBudgetOption := func(b *RetryBudget) { b.window = d }
	return retryBudgetOption
}

// WithBudgetMaxOrigins sets how many origins the budget keeps a count for.
func WithBudgetMaxOrigins(n int) RetryBudgetOption {
	retryBudgetOption := func(b *RetryBudget) { b.maxOrigins = n }
	return retryBudgetOption
}

// WithBudgetClock sets the clock the window is measured with.
func WithBudgetClock(now func() time.Time) RetryBudgetOption {
	retryBudgetOption := func(b *RetryBudget) { b.now = now }
	return retryBudgetOption
}

type budgetMarkKey struct{}

// budgetMark tells a budget how to count the request whose context carries
// it.
type budgetMark struct {
	counted *RetryBudget // the budget that has counted the request
	resend  bool         // a retry or hedge, which repeats a counted request
}

// asResend marks ctx as a retry's or a hedge's, so that no budget counts it
// as a request.
func asResend(ctx context.Context) context.Context {
	marked := context.WithValue(ctx, budgetMarkKey{}, budgetMark{resend: true})
	return marked
}

// count adds req to its origin's requests and returns it marked as counted.
// A request this budget has counted in a layer above, and a retry or hedge,
// are returned as they are.
func (b *RetryBudget) count(req *http.Request) *http.Request {
	ctx := req.Context()
	mark, _ := ctx.Value(budgetMarkKey{}).(budgetMark)
	if mark.resend || mark.counted == b {
		return req
	}
	origin := OriginOf(req.URL)
	window := b.origins.get(origin)
	slice := b.sliceNow()
	window.add(slice, b.deposit)
	marked := context.WithValue(ctx, budgetMarkKey{}, budgetMark{counted: b})
	counted := req.WithContext(marked)
	return counted
}

// allow takes one retry or hedge of req from its origin's budget, and
// reports whether the budget had one.
func (b *RetryBudget) allow(req *http.Request) bool {
	origin := OriginOf(req.URL)
	window := b.origins.get(origin)
	slice := b.sliceNow()
	allowed := window.take(slice, b.cost, b.reserve)
	return allowed
}

// sliceNow numbers the slice of the window the clock is in.
func (b *RetryBudget) sliceNow() int64 {
	now := b.now()
	elapsed := now.Sub(b.start)
	slice := int64(elapsed / b.slice)
	return slice
}

// budgetWindow is one origin's count: per slice of the window, the tokens
// its requests deposited less those its retries and hedges took.
type budgetWindow struct {
	mu     sync.Mutex
	slices [budgetSlices]int64
	newest int64 // number of the slice being counted in
}

func (w *budgetWindow) add(slice, tokens int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turnTo(slice)
	w.slices[w.newest%budgetSlices] += tokens
}

// take removes cost tokens when the window, with the reserve, holds that
// many. What it removes comes back when its slice leaves the window, which
// is how the reserve refills.
func (w *budgetWindow) take(slice, cost, reserve int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turnTo(slice)
	balance := reserve
	for _, tokens := range w.slices {
		balance += tokens
	}
	if balance < cost {
		return false
	}
	w.slices[w.newest%budgetSlices] -= cost
	return true
}

// turnTo empties the slices that have left the window by the time of slice.
// The caller holds mu.
func (w *budgetWindow) turnTo(slice int64) {
	passed := slice - w.newest
	if passed <= 0 {
		// The same slice, or a clock that stepped back: keep counting in the
		// newest.
		return
	}
	passed = min(passed, budgetSlices)
	for i := int64(1); i <= passed; i++ {
		w.slices[(w.newest+i)%budgetSlices] = 0
	}
	w.newest = slice
}
