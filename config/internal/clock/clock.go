package clock

import "time"

// Clock is where a Reloader reads the time and gets its debounce timer and
// its recheck and poll tickers.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
	NewTicker(d time.Duration) Ticker
}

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
func (System) NewTimer(d time.Duration) Timer {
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
