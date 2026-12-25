// Package originstate keeps one value per origin, up to a bound.
package originstate

import (
	"container/list"
	"sync"

	"github.com/ashtonian/pkg/httpx/origin"
)

// States keeps one value per origin, created on first use and
// evicting the least recently used origin beyond max. It is a stateful
// registry, not a cache: an evicted origin starts again from fresh state.
type States[V any] struct {
	max     int
	create  func(origin.Origin) V
	OnEvict func(origin.Origin, V) // called without the lock held; may be nil

	mu    sync.Mutex
	order *list.List // front = most recently used; values are *originEntry[V]
	items map[origin.Origin]*list.Element
}

type originEntry[V any] struct {
	origin origin.Origin
	value  V
}

func New[V any](max int, create func(origin.Origin) V, onEvict func(origin.Origin, V)) *States[V] {
	states := &States[V]{
		max:     max,
		create:  create,
		OnEvict: onEvict,
		order:   list.New(),
		items:   make(map[origin.Origin]*list.Element),
	}
	return states
}

// Get returns the state for o, creating it when absent.
func (s *States[V]) Get(o origin.Origin) V {
	s.mu.Lock()
	el, ok := s.items[o]
	if ok {
		s.order.MoveToFront(el)
		v := el.Value.(*originEntry[V]).value
		s.mu.Unlock()
		return v
	}
	v := s.create(o)
	s.items[o] = s.order.PushFront(&originEntry[V]{origin: o, value: v})
	var evicted *originEntry[V]
	order := s.order.Len()
	if order > s.max {
		evicted = s.order.Remove(s.order.Back()).(*originEntry[V])
		delete(s.items, evicted.origin)
	}
	s.mu.Unlock()
	if evicted != nil && s.OnEvict != nil {
		s.OnEvict(evicted.origin, evicted.value)
	}
	return v
}

// Peek returns the state for o without creating it or marking it used.
func (s *States[V]) Peek(o origin.Origin) (V, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.items[o]
	if !ok {
		var zero V
		return zero, false
	}
	v := el.Value.(*originEntry[V]).value
	return v, true
}

// Replace swaps o's state for a fresh one and returns the previous state,
// if any.
func (s *States[V]) Replace(o origin.Origin) (V, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.items[o]
	if !ok {
		var zero V
		return zero, false
	}
	e := el.Value.(*originEntry[V])
	old := e.value
	e.value = s.create(o)
	return old, true
}

// Len returns how many origins have state.
func (s *States[V]) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	retained := s.order.Len()
	return retained
}
