//go:build unit

package cache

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

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

type controlledCacheStore struct {
	Store
	get func(context.Context, string) (*Response, bool, error)
	set func(context.Context, string, *Response, time.Duration) error
	del func(context.Context, string) error
}

func (s *controlledCacheStore) Get(ctx context.Context, key string) (*Response, bool, error) {
	if s.get != nil {
		cachedResponse, matched, err := s.get(ctx, key)
		return cachedResponse, matched, err
	}
	cacheStore, matched, err := s.Store.Get(ctx, key)
	return cacheStore, matched, err
}

func (s *controlledCacheStore) Set(ctx context.Context, key string, value *Response, ttl time.Duration) error {
	if s.set != nil {
		err := s.set(ctx, key, value, ttl)
		return err
	}
	err := s.Store.Set(ctx, key, value, ttl)
	return err
}

func (s *controlledCacheStore) Delete(ctx context.Context, key string) error {
	if s.del != nil {
		err := s.del(ctx, key)
		return err
	}
	err := s.Store.Delete(ctx, key)
	return err
}

func TestPersistentCacheContextAndCancellation(t *testing.T) {
	for _, op := range []Operation{OpRead, OpWrite, OpDelete} {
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
				store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
				switch op {
				case OpRead:
					store.get = func(ctx context.Context, _ string) (*Response, bool, error) {
						err := block(ctx)
						return nil, false, err
					}
				case OpWrite:
					store.set = func(ctx context.Context, _ string, _ *Response, _ time.Duration) error {
						err := block(ctx)
						return err
					}
				case OpDelete:
					store.del = func(ctx context.Context, _ string) error {
						err := block(ctx)
						return err
					}
				}
				observed := make(chan *Error, 1)
				base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
					response := httpxtest.Reply(200, "received", "Cache-Control", "max-age=60")
					return response, nil
				})
				cache := httpxtest.Must(New(base, store, WithOnError(func(_ context.Context, e *Error) { observed <- e })))
				defer httpxtest.Close(t, cache)
				ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "scope"))
				defer cancel()
				method := http.MethodGet
				if op == OpDelete {
					method = http.MethodPost
				}
				req, _ := http.NewRequestWithContext(ctx, method, httpxtest.ItemsURL, nil)
				done := make(chan struct{})
				go func() {
					defer close(done)
					resp, err := cache.RoundTrip(req)
					if op == OpRead {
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
						_ = resp.Body.Close()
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
		store := &controlledCacheStore{Store: httpxtest.Must(NewMemory()), get: func(context.Context, string) (*Response, bool, error) {
			close(entered)
			<-release
			return nil, false, nil
		}}
		base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			response := httpxtest.Reply(200, "received")
			return response, nil
		})
		cache := httpxtest.Must(New(base, store))
		defer httpxtest.Close(t, cache)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil)
		first := make(chan struct{})
		go func() {
			defer close(first)
			resp, _ := cache.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		second := make(chan error, 1)
		go func() { second <- httpxtest.SendRequest(cache, req.WithContext(ctx)) }()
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
	for _, op := range []Operation{OpRead, OpWrite, OpDelete} {
		t.Run(string(op), func(t *testing.T) {
			cause := errors.New("private URL token body")
			store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
			var events []*Error
			calls := 0
			base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				response := httpxtest.Reply(200, "received", "Cache-Control", "max-age=60")
				return response, nil
			})
			cache := httpxtest.Must(New(base, store, WithOnError(func(_ context.Context, e *Error) { events = append(events, e) })))
			defer httpxtest.Close(t, cache)
			httpxtest.Get(t, cache, httpxtest.ItemsURL)
			switch op {
			case OpRead:
				store.get = func(context.Context, string) (*Response, bool, error) { return nil, false, cause }
			case OpWrite:
				store.set = func(context.Context, string, *Response, time.Duration) error { return cause }
			case OpDelete:
				store.del = func(context.Context, string) error { return cause }
			}
			method := http.MethodGet
			if op == OpDelete {
				method = http.MethodPost
			}
			req, _ := http.NewRequestWithContext(t.Context(), method, httpxtest.ItemsURL, nil)
			req.Header.Set("Cache-Control", "no-cache")
			resp, err := cache.RoundTrip(req)
			if err != nil || resp.StatusCode != 200 {
				t.Fatal(resp, err)
			}
			_ = resp.Body.Close()
			unexpected := op != OpRead && strings.Contains(resp.Header.Get("Cache-Status"), "; stored")
			if unexpected {
				t.Fatal("failed maintenance reported stored")
			}
			unexpected = len(events) != 1 || !errors.Is(events[0], cause) || strings.Contains(events[0].Error(), "private")
			if unexpected {
				t.Fatalf("events=%v", events)
			}
			if op == OpDelete {
				httpxtest.Get(t, cache, httpxtest.ItemsURL)
				if calls != 3 {
					t.Fatalf("failed invalidation reused stale cache; calls=%d", calls)
				}
			}
			if op == OpRead {
				status, _, headers := httpxtest.Get(t, cache, httpxtest.ItemsURL, "Cache-Control", "only-if-cached")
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
		store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
		base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			response := httpxtest.Reply(200, "received", "Cache-Control", "max-age=0, stale-while-revalidate=60")
			return response, nil
		})
		cache := httpxtest.Must(New(base, store))
		defer httpxtest.Close(t, cache)
		httpxtest.Get(t, cache, httpxtest.ItemsURL)
		store.set = func(ctx context.Context, _ string, _ *Response, _ time.Duration) error {
			entered <- ctx
			<-ctx.Done()
			err := ctx.Err()
			return err
		}
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpxtest.ItemsURL, nil)
		resp, err := cache.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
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
		httpxtest.Close(t, cache)
		err = background.Err()
		if !errors.Is(err, context.Canceled) {
			t.Fatal(background.Err())
		}
	})
}

