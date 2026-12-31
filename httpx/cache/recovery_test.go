//go:build unit

package cache

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

const (
	statusHit    = "httpx; hit"
	statusStored = "httpx; fwd=miss; stored"
	statusPaused = "httpx; fwd=miss; detail=store-error"
)

var errStore = errors.New("store unavailable")

// numberedOrigin answers its nth request with the body n, fresh for an hour.
func numberedOrigin() *httpxtest.Upstream {
	origin := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
		response := httpxtest.Reply(200, strconv.Itoa(n), "Cache-Control", "max-age=3600")
		return response
	}}
	return origin
}

func wantItems(t *testing.T, ct *Transport, body, status string, kv ...string) {
	t.Helper()
	_, gotBody, headers := httpxtest.Get(t, ct, httpxtest.ItemsURL, kv...)
	gotStatus := headers.Get("Cache-Status")
	if gotBody != body || gotStatus != status {
		t.Errorf("received %q with Cache-Status %q, want %q with %q", gotBody, gotStatus, body, status)
	}
}

func putItems(ctx context.Context, t *testing.T, ct *Transport) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, httpxtest.ItemsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = httpxtest.SendRequest(ct, req)
	if err != nil {
		t.Fatal(err)
	}
}

// After an invalidation that failed, the stripe is out of use for the pause and
// then caches again, without the response that should have been deleted.
func TestCacheResumesAfterAFailedInvalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
		ct := httpxtest.Must(New(numberedOrigin(), store))
		defer httpxtest.Close(t, ct)
		wantItems(t, ct, "1", statusStored)
		wantItems(t, ct, "1", statusHit)

		store.del = func(context.Context, string) error { return errStore }
		putItems(t.Context(), t, ct)
		store.del = nil
		wantItems(t, ct, "3", statusPaused)
		time.Sleep(DefaultFailurePause - time.Second)
		wantItems(t, ct, "4", statusPaused)

		time.Sleep(time.Second)
		wantItems(t, ct, "5", statusStored)
		wantItems(t, ct, "5", statusHit)
	})
}

// A caller that leaves as the origin acknowledges its write costs a pause and
// not the stripe.
func TestCacheResumesAfterACanceledWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o := numberedOrigin()
		answer := o.Respond
		o.Respond = func(n int, r *http.Request) *http.Response {
			if r.Method == http.MethodPut {
				cancel()
			}
			response := answer(n, r)
			return response
		}
		ct := newCache(t, o)
		wantItems(t, ct, "1", statusStored)
		putItems(ctx, t, ct)
		wantItems(t, ct, "3", statusPaused)
		time.Sleep(DefaultFailurePause)
		wantItems(t, ct, "4", statusStored)
		wantItems(t, ct, "4", statusHit)
	})
}

// A write that timed out and reaches the store after the stripe resumed is not
// served, whether it replaces a newer response or lands on none.
func TestCacheRefusesAWriteThatLandsLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		memory := httpxtest.Must(NewMemory())
		store := &controlledCacheStore{Store: memory}
		ct := httpxtest.Must(New(numberedOrigin(), store))
		defer httpxtest.Close(t, ct)

		var land func()
		store.set = func(ctx context.Context, key string, value *Response, ttl time.Duration) error {
			landing := context.WithoutCancel(ctx)
			land = func() {
				err := memory.Set(landing, key, value, ttl)
				if err != nil {
					t.Error(err)
				}
			}
			return context.DeadlineExceeded
		}
		_, body, _ := httpxtest.Get(t, ct, httpxtest.ItemsURL)
		if body != "1" {
			t.Fatalf("received %q, want the origin's response", body)
		}
		store.set = nil
		putItems(t.Context(), t, ct)
		time.Sleep(DefaultFailurePause)
		wantItems(t, ct, "3", statusStored)

		land()
		wantItems(t, ct, "4", statusStored)
		putItems(t.Context(), t, ct)
		land()
		wantItems(t, ct, "6", statusStored)
	})
}

