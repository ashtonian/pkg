//go:build unit

package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type controlledCacheStore struct {
	CacheStore
	get func(context.Context, string) (*CachedResponse, bool, error)
	set func(context.Context, string, *CachedResponse, time.Duration) error
	del func(context.Context, string) error
}

func (s *controlledCacheStore) Get(ctx context.Context, key string) (*CachedResponse, bool, error) {
	if s.get != nil {
		cachedResponse, matched, err := s.get(ctx, key)
		return cachedResponse, matched, err
	}
	cacheStore, matched, err := s.CacheStore.Get(ctx, key)
	return cacheStore, matched, err
}
func (s *controlledCacheStore) Set(ctx context.Context, key string, value *CachedResponse, ttl time.Duration) error {
	if s.set != nil {
		err := s.set(ctx, key, value, ttl)
		return err
	}
	err := s.CacheStore.Set(ctx, key, value, ttl)
	return err
}
func (s *controlledCacheStore) Delete(ctx context.Context, key string) error {
	if s.del != nil {
		err := s.del(ctx, key)
		return err
	}
	err := s.CacheStore.Delete(ctx, key)
	return err
}

func TestPersistentCacheContextAndCancellation(t *testing.T) {
	for _, op := range []CacheOperation{CacheRead, CacheWrite, CacheDelete} {
		t.Run(string(op), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				type key struct{}
				entered := make(chan struct{})
				block := func(ctx context.Context) error {
					v := ctx.Value(key{})
					if v != "scope" {
						t.Error("context value missing")
					}
					close(entered)
					<-ctx.Done()
					err := ctx.Err()
					return err
				}
				store := &controlledCacheStore{CacheStore: must(NewMemoryCache())}
				switch op {
				case CacheRead:
					store.get = func(ctx context.Context, _ string) (*CachedResponse, bool, error) {
						err := block(ctx)
						return nil, false, err
					}
				case CacheWrite:
					store.set = func(ctx context.Context, _ string, _ *CachedResponse, _ time.Duration) error {
						err := block(ctx)
						return err
					}
				case CacheDelete:
					store.del = func(ctx context.Context, _ string) error {
						err := block(ctx)
						return err
					}
				}
				observed := make(chan *CacheError, 1)
				base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
					response := reply(200, "received", "Cache-Control", "max-age=60")
					return response, nil
				})
				cache := must(NewCacheTransport(base, store, WithOnCacheError(func(_ context.Context, e *CacheError) { observed <- e })))
				defer cache.Close()
				ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "scope"))
				defer cancel()
				method := http.MethodGet
				if op == CacheDelete {
					method = http.MethodPost
				}
				req, _ := http.NewRequestWithContext(ctx, method, itemsURL, nil)
				done := make(chan struct{})
				go func() {
					defer close(done)
					resp, err := cache.RoundTrip(req)
					if op == CacheRead {
						if !errors.Is(err, context.Canceled) {
							t.Errorf("read cancellation=%v", err)
						}
					} else if err != nil || resp == nil || resp.StatusCode != 200 {
						t.Errorf("acknowledged response lost: %v %v", resp, err)
					}
					if resp != nil {
						cacheStatus := resp.Header.Get("Cache-Status")
						if strings.Contains(cacheStatus, "; stored") {
							t.Error("canceled persistence reported stored")
						}
						resp.Body.Close()
					}
				}()
				<-entered
				cancel()
				<-done
				e := <-observed
				if e.Operation != op || !errors.Is(e, context.Canceled) {
					t.Fatalf("event=%v", e)
				}
			})
		})
	}
}

func TestPersistentCacheStripeWaitIsCancelable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		store := &controlledCacheStore{CacheStore: must(NewMemoryCache()), get: func(context.Context, string) (*CachedResponse, bool, error) {
			close(entered)
			<-release
			return nil, false, nil
		}}
		base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
			response := reply(200, "received")
			return response, nil
		})
		cache := must(NewCacheTransport(base, store))
		defer cache.Close()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, itemsURL, nil)
		first := make(chan struct{})
		go func() {
			defer close(first)
			resp, _ := cache.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		second := make(chan error, 1)
		go func() { _, err := cache.RoundTrip(req.WithContext(ctx)); second <- err }()
		synctest.Wait()
		cancel()
		err := <-second
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		close(release)
		<-first
	})
}