func TestPersistentCacheFailed304CannotReuseOldFreshness(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					response := httpxtest.Reply(200, "body", "Cache-Control", "max-age=60", "ETag", `"old"`)
					return response, nil
				}
				resp := httpxtest.Reply(304, "", "Cache-Control", "no-cache", "ETag", `"old"`)
				if canceled {
					resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
				}
				return resp, nil
			})
			cache := httpxtest.Must(New(base, store))
			defer httpxtest.Close(t, cache)
			httpxtest.Get(t, cache, httpxtest.ItemsURL)
			store.set = func(context.Context, string, *Response, time.Duration) error {
				err := errors.New("storage unavailable")
				return err
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpxtest.ItemsURL, nil)
			req.Header.Set("Cache-Control", "no-cache")
			resp, err := cache.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			cacheStatus := resp.Header.Get("Cache-Status")
			if !strings.Contains(cacheStatus, "store-error") {
				t.Fatal(resp.Header)
			}
			httpxtest.Get(t, cache, httpxtest.ItemsURL)
			if calls != 3 {
				t.Fatalf("reused old freshness after failed 304 persistence: calls=%d", calls)
			}
		})
	}
}

func TestMemoryCacheHonorsCanceledContext(t *testing.T) {
	cache := httpxtest.Must(NewMemory())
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
	store := httpxtest.Must(NewMemory(WithMaxBytes(4 << 10)))
	var events []*Error
	body := strings.Repeat("x", 8<<10)
	calls := 0
	base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		response := httpxtest.Reply(200, body, "Cache-Control", "max-age=60")
		return response, nil
	})
	cache := httpxtest.Must(New(base, store, WithOnError(func(_ context.Context, e *Error) { events = append(events, e) })))
	defer func() { _ = cache.Close() }()

	_, _, headers := httpxtest.Get(t, cache, httpxtest.ItemsURL)
	refused := len(events) == 1 && errors.Is(events[0], ErrCapacity) && !strings.Contains(headers.Get("Cache-Status"), "; stored")
	if !refused {
		t.Fatalf("oversized response: events=%v Cache-Status=%q", events, headers.Get("Cache-Status"))
	}

	body = "small"
	_, _, headers = httpxtest.Get(t, cache, httpxtest.ItemsURL)
	status := headers.Get("Cache-Status")
	if !strings.Contains(status, "; stored") {
		t.Fatalf("after a capacity refusal the stripe stopped storing: Cache-Status=%q", status)
	}
	_, received, headers := httpxtest.Get(t, cache, httpxtest.ItemsURL)
	reused := calls == 2 && received == "small" && strings.Contains(headers.Get("Cache-Status"), "httpx; hit")
	if !reused {
		t.Fatalf("calls=%d body=%q Cache-Status=%q", calls, received, headers.Get("Cache-Status"))
	}
}

