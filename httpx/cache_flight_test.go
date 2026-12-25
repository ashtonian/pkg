//go:build unit

package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const fetchTime = 150 * time.Millisecond

// responder answers an origin's n-th request.
type responder func(n int, r *http.Request) *http.Response

// slowly makes respond take fetchTime, or until the request's context ends.
func slowly(respond responder) *origin {
	o := &origin{respond: func(n int, r *http.Request) *http.Response {
		select {
		case <-time.After(fetchTime):
		case <-r.Context().Done():
		}
		response := respond(n, r)
		return response
	}}
	return o
}

func cacheable(body string) responder {
	respond := func(int, *http.Request) *http.Response {
		response := reply(http.StatusOK, body, "Cache-Control", "max-age=60")
		return response
	}
	return respond
}

// outcome is what one of several concurrent callers received.
type outcome struct {
	body   string
	status string // Cache-Status
	err    error
	took   time.Duration
}

// call sends one GET of itemsURL and reads its body.
func call(ctx context.Context, rt http.RoundTripper, kv ...string) outcome {
	start := time.Now()
	req := must(http.NewRequestWithContext(ctx, http.MethodGet, itemsURL, nil))
	for i := 0; i+1 < len(kv); i += 2 {
		req.Header.Add(kv[i], kv[i+1])
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		failed := outcome{err: err, took: time.Since(start)}
		return failed
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	received := outcome{body: string(body), status: resp.Header.Get("Cache-Status"), err: err, took: time.Since(start)}
	return received
}

// together starts n callers in order, each once the one before it waits, and
// returns what they received.
func together(n int, send func(i int) outcome) []outcome {
	results := make([]outcome, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { results[i] = send(i) })
		synctest.Wait()
	}
	wg.Wait()
	return results
}

func wantOriginCalls(t *testing.T, o *origin, want int) {
	t.Helper()
	got := o.count()
	if got != want {
		t.Errorf("origin saw %d requests, want %d", got, want)
	}
}

func TestCacheCoalescesColdMisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(cacheable("slow"))
		hook := &cacheEvents{}
		ct := newCache(t, o, WithCacheHook(hook))

		results := together(20, func(int) outcome {
			got := call(t.Context(), ct)
			return got
		})

		wantOriginCalls(t, o, 1)
		for i, got := range results {
			status := "httpx; fwd=miss; collapsed"
			if i == 0 {
				status = "httpx; fwd=miss; stored"
			}
			want := outcome{body: "slow", status: status, took: fetchTime}
			if got != want {
				t.Errorf("caller %d received %+v, want %+v", i, got, want)
			}
		}
		misses, hits := hook.CacheMisses.Load(), hook.CacheHits.Load()
		if misses != 20 || hits != 0 {
			t.Errorf("the hook saw %d misses and %d hits, want one miss per caller", misses, hits)
		}
	})
}

// The first response can't answer the callers that waited for it, so they all
// go to the origin at once, and once that is known nobody waits again.
func TestCacheDoesNotQueueBehindUnstoredResponses(t *testing.T) {
	small := []CacheOption{WithMaxCacheBodyBytes(4)}
	tiny := must(NewMemoryCache(WithMaxBytes(1)))
	tests := []struct {
		name     string
		store    CacheStore
		respond  func(int, *http.Request) *http.Response
		opts     []CacheOption
		remember bool
	}{
		{"no-store", nil, func(int, *http.Request) *http.Response {
			response := reply(http.StatusOK, "b", "Cache-Control", "no-store")
			return response
		}, nil, true},
		{"validated on every use", nil, func(int, *http.Request) *http.Response {
			response := reply(http.StatusOK, "b", "Cache-Control", "no-cache", "ETag", `"e"`)
			return response
		}, nil, true},
		{"too large for the transport", nil, cacheable("larger than four"), small, true},
		{"too large for the store", tiny, cacheable("b"), nil, true},
		{"server error", nil, func(int, *http.Request) *http.Response {
			response := reply(http.StatusBadGateway, "b")
			return response
		}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := slowly(tt.respond)
				ct := must(NewCacheTransport(o, tt.store, tt.opts...))
				defer func() { _ = ct.Close() }()
				send := func(int) outcome {
					got := call(t.Context(), ct)
					return got
				}

				first := together(10, send)
				second := together(10, send)

				wantOriginCalls(t, o, 20)
				for i, got := range slices.Concat(first, second) {
					want := fetchTime
					waited := i%10 > 0 && (i < 10 || !tt.remember)
					if waited {
						want = 2 * fetchTime
					}
					if got.err != nil || got.took != want {
						t.Errorf("caller %d took %s (error %v), want %s", i, got.took, got.err, want)
					}
				}
			})
		})
	}
}

