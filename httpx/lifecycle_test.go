//go:build unit

package httpx

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// refreshOrigin stores a response that is stale on arrival, so the next GET
// is served stale while a background refresh starts; every refresh is held
// at the origin until its context ends.
func refreshOrigin(finished *atomic.Int32) *origin {
	p := &origin{respond: func(n int, r *http.Request) *http.Response {
		if n == 1 {
			respond := reply(200, "v1", "Cache-Control", "max-age=1, stale-while-revalidate=600", "Age", "5", "ETag", `"v1"`)
			return respond
		}
		<-r.Context().Done()
		finished.Add(1)
		respond := reply(http.StatusServiceUnavailable, "")
		return respond
	}}
	return p
}

// builders construct a transport stack whose cache the build owns, over base.
var lifecycleBuilders = []struct {
	name  string
	build func(*Lifecycle, http.RoundTripper) (http.RoundTripper, error)
}{
	{"NewClient", func(l *Lifecycle, base http.RoundTripper) (http.RoundTripper, error) {
		c, err := NewClient(WithTransport(base), WithCache(nil), WithLifecycle(l))
		if err != nil {
			return nil, err
		}
		return c.Transport, nil
	}},
	{"NewStandard", func(l *Lifecycle, base http.RoundTripper) (http.RoundTripper, error) {
		c, err := NewStandard(WithTransport(base), WithCache(nil), WithLifecycle(l))
		if err != nil {
			return nil, err
		}
		return c.Transport, nil
	}},
}

// Closing idle connections leaves a builder's cache refreshing; closing its
// Lifecycle cancels the refresh and returns once it has finished.
func TestLifecycleStopsBuilderCacheRefresh(t *testing.T) {
	for _, b := range lifecycleBuilders {
		t.Run(b.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var finished atomic.Int32
				var life Lifecycle
				defer life.Close()
				rt := must(b.build(&life, refreshOrigin(&finished)))
				client := &http.Client{Transport: rt}

				get(t, rt, itemsURL)
				_, body, h := get(t, rt, itemsURL)
				unexpected := body != "v1" || h.Get("Cache-Status") != "httpx; hit; detail=stale-while-revalidate"
				if unexpected {
					t.Fatalf("second GET: %q, Cache-Status %q; want the stale v1 while refreshing", body, h.Get("Cache-Status"))
				}
				synctest.Wait()
				client.CloseIdleConnections()
				synctest.Wait()
				n := finished.Load()
				if n != 0 {
					t.Fatal("CloseIdleConnections stopped the background refresh")
				}

				err := life.Close()
				if err != nil {
					t.Fatal(err)
				}
				n = finished.Load()
				if n != 1 {
					t.Fatal("Close returned before the refresh finished")
				}
				err = life.Close()
				if err != nil {
					t.Fatalf("second Close: %v", err)
				}
			})
		})
	}
}

// Every concurrent Close returns only after the work has stopped.
func TestLifecycleConcurrentClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var finished atomic.Int32
		var life Lifecycle
		client := must(NewClient(WithTransport(refreshOrigin(&finished)), WithCache(nil), WithLifecycle(&life)))
		rt := client.Transport
		get(t, rt, itemsURL)
		get(t, rt, itemsURL)
		synctest.Wait()

		var wg sync.WaitGroup
		var early atomic.Int32
		for range 8 {
			wg.Go(func() {
				err := life.Close()
				if err != nil {
					t.Error(err)
				}
				n := finished.Load()
				if n != 1 {
					early.Add(1)
				}
			})
		}
		wg.Wait()
		n := early.Load()
		if n != 0 {
			t.Fatalf("%d Close calls returned before the refresh finished", early.Load())
		}
	})
}

// A Lifecycle with no background work closes promptly, and never closes a
// caller-supplied base's connections; CloseIdleConnections still reaches it.
func TestLifecycleLeavesSuppliedBase(t *testing.T) {
	for _, tt := range []struct {
		name      string
		withCache bool
	}{
		{"no cache", false},
		{"cache", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := &idleCounter{RoundTripper: &origin{respond: func(int, *http.Request) *http.Response {
				respond := reply(200, "ok", "Cache-Control", "max-age=60")
				return respond
			}}}
			var life Lifecycle
			opts := []Option{WithTransport(base), WithLifecycle(&life)}
			if tt.withCache {
				opts = append(opts, WithCache(nil))
			}
			client := must(NewClient(opts...))
			get(t, client.Transport, itemsURL)
			err := life.Close()
			if err != nil {
				t.Fatal(err)
			}
			closes := base.closes.Load()
			if closes != 0 {
				t.Fatal("Close closed the idle connections of a supplied base")
			}
			client.CloseIdleConnections()
			closes = base.closes.Load()
			if closes != 1 {
				t.Fatalf("CloseIdleConnections reached the base %d times, want 1", closes)
			}
		})
	}
}

