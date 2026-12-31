package gowalker

import (
	"reflect"
	"sync"
)

// TypeCache computes a library's own metadata once per Go type — column lists,
// parsed tag options, help text — from an engine's schema, and shares it across
// calls and goroutines. Results, including errors, are retained for up to the
// engine's cache capacity of types, or for every type with
// [WithUnboundedCache]; beyond the capacity they are computed on each call,
// which [TypeCache.CacheStats] counts. A lookup of a kept type takes no
// lock. A TypeCache must not be copied after first use; share the pointer
// [NewTypeCache] returns.
type TypeCache[M any] struct {
	engine  *Engine
	build   func(*Schema) (M, error)
	entries writeOnceMap[reflect.Type, typeCacheEntry[M]]
}

// CacheStats reports the cache; Uncached counts builds not kept.
func (c *TypeCache[M]) CacheStats() CacheStats {
	cacheStats := c.engine.settings.stats(&c.entries)
	return cacheStats
}

type typeCacheEntry[M any] struct {
	value M
	err   error
}

// NewTypeCache returns a cache that builds each type's metadata with build,
// from engine's compiled schema. build must be deterministic and safe for
// concurrent use; concurrent first requests for one type can each run it, and
// one result is kept. build may request other types from the cache, but must
// guard against recursion for a type that contains itself. NewTypeCache panics
// if engine or build is nil.
func NewTypeCache[M any](engine *Engine, build func(*Schema) (M, error)) *TypeCache[M] {
	if engine == nil || build == nil {
		panic("gowalker: NewTypeCache requires an engine and a build function")
	}
	c := &TypeCache[M]{engine: engine, build: build}
	return c
}

// For returns T's metadata.
func (c *TypeCache[M]) For[T any]() (M, error) {
	v, err := c.Get(reflect.TypeFor[T]())
	return v, err
}

// Get returns the metadata of the exact type t. A schema compilation error is
// returned as is; an error from build is returned as build returned it.
func (c *TypeCache[M]) Get(t reflect.Type) (M, error) {
	entry, ok := c.entries.load(t)
	if ok {
		return entry.value, entry.err
	}
	schema, err := c.engine.CompileType(t)
	if err == nil {
		entry.value, entry.err = c.build(schema)
	} else {
		entry.err = err
	}
	entry, kept := c.entries.publish(t, entry, c.engine.settings.retains)
	if !kept {
		c.engine.settings.reportUncached(t)
	}
	return entry.value, entry.err
}

// writeOnceMap is a concurrent map whose entries are written once and never
// replaced or removed, so reads take no lock: the case sync.Map is built
// for, where an RWMutex would have every reader write its shared counter.
// Writers serialize on mu, which keeps the entry count, and so a capacity,
// exact.
type writeOnceMap[K comparable, V any] struct {
	entries  sync.Map
	mu       sync.Mutex
	held     int
	uncached uint64
}

func (m *writeOnceMap[K, V]) load(key K) (V, bool) {
	v, ok := m.entries.Load(key)
	if !ok {
		var zero V
		return zero, false
	}
	value := v.(V)
	return value, true
}

// publish keeps v for key and returns it, unless a value is already held
// for key, which it returns instead, or keeps refuses one more entry, which
// the uncached count records. kept is false for a value refused.
func (m *writeOnceMap[K, V]) publish(key K, v V, keeps func(held int) bool) (value V, kept bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held, ok := m.load(key)
	if ok {
		return held, true
	}
	if !keeps(m.held) {
		m.uncached++
		return v, false
	}
	m.entries.Store(key, v)
	m.held++
	return v, true
}

// counts returns the entries held and the values published but not kept.
func (m *writeOnceMap[K, V]) counts() (held int, uncached uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held, m.uncached
}

// keepAll is the bound of a map that its key space bounds.
func keepAll(int) bool { return true }