func stored(body string) *Response {
	cachedResponse := &Response{StatusCode: 200, Header: http.Header{}, Body: []byte(body)}
	return cachedResponse
}

func TestMemoryCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := httpxtest.Must(NewMemory(WithMaxEntries(2)))
	err := c.Set(t.Context(), "a", stored("1"), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Set(t.Context(), "b", stored("2"), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Get(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	} // a is now the most recently used
	err = c.Set(t.Context(), "c", stored("3"), 0)
	if err != nil {
		t.Fatal(err)
	}

	_, cOK, err := c.Get(t.Context(), "b")
	if cOK || err != nil {
		t.Error("b should have been evicted")
	}
	for _, k := range []string{"a", "c"} {
		_, matched, getErr := c.Get(t.Context(), k)
		if !matched || getErr != nil {
			t.Errorf("%s should still be stored", k)
		}
	}
	cLen := c.Len()
	if cLen != 2 {
		t.Errorf("Len = %d", c.Len())
	}
}

func TestMemoryCacheBoundsBytes(t *testing.T) {
	c := httpxtest.Must(NewMemory(WithMaxBytes(10)))
	err := c.Set(t.Context(), "k1", stored("12345"), 0)
	if err != nil {
		t.Fatal(err)
	} // 2 + 5 = 7 bytes
	err = c.Set(t.Context(), "k2", stored("12"), 0)
	if err != nil {
		t.Fatal(err)
	} // 2 + 2 = 4 bytes, over the budget
	_, cOK, err := c.Get(t.Context(), "k1")
	if cOK || err != nil {
		t.Error("k1 should have been evicted to fit k2")
	}
	bytes := c.Bytes()
	if bytes > 10 {
		t.Errorf("Bytes = %d, over the cap", c.Bytes())
	}
	err = c.Set(t.Context(), "big", stored("far more than ten bytes"), 0)
	if !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	_, matched, err := c.Get(t.Context(), "big")
	if matched || err != nil {
		t.Error("an entry larger than the cap must not be stored")
	}
}

func TestMemoryCacheExpiresEntries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := httpxtest.Must(NewMemory())
		err := c.Set(t.Context(), "k", stored("v"), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(59 * time.Second)
		_, cOK, err := c.Get(t.Context(), "k")
		if !cOK || err != nil {
			t.Fatal("entry expired early")
		}
		time.Sleep(2 * time.Second)
		_, matched, err := c.Get(t.Context(), "k")
		if matched || err != nil {
			t.Fatal("entry outlived its TTL")
		}
		unexpected := c.Len() != 0 || c.Bytes() != 0
		if unexpected {
			t.Fatalf("expired entry still accounted: len=%d bytes=%d", c.Len(), c.Bytes())
		}
	})
}

func TestMemoryCacheReplaceAndDelete(t *testing.T) {
	c := httpxtest.Must(NewMemory())
	err := c.Set(t.Context(), "k", stored("old"), 0)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Set(t.Context(), "k", stored("new!"), 0)
	if err != nil {
		t.Fatal(err)
	}
	v, cOK, err := c.Get(t.Context(), "k")
	unexpected := err != nil || !cOK || string(v.Body) != "new!" || c.Len() != 1 || c.Bytes() != 5
	if unexpected {
		t.Fatalf("replace: entry=%v error=%v len=%d bytes=%d", v, err, c.Len(), c.Bytes())
	}
	err = c.Delete(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	_, matched, err := c.Get(t.Context(), "k")
	unexpected = err != nil || matched || c.Len() != 0 || c.Bytes() != 0
	if unexpected {
		t.Fatal("delete left the entry behind")
	}
}
