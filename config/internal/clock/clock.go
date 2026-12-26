package clock

import "time"

// Clock is where a Reloader reads the time and gets its timers and its
// recheck and poll tickers.
type Clock interface {
	Now() time.Time
	// NewTimer returns a timer armed to fire once d has passed. A clock
	// that a test moves tells a Reloader's timers apart by purpose.
	NewTimer(purpose Purpose, d time.Duration) Timer
	NewTicker(d time.Duration) Ticker
}

// Purpose is what a Reloader's timer is for.
type Purpose string

const (
	Debounce Purpose = "debounce" // the file watch's: a burst of changes has settled
	Deadline Purpose = "deadline" // an automatic reload has run for the reload timeout
	Retry    Purpose = "retry"    // an automatic reload that failed is due again
)

// Timer fires once each time it is armed.
type Timer interface {
	C() <-chan time.Time
	// ResetAt arms the timer to fire at t, at once when t has passed. A
	// deadline rather than a duration keeps it exact however long passes
	// between reading the clock and arming.
	ResetAt(t time.Time)
	Stop()
}

// Ticker fires at an interval.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// System is the time package's clock.
type System struct{}

func (System) Now() time.Time {
	now := time.Now()
	return now
}
func (System) NewTimer(_ Purpose, d time.Duration) Timer {
	v := systemTimer{time.NewTimer(d)}
	return v
}
func (System) NewTicker(d time.Duration) Ticker {
	v := systemTicker{time.NewTicker(d)}
	return v
}

type systemTimer struct{ t *time.Timer }

func (s systemTimer) C() <-chan time.Time { return s.t.C }
func (s systemTimer) ResetAt(t time.Time) { s.t.Reset(time.Until(t)) }
func (s systemTimer) Stop()               { s.t.Stop() }

type systemTicker struct{ t *time.Ticker }

func (s systemTicker) C() <-chan time.Time { return s.t.C }
func (s systemTicker) Stop()               { s.t.Stop() }