// A key whose responses become reusable is coalesced again.
func TestCacheCoalescesAgainOnceStored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(func(n int, _ *http.Request) *http.Response {
			policy := "max-age=60"
			if n == 1 {
				policy = "no-store"
			}
			response := reply(http.StatusOK, "b", "Cache-Control", policy)
			return response
		})
		ct := newCache(t, o)
		send := func(int) outcome {
			got := call(t.Context(), ct)
			return got
		}
		send(0) // not stored
		send(0) // stored
		time.Sleep(2 * time.Minute)

		together(10, send)

		wantOriginCalls(t, o, 3)
	})
}

func TestCacheTransportErrorReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := errors.New("connection refused")
		ct := must(NewCacheTransport(stubRoundTripper(func(*http.Request) (*http.Response, error) {
			time.Sleep(fetchTime)
			return nil, refused
		}), nil))
		defer func() { _ = ct.Close() }()

		results := together(5, func(int) outcome {
			got := call(t.Context(), ct)
			return got
		})

		for i, got := range results {
			if !errors.Is(got.err, refused) || got.took > 2*fetchTime {
				t.Errorf("caller %d: %v after %s, want its own refusal within two fetches", i, got.err, got.took)
			}
		}
	})
}

func TestCacheWaiterCancelsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(cacheable("b"))
		ct := newCache(t, o)

		results := together(3, func(i int) outcome {
			if i != 1 {
				got := call(t.Context(), ct)
				return got
			}
			short, cancel := context.WithTimeout(t.Context(), fetchTime/3)
			defer cancel()
			got := call(short, ct)
			return got
		})

		wantOriginCalls(t, o, 1)
		if !errors.Is(results[1].err, context.DeadlineExceeded) || results[1].took != fetchTime/3 {
			t.Errorf("the cancelled waiter received %+v, want its own deadline at once", results[1])
		}
		for _, i := range []int{0, 2} {
			if results[i].err != nil || results[i].body != "b" {
				t.Errorf("caller %d received %+v", i, results[i])
			}
		}
	})
}

// A leader that gives up, or whose transport panics, leaves one of the waiters
// to fetch for the rest.
func TestCacheSurvivesItsLeader(t *testing.T) {
	leaders := map[string]func(ctx context.Context, rt http.RoundTripper) outcome{
		"cancelled": func(ctx context.Context, rt http.RoundTripper) outcome {
			short, cancel := context.WithTimeout(ctx, fetchTime/3)
			defer cancel()
			got := call(short, rt)
			return got
		},
		"panicking": func(ctx context.Context, rt http.RoundTripper) (got outcome) {
			defer func() { got.err = fmt.Errorf("recovered: %v", recover()) }()
			got = call(ctx, rt, "X-Panic", "yes")
			return got
		},
	}
	for name, leader := range leaders {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := slowly(func(_ int, r *http.Request) *http.Response {
					panics := r.Header.Get("X-Panic")
					if panics != "" {
						panic("transport bug")
					}
					response := reply(http.StatusOK, "b", "Cache-Control", "max-age=60")
					return response
				})
				ct := must(NewCacheTransport(stubRoundTripper(func(r *http.Request) (*http.Response, error) {
					resp, _ := o.RoundTrip(r)
					err := r.Context().Err()
					if err != nil {
						return nil, err
					}
					return resp, nil
				}), nil))
				defer func() { _ = ct.Close() }()

				results := together(10, func(i int) outcome {
					if i == 0 {
						got := leader(t.Context(), ct)
						return got
					}
					got := call(t.Context(), ct)
					return got
				})

				wantOriginCalls(t, o, 2)
				if results[0].err == nil {
					t.Error("the leader reported no error")
				}
				for i, got := range results[1:] {
					if got.err != nil || got.body != "b" {
						t.Errorf("waiter %d received %+v", i+1, got)
					}
				}
			})
		})
	}
}