// A fetch that was under way when the stripe paused doesn't store its response
// after the stripe has resumed: it may predate the write whose invalidation
// failed.
func TestCacheRefusesAFetchFromBeforeThePause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		o := numberedOrigin()
		answer := o.Respond
		o.Respond = func(n int, r *http.Request) *http.Response {
			switch n {
			case 1:
				time.Sleep(2 * DefaultFailurePause)
			case 2:
				cancel() // no invalidation reaches the stripe
			}
			response := answer(n, r)
			return response
		}
		ct := newCache(t, o)
		slow := httpxtest.SendAsync(t.Context(), ct, httpxtest.ItemsURL)
		synctest.Wait()
		putItems(ctx, t, ct)
		time.Sleep(DefaultFailurePause)
		wantItems(t, ct, "3", statusStored)
		err := <-slow
		if err != nil {
			t.Fatal(err)
		}
		wantItems(t, ct, "3", statusHit)
	})
}

// Variants are found again after a pause, through an index newer than it.
func TestCacheResumesWithVariants(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
		o := numberedOrigin()
		answer := o.Respond
		o.Respond = func(n int, r *http.Request) *http.Response {
			response := answer(n, r)
			response.Header.Set("Vary", "Accept")
			return response
		}
		ct := httpxtest.Must(New(o, store))
		defer httpxtest.Close(t, ct)
		wantItems(t, ct, "1", statusStored, "Accept", "a")
		wantItems(t, ct, "2", statusStored, "Accept", "b")

		store.del = func(context.Context, string) error { return errStore }
		putItems(t.Context(), t, ct)
		store.del = nil
		time.Sleep(DefaultFailurePause)
		wantItems(t, ct, "4", statusStored, "Accept", "a")
		wantItems(t, ct, "5", statusStored, "Accept", "b")
		wantItems(t, ct, "4", statusHit, "Accept", "a")
		wantItems(t, ct, "5", statusHit, "Accept", "b")
	})
}

// A transport that has paused keeps the keys it had, so that another one on the
// same store still invalidates what it stores.
func TestCacheKeepsItsKeysAfterAPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := numberedOrigin()
		memory := httpxtest.Must(NewMemory())
		store := &controlledCacheStore{Store: memory}
		first := httpxtest.Must(New(o, store))
		defer httpxtest.Close(t, first)
		second := httpxtest.Must(New(o, memory))
		defer httpxtest.Close(t, second)

		store.del = func(context.Context, string) error { return errStore }
		putItems(t.Context(), t, first)
		store.del = nil
		time.Sleep(DefaultFailurePause)
		wantItems(t, first, "2", statusStored)
		wantItems(t, second, "2", statusHit)
		putItems(t.Context(), t, second)
		wantItems(t, first, "4", statusStored)
	})
}

// Each failure in a row doubles the pause up to the longest, and a change the
// store carries out starts over.
func TestCacheFailurePauseLengths(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &controlledCacheStore{Store: httpxtest.Must(NewMemory())}
		refused := false
		ct := httpxtest.Must(New(numberedOrigin(), store,
			WithFailurePause(10*time.Second, time.Minute),
			WithOnError(func(_ context.Context, e *Error) { refused = errors.Is(e, ErrDisabled) })))
		defer httpxtest.Close(t, ct)
		fail := func(context.Context, string, *Response, time.Duration) error { return errStore }
		// attempt sends a request and reports whether it reached the store.
		attempt := func() bool {
			refused = false
			httpxtest.Get(t, ct, httpxtest.ItemsURL)
			reached := !refused
			return reached
		}
		wantPause := func(want time.Duration) {
			t.Helper()
			time.Sleep(want - time.Millisecond)
			early := attempt()
			if early {
				t.Fatalf("the stripe resumed before %s", want)
			}
			time.Sleep(time.Millisecond)
			resumed := attempt()
			if !resumed {
				t.Fatalf("the stripe is still paused after %s", want)
			}
		}

		store.set = fail
		attempt()
		for _, want := range []time.Duration{10, 20, 40, 60, 60} {
			wantPause(want * time.Second)
		}
		store.set = nil
		wantPause(time.Minute)

		store.del = func(context.Context, string) error { return errStore }
		putItems(t.Context(), t, ct)
		wantPause(10 * time.Second)
	})
}

func TestCacheFailurePauseValidation(t *testing.T) {
	tests := []struct {
		name           string
		first, longest time.Duration
	}{
		{"no pause", 0, time.Minute},
		{"negative", -time.Second, time.Minute},
		{"longest below the first", time.Minute, time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(http.DefaultTransport, nil, WithFailurePause(tt.first, tt.longest))
			if err == nil {
				t.Fatal("the option was accepted")
			}
			message := err.Error()
			if !strings.Contains(message, "WithFailurePause") {
				t.Fatalf("err = %q, want one that names the option", message)
			}
		})
	}
}