// closingStore is a caller-owned store that records Close.
type closingStore struct {
	*MemoryCache
	closed atomic.Bool
}

func (s *closingStore) Close() error { s.closed.Store(true); return nil }

// staleOrigin answers every request with a response that is stale on arrival
// and may be served while it is refreshed.
func staleOrigin() *origin {
	o := &origin{respond: func(int, *http.Request) *http.Response {
		respond := reply(200, "ok", "Cache-Control", "max-age=1, stale-while-revalidate=600", "Age", "5")
		return respond
	}}
	return o
}

// refreshes reports whether c is open: an open cache refreshes a stale
// response in the background, and a closed one never starts to. It asks for
// target twice, so the second answer is stale, and looks for the refresh at
// o. It runs in a synctest bubble.
func refreshes(t *testing.T, c http.RoundTripper, o *origin, target string) bool {
	t.Helper()
	get(t, c, target)
	before := o.count()
	get(t, c, target)
	synctest.Wait()
	refreshed := o.count() > before
	return refreshed
}

// A Lifecycle closes only the caches its builds constructed: never a
// caller's cache, store or token source, even where Unwrap reaches it.
func TestLifecycleLeavesBorrowedResources(t *testing.T) {
	ok := staleOrigin()

	t.Run("caller cache beneath a client", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			shared := must(NewCacheTransport(ok, nil))
			defer shared.Close()
			var life Lifecycle
			client := must(NewClient(WithTransport(shared), WithCache(nil), WithLifecycle(&life)))
			owned := client.Transport.(*CacheTransport)
			must(0, life.Close())
			if !refreshes(t, shared, ok, "https://api.example.com/shared") {
				t.Error("closed the caller's cache it reaches through Unwrap")
			}
			if refreshes(t, owned, ok, "https://api.example.com/owned") {
				t.Error("left the client's own cache running")
			}
		})
	})

	t.Run("another client's cache as the base", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			earlier := must(NewClient(WithTransport(ok), WithCache(nil)))
			beneath := earlier.Transport.(*CacheTransport)
			defer func() { must(0, beneath.Close()) }()
			var life Lifecycle
			must(NewClient(WithTransport(beneath), WithCache(nil), WithLifecycle(&life)))
			must(0, life.Close())
			if !refreshes(t, beneath, ok, "https://api.example.com/beneath") {
				t.Error("closed a cache it was given as the base")
			}
		})
	})

	t.Run("store and token source", func(t *testing.T) {
		store := &closingStore{MemoryCache: must(NewMemoryCache())}
		source := must(NewTokenSource("token", time.Time{}, func(context.Context) (string, time.Time, error) {
			return "token", time.Time{}, nil
		}))
		defer source.Close()
		var life Lifecycle
		client := must(NewClient(
			WithTransport(ok),
			WithTokenAuth("https://api.example.com", source),
			WithCache(store),
			WithLifecycle(&life),
		))
		get(t, client.Transport, itemsURL)
		must(0, life.Close())
		if store.closed.Load() {
			t.Error("closed the caller's store")
		}
		_, _, err := source.Token(context.Background())
		if err != nil {
			t.Errorf("token source after Close: %v", err)
		}
	})
}

// A nil or closed Lifecycle fails the build, and a failed build closes the
// cache it had already constructed.
func TestLifecycleRefusesBuilds(t *testing.T) {
	ok := staleOrigin()
	var closed Lifecycle
	must(0, closed.Close())

	for _, tt := range []struct {
		name  string
		build func() error
	}{
		{"NewClient nil", func() error { _, err := NewClient(WithLifecycle(nil)); return err }},
		{"NewClient closed", func() error { _, err := NewClient(WithCache(nil), WithLifecycle(&closed)); return err }},
		{"NewStandard closed", func() error { _, err := NewStandard(WithLifecycle(&closed)); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.build()
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error %v, want ErrInvalidConfig", err)
			}
		})
	}

	for _, tt := range []struct {
		name  string
		life  *Lifecycle
		later []Option
	}{
		{"closed lifecycle", &closed, nil},
		// The auth layer is built after the cache.
		{"invalid later layer", new(Lifecycle), []Option{WithAuth("not a url", NewBearerTokenProvider("token"))}},
	} {
		t.Run("failed build closes its cache/"+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var built *CacheTransport
				capture := func(c *CacheTransport) { built = c }
				opts := []Option{WithTransport(ok), WithCache(nil, capture), WithLifecycle(tt.life)}
				opts = append(opts, tt.later...)
				_, err := NewClient(opts...)
				if err == nil {
					t.Fatal("build succeeded")
				}
				if built == nil {
					t.Fatal("the build failed before it constructed its cache")
				}
				if refreshes(t, built, ok, itemsURL) {
					t.Error("the failed build left its cache open")
				}
			})
		})
	}
}