// Requests that one response can't answer are never made to wait for each
// other's, or stop waiting once they see it.
func TestCacheCoalescesOnlyWhatOneResponseAnswers(t *testing.T) {
	tests := []struct {
		name   string
		header string
		vary   string
		took   time.Duration // the second caller's
	}{
		{"two identities", "Authorization", "", fetchTime},
		{"two Vary variants", "Accept-Language", "Accept-Language", 2 * fetchTime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := slowly(func(_ int, r *http.Request) *http.Response {
					response := reply(http.StatusOK, r.Header.Get(tt.header), "Cache-Control", "max-age=60")
					if tt.vary != "" {
						response.Header.Set("Vary", tt.vary)
					}
					return response
				})
				ct := newCache(t, o)
				values := []string{"one", "two"}

				results := together(2, func(i int) outcome {
					got := call(t.Context(), ct, tt.header, values[i])
					return got
				})

				wantOriginCalls(t, o, 2)
				for i, want := range []outcome{{body: "one", took: fetchTime}, {body: "two", took: tt.took}} {
					got := results[i]
					if got.body != want.body || got.took != want.took {
						t.Errorf("%s received %+v, want body %q after %s", values[i], got, want.body, want.took)
					}
				}
			})
		})
	}
}

func TestCacheRequestThatMustValidateDoesNotWait(t *testing.T) {
	for _, directive := range []string{"no-cache", "max-age=0", "no-store"} {
		t.Run(directive, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := slowly(cacheable("b"))
				ct := newCache(t, o)

				results := together(2, func(i int) outcome {
					if i == 0 {
						got := call(t.Context(), ct)
						return got
					}
					got := call(t.Context(), ct, "Cache-Control", directive)
					return got
				})

				wantOriginCalls(t, o, 2)
				if results[1].took != fetchTime {
					t.Errorf("took %s, want one fetch", results[1].took)
				}
			})
		})
	}
}

// A caller that refuses origin I/O gets its 504 without waiting for a fetch
// that others wait for.
func TestCacheOnlyIfCachedDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(cacheable("b"))
		ct := newCache(t, o)

		results := together(2, func(i int) outcome {
			if i == 0 {
				got := call(t.Context(), ct)
				return got
			}
			got := call(t.Context(), ct, "Cache-Control", "only-if-cached")
			return got
		})

		wantOriginCalls(t, o, 1)
		if results[1].took != 0 || results[1].status != "httpx; fwd=miss; detail=only-if-cached" {
			t.Errorf("received %+v, want an immediate 504", results[1])
		}
	})
}

// A write that lands while a read is in flight sends the callers that wait for
// that read to the origin: what it returns predates the write.
func TestCacheWaitersNeverReceiveAnInvalidatedResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		state := "old"
		ct := must(NewCacheTransport(stubRoundTripper(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			if r.Method == http.MethodPost {
				state = "new"
			}
			seen := state
			mu.Unlock()
			if r.Method == http.MethodGet {
				time.Sleep(fetchTime)
			}
			response := reply(http.StatusOK, seen, "Cache-Control", "max-age=60")
			return response, nil
		}), nil))
		defer func() { _ = ct.Close() }()

		results := together(4, func(i int) outcome {
			if i == 3 {
				time.Sleep(fetchTime / 3)
				sendItems(t, ct, http.MethodPost, nil)
				return outcome{}
			}
			got := call(t.Context(), ct)
			return got
		})

		if results[0].body != "old" {
			t.Errorf("the read before the write received %q", results[0].body)
		}
		for _, i := range []int{1, 2} {
			got := results[i]
			if got.body != "new" || got.took != fetchTime/3+fetchTime {
				t.Errorf("waiter %d received %q after %s, want the new state, asked for when the write landed", i, got.body, got.took)
			}
		}
		after := call(t.Context(), ct)
		if after.body != "new" || after.status != "httpx; hit" {
			t.Errorf("the next read received %+v, want the new state from the store", after)
		}
	})
}

