package cache

import (
	"context"
	"hash/fnv"
	"slices"
	"sync/atomic"
	"time"
)

// DefaultCoalesceTimeout is how long a request waits for another's fetch. It
// leaves an httpx.NewStandard client room for every attempt after the wait: they take
// up to 27.4 of its 30 seconds, and a stale-if-error fallback follows the last.
const DefaultCoalesceTimeout = 2 * time.Second

// cacheFlight is the one origin request for a key that others may wait for.
// Its key's cacheVersion holds it from the start of the request to its end, or
// to an invalidation, after which its response answers nobody else.
type cacheFlight struct {
	done chan struct{}
	// abandoned reports that the leader gave up, so that another request has
	// to lead. It is written before done closes and read after.
	abandoned bool
	validated atomic.Bool // the origin answered 304 and the entry was refreshed
}

// join makes the caller's origin request the flight for its key, unless there
// is one: then it returns that one and leads is false. It returns nil when a
// flight landed since the caller's lookup, which has to look again.
func (r *cacheRead) join() (flight *cacheFlight, leads bool) {
	r.stripe.mu.Lock()
	defer r.stripe.mu.Unlock()
	if r.version.landings != r.landings {
		return nil, false
	}
	if r.version.flight != nil {
		return r.version.flight, false
	}
	r.flight = &cacheFlight{done: make(chan struct{})}
	r.version.flight = r.flight
	return r.flight, true
}

// land ends the flight that r leads and wakes the requests that wait for it.
func (r *cacheRead) land(abandoned bool) {
	r.stripe.mu.Lock()
	defer r.stripe.mu.Unlock()
	if r.version.flight == r.flight {
		r.flight.abandoned = abandoned
		r.version.endFlight()
	}
	r.flight = nil
}

// endFlight requires the stripe's index mutex.
func (v *cacheVersion) endFlight() {
	if v.flight != nil {
		close(v.flight.done)
		v.flight = nil
		v.landings++
	}
}

// observeLandings notes the flights that landed before the lookup that
// follows.
func (r *cacheRead) observeLandings() {
	r.stripe.mu.Lock()
	defer r.stripe.mu.Unlock()
	r.landings = r.version.landings
}

// soloKeysPerStripe bounds the keys a stripe remembers in soloKeys.
const soloKeysPerStripe = 4

// soloKeys remembers, by hash, the last keys whose response no other request
// could reuse. Waiting for the next one would only add its latency. Two keys
// with one hash share an answer, which costs or saves a wait and nothing else.
type soloKeys struct {
	hashes [soloKeysPerStripe]uint64
	next   int
}

func (s *cacheStripe) markSolo(key string, solo bool) {
	hash := hashKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	at := slices.Index(s.solo.hashes[:], hash)
	known := at >= 0
	if known == solo {
		return
	}
	if known {
		s.solo.hashes[at] = 0
		return
	}
	s.solo.hashes[s.solo.next] = hash
	s.solo.next = (s.solo.next + 1) % soloKeysPerStripe
}

func (s *cacheStripe) isSolo(key string) bool {
	hash := hashKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	solo := slices.Contains(s.solo.hashes[:], hash)
	return solo
}

func hashKey(key string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key)) // hash.Hash writes never fail
	sum := h.Sum64()
	return sum
}

// flightWait is one request's patience with other requests' flights.
type flightWait struct {
	limit    time.Duration // zero: don't wait
	expires  time.Time     // set by the first wait
	flight   *cacheFlight  // the last flight waited for, nil before the first
	selector string        // the variant flight was for
	settled  bool          // flight ended with an answer or without one, but wasn't abandoned
	reason   string        // the Cache-Status fwd parameter at the first wait
}

// allows reports whether the request may wait for a fetch of selector's
// variant. It waits for a second flight only when the first was abandoned, or
// was for another variant or for one not known yet. After any other it has to
// ask the origin itself, beside the others that waited.
func (w *flightWait) allows(selector string) bool {
	answered := w.settled && w.selector == selector
	ok := w.limit > 0 && !answered
	return ok
}

// flightWaitFor decides whether a request may wait: not when it asks for an
// answer newer than any response already on its way.
func (t *Transport) flightWaitFor(reqCC cacheDirectives, key string, stripe *cacheStripe) flightWait {
	wait := flightWait{limit: t.coalesceTimeout}
	if reqCC.noCache || reqCC.maxAge == 0 || stripe.isSolo(key) {
		wait.limit = 0
	}
	return wait
}

// until blocks until flight ends, the request's patience does, or ctx does,
// whose error it returns.
func (w *flightWait) until(ctx context.Context, flight *cacheFlight, selector, reason string) error {
	now := time.Now()
	if w.flight == nil {
		w.expires = now.Add(w.limit)
		w.reason = reason
	}
	w.flight, w.selector, w.settled = flight, selector, false
	timer := time.NewTimer(w.expires.Sub(now))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		err := ctx.Err()
		return err
	case <-timer.C:
		w.limit = 0
	case <-flight.done:
		w.settled = !flight.abandoned
	}
	return nil
}