func TestPersistentCacheFailuresAreDistinctFromDelivery(t *testing.T) {
	for _, op := range []CacheOperation{CacheRead, CacheWrite, CacheDelete} {
		t.Run(string(op), func(t *testing.T) {
			cause := errors.New("private URL token body")
			store := &controlledCacheStore{CacheStore: must(NewMemoryCache())}
			var events []*CacheError
			calls := 0
			base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				response := reply(200, "received", "Cache-Control", "max-age=60")
				return response, nil
			})
			cache := must(NewCacheTransport(base, store, WithOnCacheError(func(_ context.Context, e *CacheError) { events = append(events, e) })))
			defer cache.Close()
			get(t, cache, itemsURL)
			switch op {
			case CacheRead:
				store.get = func(context.Context, string) (*CachedResponse, bool, error) { return nil, false, cause }
			case CacheWrite:
				store.set = func(context.Context, string, *CachedResponse, time.Duration) error { return cause }
			case CacheDelete:
				store.del = func(context.Context, string) error { return cause }
			}
			method := http.MethodGet
			if op == CacheDelete {
				method = http.MethodPost
			}
			req, _ := http.NewRequestWithContext(t.Context(), method, itemsURL, nil)
			req.Header.Set("Cache-Control", "no-cache")
			resp, err := cache.RoundTrip(req)
			if err != nil || resp.StatusCode != 200 {
				t.Fatal(resp, err)
			}
			resp.Body.Close()
			unexpected := op != CacheRead && strings.Contains(resp.Header.Get("Cache-Status"), "; stored")
			if unexpected {
				t.Fatal("failed maintenance reported stored")
			}
			unexpected = len(events) != 1 || !errors.Is(events[0], cause) || strings.Contains(events[0].Error(), "private")
			if unexpected {
				t.Fatalf("events=%v", events)
			}
			if op == CacheDelete {
				get(t, cache, itemsURL)
				if calls != 3 {
					t.Fatalf("failed invalidation reused stale cache; calls=%d", calls)
				}
			}
			if op == CacheRead {
				status, _, headers := get(t, cache, itemsURL, "Cache-Control", "only-if-cached")
				unexpected = status != 504 || !strings.Contains(headers.Get("Cache-Status"), "store-error") || calls != 2
				if unexpected {
					t.Fatalf("only-if-cached status=%d calls=%d", status, calls)
				}
			}
		})
	}
}

func TestPersistentCacheBackgroundWriteStopsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan context.Context, 1)
		store := &controlledCacheStore{CacheStore: must(NewMemoryCache())}
		base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
			response := reply(200, "received", "Cache-Control", "max-age=0, stale-while-revalidate=60")
			return response, nil
		})
		cache := must(NewCacheTransport(base, store))
		defer cache.Close()
		get(t, cache, itemsURL)
		store.set = func(ctx context.Context, _ string, _ *CachedResponse, _ time.Duration) error {
			entered <- ctx
			<-ctx.Done()
			err := ctx.Err()
			return err
		}
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, itemsURL, nil)
		resp, err := cache.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		cancel()
		background := <-entered
		err = background.Err()
		if err != nil {
			t.Fatal("foreground cancellation ended revalidation")
		}
		_, deadlineOK := background.Deadline()
		if !deadlineOK {
			t.Fatal("background I/O unbounded")
		}
		cache.Close()
		err = background.Err()
		if !errors.Is(err, context.Canceled) {
			t.Fatal(background.Err())
		}
	})
}

func TestPersistentCacheFailed304CannotReuseOldFreshness(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			store := &controlledCacheStore{CacheStore: must(NewMemoryCache())}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					response := reply(200, "body", "Cache-Control", "max-age=60", "ETag", `"old"`)
					return response, nil
				}
				resp := reply(304, "", "Cache-Control", "no-cache", "ETag", `"old"`)
				if canceled {
					resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
				}
				return resp, nil
			})
			cache := must(NewCacheTransport(base, store))
			defer cache.Close()
			get(t, cache, itemsURL)
			store.set = func(context.Context, string, *CachedResponse, time.Duration) error {
				err := errors.New("storage unavailable")
				return err
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, itemsURL, nil)
			req.Header.Set("Cache-Control", "no-cache")
			resp, err := cache.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			cacheStatus := resp.Header.Get("Cache-Status")
			if !strings.Contains(cacheStatus, "store-error") {
				t.Fatal(resp.Header)
			}
			get(t, cache, itemsURL)
			if calls != 3 {
				t.Fatalf("reused old freshness after failed 304 persistence: calls=%d", calls)
			}
		})
	}
}

func TestMemoryCacheHonorsCanceledContext(t *testing.T) {
	cache := must(NewMemoryCache())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := cache.Get(ctx, "key")
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	err = cache.Set(ctx, "key", stored("body"), time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	err = cache.Delete(ctx, "key")
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	b.cancel()
	err := b.ReadCloser.Close()
	return err
}

// A response too large for the store is reported and not stored, and the
// stripe goes on caching: the store holds nothing under the key, so nothing
// older can reappear. A smaller response for the same URL is then stored and
// reused.
func TestCacheCapacityRefusalKeepsTheStripe(t *testing.T) {
	store := must(NewMemoryCache(WithMaxBytes(4 << 10)))
	var events []*CacheError
	body := strings.Repeat("x", 8<<10)
	calls := 0
	base := stubRoundTripper(func(*http.Request) (*http.Response, error) {
		calls++
		response := reply(200, body, "Cache-Control", "max-age=60")
		return response, nil
	})
	cache := must(NewCacheTransport(base, store, WithOnCacheError(func(_ context.Context, e *CacheError) { events = append(events, e) })))
	defer func() { _ = cache.Close() }()

	_, _, headers := get(t, cache, itemsURL)
	refused := len(events) == 1 && errors.Is(events[0], ErrCacheCapacity) && !strings.Contains(headers.Get("Cache-Status"), "; stored")
	if !refused {
		t.Fatalf("oversized response: events=%v Cache-Status=%q", events, headers.Get("Cache-Status"))
	}

	body = "small"
	_, _, headers = get(t, cache, itemsURL)
	status := headers.Get("Cache-Status")
	if !strings.Contains(status, "; stored") {
		t.Fatalf("after a capacity refusal the stripe stopped storing: Cache-Status=%q", status)
	}
	_, received, headers := get(t, cache, itemsURL)
	reused := calls == 2 && received == "small" && strings.Contains(headers.Get("Cache-Status"), "httpx; hit")
	if !reused {
		t.Fatalf("calls=%d body=%q Cache-Status=%q", calls, received, headers.Get("Cache-Status"))
	}
}
