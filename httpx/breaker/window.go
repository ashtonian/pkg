package breaker

import "time"

// windowSlices is how many slices a window is counted in: a tenth of it leaves
// the count at a time.
const windowSlices = 10

// outcomes counts requests that completed, and those of them that failed.
type outcomes struct {
	requests int
	failures int
}

// outcomeWindow counts the outcomes of the last windowSlices slices of time, by
// when each request completed. Counting them when they were sent, as
// gobreaker's own window does, would drop a failure that took longer than the
// window: a timeout.
type outcomeWindow struct {
	slice  time.Duration
	start  time.Time
	newest int64 // the slice counted last, numbered from start
	counts [windowSlices]outcomes
}

func newOutcomeWindow(length time.Duration) *outcomeWindow {
	w := &outcomeWindow{slice: max(length/windowSlices, 1), start: time.Now()}
	return w
}

// add counts one outcome now.
func (w *outcomeWindow) add(failed bool) {
	w.advance()
	current := &w.counts[w.newest%windowSlices]
	current.requests++
	if failed {
		current.failures++
	}
}

// total is the outcomes of the window that ends now.
func (w *outcomeWindow) total() outcomes {
	w.advance()
	var sum outcomes
	for _, slice := range w.counts {
		sum.requests += slice.requests
		sum.failures += slice.failures
	}
	return sum
}

// advance makes the slice of the current time the newest and empties those
// that have left the window.
func (w *outcomeWindow) advance() {
	elapsed := time.Since(w.start)
	now := int64(elapsed / w.slice)
	left := min(now-w.newest, windowSlices)
	for i := range left {
		w.counts[(now-i)%windowSlices] = outcomes{}
	}
	w.newest = max(w.newest, now)
}

// clear forgets every outcome.
func (w *outcomeWindow) clear() {
	w.counts = [windowSlices]outcomes{}
}
