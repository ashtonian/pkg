package reload

import (
	"errors"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/clock"
)

// retries is when a failed automatic reload is tried again ([WithRetry]).
// The goroutine of the Run that made it owns it.
type retries struct {
	clock clock.Clock
	// initial and longest are the first wait and the longest; zero for no
	// retries.
	initial time.Duration
	longest time.Duration
	// timer fires when the retry that is waiting is due. It is nil until a
	// reload is first owed one.
	timer clock.Timer
	// wait is how long the retry that is waiting waits, zero when none is.
	wait time.Duration
}

func newRetries(clk clock.Clock, initial, longest time.Duration) *retries {
	schedule := &retries{clock: clk, initial: initial, longest: longest}
	return schedule
}

// due fires when the retry that is waiting is due.
func (s *retries) due() <-chan time.Time {
	if s.timer == nil {
		return nil
	}
	due := s.timer.C()
	return due
}

// failed has the retry that a reload failing with err is owed wait, in place
// of any that was waiting, and returns how long: the initial wait after a
// reload that succeeded, and twice the last one after another failure, up to
// the longest. It returns zero when no retry follows.
func (s *retries) failed(err error) time.Duration {
	if s.initial == 0 || !retryable(err) {
		s.clear()
		return 0
	}
	if s.wait == 0 {
		s.wait = s.initial
	} else {
		s.wait = min(2*s.wait, s.longest)
	}
	if s.timer == nil {
		s.timer = s.clock.NewTimer(clock.Retry, s.wait)
		return s.wait
	}
	at := s.clock.Now().Add(s.wait)
	s.timer.ResetAt(at)
	return s.wait
}

// clear drops the retry that is waiting: a reload succeeded, or failed for a
// reason only an edit fixes.
func (s *retries) clear() {
	s.wait = 0
	s.stop()
}

// stop releases the timer.
func (s *retries) stop() {
	if s.timer != nil {
		s.timer.Stop()
	}
}

// retryable reports whether the reload that failed with err may succeed when
// tried again with nothing edited: a source or the secret populator failed,
// or the reload timed out. Bytes that do not parse are ErrSource as well,
// and wait for an edit as a value that does not decode or validate does.
func retryable(err error) bool {
	var parse *config.ParseError
	unparsed := errors.As(err, &parse)
	if unparsed {
		return false
	}
	passing := errors.Is(err, ErrTimeout) || errors.Is(err, config.ErrSource) || errors.Is(err, config.ErrSecretProvider)
	return passing
}