// revalidated answers a first request with a response fresh for ten seconds
// and every conditional one with a 304.
func revalidated(policy string) *origin {
	o := slowly(func(_ int, r *http.Request) *http.Response {
		validator := r.Header.Get("If-None-Match")
		status, body := http.StatusOK, "b"
		if validator != "" {
			status, body = http.StatusNotModified, ""
		}
		response := reply(status, body, "Cache-Control", policy, "ETag", `"e"`)
		return response
	})
	return o
}

func TestCacheCoalescesValidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := revalidated("max-age=10")
		hook := &cacheEvents{}
		ct := newCache(t, o, WithCacheHook(hook))
		call(t.Context(), ct)
		time.Sleep(time.Minute)

		results := together(10, func(int) outcome {
			got := call(t.Context(), ct)
			return got
		})

		wantOriginCalls(t, o, 2)
		for i, got := range results {
			status := "httpx; fwd=stale; collapsed"
			if i == 0 {
				status = "httpx; fwd=stale; fwd-status=304"
			}
			if got.body != "b" || got.status != status {
				t.Errorf("caller %d received %+v, want status %q", i, got, status)
			}
		}
		misses, hits := hook.CacheMisses.Load(), hook.CacheHits.Load()
		if misses != 1 || hits != 10 {
			t.Errorf("the hook saw %d misses and %d hits, want 1 and 10", misses, hits)
		}
	})
}

// A request that refuses stale responses waits for the background refresh that
// an earlier one started.
func TestCacheWaitsForBackgroundRevalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := revalidated("max-age=10, stale-while-revalidate=3600")
		ct := newCache(t, o)
		call(t.Context(), ct)
		time.Sleep(time.Minute)

		results := together(3, func(i int) outcome {
			if i == 0 {
				got := call(t.Context(), ct)
				return got
			}
			got := call(t.Context(), ct, "Cache-Control", "max-age=5")
			return got
		})

		wantOriginCalls(t, o, 2)
		if results[0].status != "httpx; hit; detail=stale-while-revalidate" || results[0].took != 0 {
			t.Errorf("the first caller received %+v, want the stale response at once", results[0])
		}
		for _, i := range []int{1, 2} {
			if results[i].status != "httpx; fwd=stale; collapsed" {
				t.Errorf("caller %d received %+v, want the refreshed response", i, results[i])
			}
		}
	})
}

func TestCacheCoalescesQueriesByBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := slowly(cacheable("b"))
		ct := newCache(t, o, WithQueryCache(64))
		bodies := []string{"one", "one", "two", "one"}

		results := together(len(bodies), func(i int) outcome {
			req := must(http.NewRequestWithContext(t.Context(), methodQuery, itemsURL, strings.NewReader(bodies[i])))
			req.Header.Set("Content-Type", "application/json")
			resp, err := ct.RoundTrip(req)
			if err != nil {
				failed := outcome{err: err}
				return failed
			}
			_ = resp.Body.Close()
			got := outcome{status: resp.Header.Get("Cache-Status")}
			return got
		})

		wantOriginCalls(t, o, 2)
		var statuses []string
		for _, got := range results {
			statuses = append(statuses, got.status)
		}
		stored, collapsed := "httpx; fwd=miss; stored", "httpx; fwd=miss; collapsed"
		want := []string{stored, collapsed, stored, collapsed}
		if !slices.Equal(statuses, want) {
			t.Errorf("Cache-Status = %q, want %q", statuses, want)
		}
	})
}

