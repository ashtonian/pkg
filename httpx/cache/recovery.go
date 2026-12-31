package cache

import (
	"context"
	"sync/atomic"
	"time"
)

// A Set or Delete that failed may have happened all the same, or may still
// happen, so the store can hold a response that should be gone. The key's
// stripe pauses: it reads nothing and stores nothing. Once it resumes, what
// was requested before that moment counts as missing, however late it reached
// the store. The keys stay the same, so that other processes on the store go
// on invalidating what this one stores.

// Failure pause defaults.
const (
	DefaultFailurePause    = 10 * time.Second
	DefaultMaxFailurePause = 5 * time.Minute
)

// WithFailurePause sets how long a stripe, 1/256 of the keys, stays out of use
// after a store write or delete that may or may not have happened. Another such
// failure before the store has carried out a change doubles the pause, up to
// longest. Defaults DefaultFailurePause and DefaultMaxFailurePause.
//
// Afterwards the stripe serves only responses requested since it resumed. That
// compares wall clocks when a store outlives the process or has several: first
// has to exceed the difference between the clocks of the hosts that share a
// store, and any step back of this host's.
func WithFailurePause(first, longest time.Duration) Option {
	cacheOption := func(t *Transport) { t.failurePause, t.maxFailurePause = first, longest }
	return cacheOption
}

// stripePause is written under the stripe's index mutex. active is read without
// it, so that a stripe in use costs a lookup neither the mutex nor the clock.
type stripePause struct {
	active atomic.Bool
	until  time.Time
	length time.Duration // the last one's; zero once the store has carried out a change since
}

// pause takes s out of use after a store change of unknown outcome. It needs
// no gate: a canceled wait for the gate is one such failure.
func (t *Transport) pause(s *cacheStripe) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	started := s.outage.active.CompareAndSwap(false, true)
	if started {
		s.outage.length = t.nextPause(s.outage.length)
	}
	s.outage.until = now.Add(s.outage.length)
}

func (t *Transport) nextPause(last time.Duration) time.Duration {
	if last == 0 {
		return t.failurePause
	}
	if last > t.maxFailurePause/2 {
		return t.maxFailurePause
	}
	doubled := 2 * last
	return doubled
}

func (s *cacheStripe) paused() bool {
	active := s.outage.active.Load()
	return active
}

// resting reports a pause that has not run its length.
func (s *cacheStripe) resting() bool {
	paused := s.paused()
	if !paused {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	early := now.Before(s.outage.until)
	return early
}

// resume ends a pause that has run its length and reports whether s is in use.
// It requires the stripe gate, which orders the fence with every store call.
func (s *cacheStripe) resume() bool {
	paused := s.paused()
	if !paused {
		return true
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.outage.until) {
		return false
	}
	s.outage.active.Store(false)
	s.fence = now
	return true
}

// changed notes that the store carried out a change: the next pause is a first
// one again.
func (s *cacheStripe) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	paused := s.paused()
	if !paused {
		s.outage.length = 0
	}
}

// predates reports an entry requested before s last resumed. It requires the
// stripe gate.
func (s *cacheStripe) predates(entry *Response) bool {
	older := entry.RequestTime.Before(s.fence)
	return older
}

// get is the store's Get without what predates s's last pause. It requires the
// stripe gate.
func (t *Transport) get(ctx context.Context, s *cacheStripe, key string) (*Response, bool, error) {
	entry, ok, err := t.store.Get(ctx, key)
	if err != nil {
		return nil, false, err
	}
	if !ok || entry == nil || s.predates(entry) {
		return nil, false, nil
	}
	return entry, true, nil
}
