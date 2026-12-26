// Package cachetest checks that an implementation of [cache.Store] or
// [cache.QueryStore] keeps the contract the cache's transport relies on.
//
// A store that breaks it often fails no call: the transport reads what comes
// back as a miss, and every request reaches the origin. Call [TestStore] or
// [TestQueryStore] from the store's own tests:
//
//	func TestStore(t *testing.T) {
//		cachetest.TestStore(t, func(t *testing.T) cache.Store {
//			return openEmptyStore(t)
//		})
//	}
//
// Run them with the race detector on: one check uses the store concurrently.
package cachetest

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/cache"
)

type config struct {
	wait          func(time.Duration)
	oversizedBody int
	synctest      bool
}

// Option configures a suite.
type Option func(*config)

// WithWait sets how the suite lets d pass for the store, to see an entry
// expire: a function that moves the store's own clock, say. The default is
// time.Sleep, for two seconds in each check of expiry.
func WithWait(wait func(d time.Duration)) Option {
	option := func(c *config) { c.wait = wait }
	return option
}

// WithSynctest runs each check, newStore's call included, in a
// [testing/synctest] bubble, where time.Sleep takes no time. Use it for a store
// that does no I/O and reads the time from the time package.
func WithSynctest() Option {
	option := func(c *config) { c.synctest = true }
	return option
}

// WithOversizedBody also checks a store that bounds an entry's size: it must
// refuse a value whose Body has n bytes with [cache.ErrCapacity], and hold
// nothing under the key afterwards.
func WithOversizedBody(n int) Option {
	option := func(c *config) { c.oversizedBody = n }
	return option
}

func newConfig(opts []Option) config {
	c := config{wait: time.Sleep}
	for _, opt := range opts {
		opt(&c)
	}
	return c
}

// TestStore checks a store, each check in a subtest on a store of its own.
// newStore returns one that is empty, and cleans up with t.Cleanup.
//
// The values the suite stores have times to the microsecond, so a store may
// round to that. An empty header or body may come back nil, and nil empty.
func TestStore(t *testing.T, newStore func(t *testing.T) cache.Store, opts ...Option) {
	t.Helper()
	c := newConfig(opts)
	run(t, c, storeChecks(c), newStore)
}

// TestQueryStore checks a query store as [TestStore] does, then its entries
// stored with SetQuery in the same way, then how Delete and DeleteEntry treat
// the entries of one target.
func TestQueryStore(t *testing.T, newStore func(t *testing.T) cache.QueryStore, opts ...Option) {
	t.Helper()
	c := newConfig(opts)
	t.Run("Set", func(t *testing.T) {
		run(t, c, storeChecks(c), func(t *testing.T) cache.Store {
			store := newStore(t)
			return store
		})
	})
	t.Run("SetQuery", func(t *testing.T) {
		run(t, c, storeChecks(c), func(t *testing.T) cache.Store {
			store := queryEntries{newStore(t)}
			return store
		})
	})
	t.Run("targets", func(t *testing.T) {
		run(t, c, targetChecks(), newStore)
	})
}

// check is one requirement of a store. It returns what the store did wrong.
type check[S cache.Store] struct {
	name string
	run  func(ctx context.Context, store S) error
}

func run[S cache.Store](t *testing.T, c config, checks []check[S], newStore func(*testing.T) S) {
	t.Helper()
	for _, requirement := range checks {
		body := func(t *testing.T) {
			err := requirement.run(t.Context(), newStore(t))
			if err != nil {
				t.Error(err)
			}
		}
		t.Run(requirement.name, func(t *testing.T) {
			if c.synctest {
				synctest.Test(t, body)
				return
			}
			body(t)
		})
	}
}

// queryEntries is the store as its QUERY entries see it: written with SetQuery
// under one target and removed one at a time.
type queryEntries struct{ cache.QueryStore }

func (s queryEntries) Set(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
	err := s.SetQuery(ctx, storeKey("target"), key, value, ttl)
	return err
}

func (s queryEntries) Delete(ctx context.Context, key string) error {
	err := s.DeleteEntry(ctx, key)
	return err
}