// A caller waits for a fetch that hangs only so long.
func TestCacheCoalesceTimeout(t *testing.T) {
	tests := []struct {
		name string
		opts []CacheOption
		want time.Duration
	}{
		{"default", nil, DefaultCoalesceTimeout + fetchTime},
		{"configured", []CacheOption{WithCoalesceTimeout(time.Second)}, time.Second + fetchTime},
		{"off", []CacheOption{WithCoalesceTimeout(0)}, fetchTime},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &origin{respond: func(n int, r *http.Request) *http.Response {
					wait := fetchTime
					if n == 1 {
						wait = time.Minute
					}
					time.Sleep(wait)
					response := cacheable("b")(n, r)
					return response
				}}
				ct := newCache(t, o, tt.opts...)

				results := together(3, func(int) outcome {
					got := call(t.Context(), ct)
					return got
				})

				wantOriginCalls(t, o, 3)
				for _, i := range []int{1, 2} {
					if results[i].body != "b" || results[i].took != tt.want {
						t.Errorf("caller %d received %+v, want the response after %s", i, results[i], tt.want)
					}
				}
			})
		})
	}
}

// Waiting leaves a standard client time for all its attempts at an origin that
// never answers, and for the stale response that stands in for it.
func TestStandardClientFallsBackToStaleAfterWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		answered := false
		base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			hang := answered
			answered = true
			mu.Unlock()
			if hang {
				<-r.Context().Done()
				err := context.Cause(r.Context())
				return nil, err
			}
			response := reply(http.StatusOK, "b", "Cache-Control", "max-age=10", "ETag", `"e"`)
			return response, nil
		})
		lifecycle := &Lifecycle{}
		defer func() { _ = lifecycle.Close() }()
		client := must(NewStandard(WithTransport(base), WithLifecycle(lifecycle), WithCache(nil, WithStaleIfError(time.Hour))))
		type answer struct {
			body   string
			status string // Cache-Status
			err    error
		}
		fetch := func() answer {
			req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, itemsURL, nil))
			resp, err := client.Do(req)
			if err != nil {
				failed := answer{err: err}
				return failed
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			got := answer{body: string(body), status: resp.Header.Get("Cache-Status"), err: err}
			return got
		}
		fetch()
		time.Sleep(time.Minute)

		answers := make([]answer, 5)
		var wg sync.WaitGroup
		for i := range answers {
			wg.Go(func() { answers[i] = fetch() })
			synctest.Wait()
		}
		wg.Wait()

		for i, got := range answers {
			if got.body != "b" || got.status != "httpx; hit; detail=stale-if-error" {
				t.Errorf("caller %d received %+v, want the stale response", i, got)
			}
		}
	})
}

// Nothing of a flight stays behind once its callers have returned.
func TestCacheFlightsLeaveNothingBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ct := newCache(t, slowly(cacheable("b")))
		for i := range 50 {
			key := fmt.Sprint(i)
			together(3, func(int) outcome {
				got := call(t.Context(), ct, "Authorization", key)
				return got
			})
		}
		for i := range ct.stripes {
			active := len(ct.stripes[i].active)
			if active != 0 {
				t.Errorf("stripe %d still tracks %d keys", i, active)
			}
		}
	})
}

// A request whose lookup came just before another's response was stored looks
// again instead of fetching once more.
func TestCacheReadLooksAgainAfterALanding(t *testing.T) {
	stripe := &cacheStripe{}
	first, second := stripe.beginRead("k", "k"), stripe.beginRead("k", "k")
	defer first.release()
	defer second.release()
	first.observeLandings()
	second.observeLandings()

	_, leads := first.join()
	if !leads {
		t.Fatal("the first request must lead")
	}
	first.land(false)

	flight, leads := second.join()
	if flight != nil || leads {
		t.Errorf("join = %v, %v; want the caller to look again", flight, leads)
	}
	second.observeLandings()
	_, leads = second.join()
	if !leads {
		t.Error("nothing landed since the second lookup: the request must lead")
	}
	second.land(false)
}
