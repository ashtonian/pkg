//go:build unit

package httpx

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

// Waiting leaves a standard client time for all its attempts at an origin that
// never answers, and for the stale response that stands in for it.
func TestStandardClientFallsBackToStaleAfterWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		answered := false
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			hang := answered
			answered = true
			mu.Unlock()
			if hang {
				<-r.Context().Done()
				err := context.Cause(r.Context())
				return nil, err
			}
			response := httpxtest.Reply(http.StatusOK, "b", "Cache-Control", "max-age=10", "ETag", `"e"`)
			return response, nil
		})
		lifecycle := &Lifecycle{}
		defer func() { _ = lifecycle.Close() }()
		client := httpxtest.Must(NewStandard(WithTransport(base), WithLifecycle(lifecycle), WithCache(nil, cache.WithStaleIfError(time.Hour))))
		type answer struct {
			body   string
			status string // Cache-Status
			err    error
		}
		fetch := func() answer {
			req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil))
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

// Every network attempt spends the client's budgets: one rate token admits
// one attempt, not a retry series, and a concurrency cap of one holds a
// hedge back.
func TestClientBudgetsCountNetworkAttempts(t *testing.T) {
	t.Run("rate limit and retry", func(t *testing.T) {
		up := &httpxtest.ScriptedUpstream{Statuses: []int{503, 503, 200}}
		c := httpxtest.Must(NewClient(WithTransport(up), WithRateLimit(0.001, 1),
			WithRetry(retry.WithMaxAttempts(3), retry.WithBackoff(time.Nanosecond, time.Nanosecond, 1))))
		resp, err := c.Do(httpxtest.NewGet(t, "https://example.test"))
		if err == nil {
			_ = resp.Body.Close()
		}
		unexpected := !errors.Is(err, limit.ErrRateLimited) || up.Attempts() != 1
		if unexpected {
			t.Fatalf("attempts=%d err=%v: a retry must spend a token or fail for want of one", up.Attempts(), err)
		}
	})
	t.Run("limiter and hedging", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var active, peak atomic.Int32
			up := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				n := active.Add(1)
				defer active.Add(-1)
				for old := peak.Load(); old < n && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				select {
				case <-time.After(time.Second):
					response := &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}
					return response, nil
				case <-r.Context().Done():
					err := r.Context().Err()
					return nil, err
				}
			})
			c := httpxtest.Must(NewClient(WithTransport(up), WithConcurrencyLimit(1), WithHedging(time.Millisecond)))
			resp, err := c.Do(httpxtest.NewGet(t, "https://example.test"))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			synctest.Wait()
			n := peak.Load()
			if n > 1 {
				t.Fatalf("WithConcurrencyLimit(1) let %d attempts run at once", peak.Load())
			}
		})
	})
}

// The cache answers from outside the breaker: an open breaker does not stop a
// fresh hit.
func TestClientCacheServesWhileTheBreakerIsOpen(t *testing.T) {
	var calls atomic.Int32
	up := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		callCount := calls.Add(1)
		if callCount == 1 {
			h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}, "Cache-Control": {"max-age=60"}}
			response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("cached")), Request: r}
			return response, nil
		}
		response := &http.Response{StatusCode: 503, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})
	c := httpxtest.Must(NewClient(WithTransport(up), WithCache(nil), WithCircuitBreaker(breaker.WithFailureThreshold(1))))
	read := func(url string) (int, string) {
		resp, err := c.Do(httpxtest.NewGet(t, url))
		if err != nil {
			msg := err.Error()
			return 0, msg
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		s := string(b)
		return resp.StatusCode, s
	}
	read("https://example.test/a")     // stored
	read("https://example.test/other") // 503 opens the breaker
	n, _ := read("https://example.test/other")
	if n == 503 {
		t.Fatal("setup: the breaker should be open")
	}
	count, body := read("https://example.test/a")
	if count != 200 || body != "cached" {
		t.Fatalf("a fresh hit behind an open breaker = (%d, %q)", count, body)
	}
}

// A request deposits once in a client's budget, whichever of its retry and
// hedging layers hold it. A ratio of 1 makes the request worth exactly one
// retry or hedge.
func TestClientBudgetCountsARequestOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		budget := httpxtest.Must(retry.NewBudget(1, 0))
		hook := &metrics.CountingHook{}
		upstream := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
		client := httpxtest.Must(NewClient(
			WithTransport(upstream),
			WithRetry(),
			WithHedging(time.Minute),
			WithBudget(budget),
			WithMetrics(hook),
		))

		req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, httpxtest.ItemsURL, nil))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}

		retries, refused, sent := hook.Retries.Load(), hook.RetryBudgetExhausted.Load(), upstream.Attempts()
		if retries != 1 || refused != 1 || sent != 2 {
			t.Errorf("retries=%d refused=%d attempts=%d, want 1, 1 and 2", retries, refused, sent)
		}
	})
}

func TestEgressRefusalNeverRetriesOrTripsCircuit(t *testing.T) {
	calls := 0
	base := httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, transport.ErrDestinationRefused })
	circuit := httpxtest.Must(breaker.New(base, breaker.WithFailureThreshold(1), breaker.WithIsFailure(func(*http.Response, error) bool { return true })))
	retrying := httpxtest.Must(retry.New(circuit, retry.WithRetryIf(func(*http.Response, error) bool { return true })))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example/items", nil)
	err := httpxtest.SendRequest(retrying, req)
	state := circuit.State(origin.Of(req.URL))
	unexpected := !errors.Is(err, transport.ErrDestinationRefused) || calls != 1 || state != breaker.StateClosed
	if unexpected {
		t.Fatalf("error=%v calls=%d state=%v", err, calls, state)
	}
}

// flakyThenCacheable answers 503 to its first request and a cacheable 200
// afterwards.
func flakyThenCacheable() http.RoundTripper {
	var n atomic.Int32
	thenCacheable := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}
		count := n.Add(1)
		if count == 1 {
			response := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: h, Body: http.NoBody, Request: r}
			return response, nil
		}
		h.Set("Cache-Control", "max-age=60")
		response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("ok")), Request: r}
		return response, nil
	})
	return thenCacheable
}

func getTwice(t *testing.T, c *http.Client) {
	t.Helper()
	for range 2 {
		resp, err := c.Do(httpxtest.NewGet(t, "https://api.example.com/items"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func TestClientMetricsHookSeesRetriesAndCacheEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hook := &metrics.CountingHook{}
		c := httpxtest.Must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithCache(nil),
			WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1)),
			WithMetrics(hook),
		))
		getTwice(t, c)
		// The cache wraps retry: the first call misses once and is retried
		// below the cache; the second is a hit.
		unexpected := hook.Retries.Load() != 1 || hook.CacheMisses.Load() != 1 || hook.CacheHits.Load() != 1
		if unexpected {
			t.Fatalf("retries=%d misses=%d hits=%d, want 1/1/1",
				hook.Retries.Load(), hook.CacheMisses.Load(), hook.CacheHits.Load())
		}
		unexpected = hook.Requests.Load() != 2 || hook.Responses.Load() != 2
		if unexpected {
			t.Fatalf("requests=%d responses=%d, want one per call", hook.Requests.Load(), hook.Responses.Load())
		}
	})
}

func TestExplicitLayerHooksOverrideTheClientHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientHook, retryHook, cacheHook := &metrics.CountingHook{}, &metrics.CountingHook{}, &metrics.CountingHook{}
		c := httpxtest.Must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithCache(nil, cache.WithHook(cacheHook)),
			WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1), retry.WithHook(retryHook)),
			WithMetrics(clientHook),
		))
		getTwice(t, c)
		unexpected := clientHook.Retries.Load() != 0 || clientHook.CacheHits.Load() != 0 || clientHook.CacheMisses.Load() != 0
		if unexpected {
			t.Fatal("an explicit layer hook replaces the client hook for that layer")
		}
		unexpected = retryHook.Retries.Load() != 1 || cacheHook.CacheHits.Load() != 1
		if unexpected {
			t.Fatalf("layer hooks: retries=%d hits=%d", retryHook.Retries.Load(), cacheHook.CacheHits.Load())
		}
	})
}

// alwaysFailing answers 500 to every request.
func alwaysFailing() http.RoundTripper {
	failing := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})
	return failing
}

// getAndClose sends one GET and closes what comes back. A refused request is
// the event these tests count, so its error is not a failure.
func getAndClose(t *testing.T, c *http.Client) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	closeErr := resp.Body.Close()
	if closeErr != nil {
		t.Error(closeErr)
	}
}

// The hook given to WithMetrics receives the breaker's, the rate limiter's,
// the limiter's and the hedging layer's events, each once per occurrence.
func TestClientMetricsHookSeesEveryLayer(t *testing.T) {
	t.Run("breaker and rate limit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hook := &metrics.CountingHook{}
			c := httpxtest.Must(NewClient(
				WithTransport(alwaysFailing()),
				WithCircuitBreaker(breaker.WithFailureThreshold(1)),
				WithRateLimit(1, 1),
				WithMetrics(hook),
			))
			// The first request fails and opens the breaker. The second
			// finds the bucket empty, outside the breaker.
			getAndClose(t, c)
			getAndClose(t, c)
			changes, refused := hook.CircuitStateChanges.Load(), hook.RateLimited.Load()
			if changes != 1 || refused != 1 {
				t.Fatalf("state changes=%d rate limited=%d, want 1 and 1", changes, refused)
			}
		})
	})
	t.Run("a rate limit that waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hook := &metrics.CountingHook{}
			answering := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}
				return response, nil
			})
			c := httpxtest.Must(NewClient(
				WithTransport(answering),
				WithRateLimit(1, 1, limit.WithWait()),
				WithMetrics(hook),
			))
			// The second request finds the bucket empty and is held for
			// the second its token takes.
			getAndClose(t, c)
			getAndClose(t, c)
			waits, refused, failed := hook.RateWaits.Load(), hook.RateLimited.Load(), hook.Errors.Load()
			if waits != 1 || refused != 0 || failed != 0 {
				t.Fatalf("rate waits=%d rate limited=%d errors=%d, want 1, 0 and 0", waits, refused, failed)
			}
		})
	})
	t.Run("limiter and hedging", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hook := &metrics.CountingHook{}
			c := httpxtest.Must(NewClient(
				WithTransport(&httpxtest.SlowUpstream{Latency: 200 * time.Millisecond}),
				WithConcurrencyLimit(1),
				WithHedging(50*time.Millisecond),
				WithMetrics(hook),
			))
			// The hedge is sent at 50ms and waits for the one slot, which
			// the first attempt holds until it answers.
			getAndClose(t, c)
			hedges, blocked, wins := hook.Hedges.Load(), hook.LimiterBlocked.Load(), hook.HedgeWins.Load()
			if hedges != 1 || blocked != 1 || wins != 0 {
				t.Fatalf("hedges=%d blocked=%d hedge wins=%d, want 1, 1 and 0", hedges, blocked, wins)
			}
		})
	})
	t.Run("a layer's own hook replaces it there", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			clientHook, breakerHook, rateHook := &metrics.CountingHook{}, &metrics.CountingHook{}, &metrics.CountingHook{}
			c := httpxtest.Must(NewClient(
				WithTransport(alwaysFailing()),
				WithCircuitBreaker(breaker.WithFailureThreshold(1), breaker.WithHook(breakerHook)),
				WithRateLimit(1, 1, limit.WithRateHook(rateHook)),
				WithMetrics(clientHook),
			))
			getAndClose(t, c)
			getAndClose(t, c)
			unexpected := clientHook.CircuitStateChanges.Load() != 0 || clientHook.RateLimited.Load() != 0
			if unexpected {
				t.Fatal("the client hook still received a layer's events")
			}
			changes, refused := breakerHook.CircuitStateChanges.Load(), rateHook.RateLimited.Load()
			if changes != 1 || refused != 1 {
				t.Fatalf("layer hooks: state changes=%d rate limited=%d, want 1 and 1", changes, refused)
			}
		})
	})
}

// causeHook records retry causes.
type causeHook struct {
	metrics.CountingHook
	mu     sync.Mutex
	causes []retry.Cause
}

func (h *causeHook) OnRetry(req *http.Request, attempt int, cause retry.Cause, err error) {
	h.CountingHook.OnRetry(req, attempt, cause, err)
	h.mu.Lock()
	h.causes = append(h.causes, cause)
	h.mu.Unlock()
}

func (h *causeHook) recorded() []retry.Cause {
	h.mu.Lock()
	defer h.mu.Unlock()
	causes := slices.Clone(h.causes)
	return causes
}

func TestMultiHookForwardsRetryCauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		causes, plain := &causeHook{}, &metrics.CountingHook{}
		c := httpxtest.Must(NewClient(
			WithTransport(flakyThenCacheable()),
			WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1)),
			WithMetrics(metrics.NewMultiHook(causes, nil, plain)),
		))
		getTwice(t, c)
		got := causes.recorded()
		if !slices.Equal(got, []retry.Cause{retry.CauseStatus}) {
			t.Fatalf("causes = %v, want [status]", got)
		}
		unexpected := causes.Retries.Load() != 1 || plain.Retries.Load() != 1
		if unexpected {
			t.Fatal("every hook receives OnRetry")
		}
	})
}

func TestLatencyHookKeepsABoundedWindow(t *testing.T) {
	h := httpxtest.Must(metrics.NewLatencyHook(2))
	for _, ms := range []int{300, 100, 200} {
		h.OnResponse(nil, nil, time.Duration(ms)*time.Millisecond, nil)
	}
	got := h.Recent()
	if !slices.Equal(got, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}) {
		t.Fatalf("Recent = %v, want the last two, oldest first", got)
	}
	unexpected := h.Count() != 3 || h.Sum() != 600*time.Millisecond || h.Avg() != 200*time.Millisecond
	if unexpected {
		t.Fatalf("aggregates cover every sample: count=%d sum=%s avg=%s", h.Count(), h.Sum(), h.Avg())
	}
	unexpected = h.Min() != 100*time.Millisecond || h.Max() != 300*time.Millisecond
	if unexpected {
		t.Fatalf("min=%s max=%s", h.Min(), h.Max())
	}
	h.Reset()
	unexpected = h.Count() != 0 || len(h.Recent()) != 0 || h.Max() != 0
	if unexpected {
		t.Fatal("Reset clears aggregates and window")
	}
}

type idleCounter struct {
	http.RoundTripper
	closes atomic.Int32
}

func (c *idleCounter) CloseIdleConnections() { c.closes.Add(1) }

func TestCloseIdleConnectionsReachesTheBase(t *testing.T) {
	base := &idleCounter{RoundTripper: http.DefaultTransport}
	client := httpxtest.Must(NewClient(
		WithTransport(base),
		WithCompression(),
		WithCache(nil),
		WithCircuitBreaker(),
		WithRetry(),
		WithHedging(time.Second),
		WithConcurrencyLimit(4),
		WithRateLimit(10, 10),
		WithAuth("https://api.example.com", auth.NewBearer("t")),
		WithMetrics(&metrics.CountingHook{}),
		WithLogging(nil),
	))
	client.CloseIdleConnections()
	closes := base.closes.Load()
	if closes != 1 {
		t.Fatalf("CloseIdleConnections reached the base %d times", base.closes.Load())
	}
}

func TestRejectionsCloseTheRequestBody(t *testing.T) {
	ok := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}
		return response, nil
	})
	failing := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 503, Body: http.NoBody, Request: r}
		return response, nil
	})
	tripped := httpxtest.Must(breaker.New(failing, breaker.WithFailureThreshold(1), breaker.WithOpenTimeout(time.Hour)))
	err := httpxtest.Send(t, tripped, "https://api.example.com/trip")
	if err != nil {
		t.Fatal(err)
	}
	limited := httpxtest.Must(limit.NewRate(ok, 1, 1))
	err = httpxtest.Send(t, limited, "https://api.example.com/spend") // spend the only token
	if err != nil {
		t.Fatal(err)
	}

	entered, release := make(chan struct{}), make(chan struct{})
	holding := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-release
		response := &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}
		return response, nil
	})
	full := httpxtest.Must(limit.NewConcurrency(holding, 1, limit.WithAcquireTimeout(time.Millisecond)))
	occupying := httpxtest.SendAsync(t.Context(), full, "https://api.example.com/hold") // occupy the only slot
	<-entered
	t.Cleanup(func() {
		close(release)
		occupyingErr := <-occupying
		if occupyingErr != nil {
			t.Errorf("the request holding the only slot: %v", occupyingErr)
		}
	})

	failingAuth := httpxtest.Must(auth.New(ok, auth.Binding{URL: "https://api.example.com", Provider: auth.ProviderFunc(func(*http.Request) error {
		tokenErr := errors.New("no token")
		return tokenErr
	})}))

	for name, rt := range map[string]http.RoundTripper{
		"circuit open":  tripped,
		"rate limited":  limited,
		"limiter full":  full,
		"auth provider": failingAuth,
	} {
		t.Run(name, func(t *testing.T) {
			body := &httpxtest.TrackedBody{Reader: strings.NewReader("payload")}
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example.com/x", body)
			resp, roundTripErr := rt.RoundTrip(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Error(closeErr)
				}
			}
			if roundTripErr == nil {
				t.Fatal("expected a rejection")
			}
			if !body.WasClosed() {
				t.Error("rejected request body was not closed")
			}
		})
	}
}

// EncodeRequest replaces the whole body — Body, GetBody, ContentLength — so a
// retry and a 307 redirect both carry the new payload, not one the request
// was built with.
func TestEncodeRequestReplaysTheNewPayload(t *testing.T) {
	up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://api.example.com/x", strings.NewReader(`"old"`))
	err := EncodeRequest(req, JSON, "new")
	if err != nil {
		t.Fatal(err)
	}
	retrying := httpxtest.Must(retry.New(up, retry.WithMaxAttempts(3), retry.WithBackoff(time.Millisecond, 10*time.Millisecond, 2)))
	resp, err := retrying.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(up.Bodies) != 2 || up.Bodies[0] != `"new"` || up.Bodies[1] != `"new"` {
		t.Fatalf("retry bodies = %q, want the new payload twice", up.Bodies)
	}

	var redirected []string
	var mu sync.Mutex
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		redirected = append(redirected, string(b))
		mu.Unlock()
	}))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPut, upstream.URL, strings.NewReader(`"old"`))
	err = EncodeRequest(req, JSON, "new")
	if err != nil {
		t.Fatal(err)
	}
	resp, err = upstream.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(redirected) != 1 || redirected[0] != `"new"` {
		t.Fatalf("307 replay body = %q, want the new payload", redirected)
	}
}

// A body without GetBody is never read ahead of the transport: a stalled
// stream is cut off by the client's timeout like any request, under retry and
// under hedging alike.
func TestReplayDoesNotReadAheadOfTheTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, hedge := range []bool{false, true} {
			pr, pw := io.Pipe()
			up := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done() // the stream never produces; wait to be cancelled
				_ = r.Body.Close()
				err := r.Context().Err()
				return nil, err
			})
			opts := []Option{WithTransport(up), WithTimeout(time.Second)}
			if hedge {
				opts = append(opts, WithHedging(time.Hour))
			} else {
				opts = append(opts, WithRetry())
			}
			c := httpxtest.Must(NewClient(opts...))
			done := make(chan error, 1)
			go func() {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test", pr)
				resp, err := c.Do(req)
				if err == nil {
					_ = resp.Body.Close()
				}
				done <- err
			}()
			time.Sleep(2 * time.Second)
			synctest.Wait()
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("hedge=%v: a stalled request succeeded", hedge)
				}
			default:
				t.Errorf("hedge=%v: the request outlived the client timeout reading a stalled body", hedge)
				_ = pw.Close()
				err := <-done
				t.Logf("hedge=%v: the request ended with %v once its body was closed", hedge, err)
			}
			_ = pw.Close()
		}
	})
}

// The whole client's timing, on a bubble's clock: what the integration tests
// once checked against a real server by waiting.

// countingOrigin answers every request with status(), a body naming the
// request's number, the current Date and its cache headers.
type countingOrigin struct {
	requests atomic.Int32
	status   func() int
	header   []string // key, value pairs
}

func (o *countingOrigin) RoundTrip(r *http.Request) (*http.Response, error) {
	n := o.requests.Add(1)
	h := http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}
	for i := 0; i+1 < len(o.header); i += 2 {
		h.Set(o.header[i], o.header[i+1])
	}
	code := http.StatusOK
	if o.status != nil {
		code = o.status()
	}
	roundTrip := &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader("response-" + strconv.Itoa(int(n)))), Request: r}
	return roundTrip, nil
}

// clientGet returns the status, Cache-Status and body of a GET through c, or
// its error.
func clientGet(t *testing.T, c *http.Client) (int, string, string, error) {
	resp, err := c.Do(httpxtest.NewGet(t, "https://api.example.com/x"))
	if err != nil {
		return 0, "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	cacheStatus := resp.Header.Get("Cache-Status")
	s := string(body)
	return resp.StatusCode, cacheStatus, s, err
}

// The breaker opens after its failures, stays open for its timeout, then
// closes again after its successes.
func TestClientCircuitRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failing atomic.Bool
		failing.Store(true)
		up := &countingOrigin{status: func() int {
			if failing.Load() {
				return http.StatusInternalServerError
			}
			return http.StatusOK
		}}
		c := httpxtest.Must(NewClient(WithTransport(up), WithCircuitBreaker(
			breaker.WithFailureThreshold(2), breaker.WithSuccessThreshold(2), breaker.WithOpenTimeout(50*time.Millisecond))))

		for range 2 {
			_, _, _, _ = clientGet(t, c)
		}
		_, _, _, err := clientGet(t, c)
		if !errors.Is(err, breaker.ErrOpen) {
			t.Fatalf("after two failures: err = %v, want breaker.ErrOpen", err)
		}
		time.Sleep(25 * time.Millisecond)
		_, _, _, err = clientGet(t, c)
		if !errors.Is(err, breaker.ErrOpen) {
			t.Fatalf("halfway through the open timeout: err = %v, want breaker.ErrOpen", err)
		}

		failing.Store(false)
		time.Sleep(26 * time.Millisecond) // past the open timeout
		for i := range 3 {
			code, _, _, clientGetErr := clientGet(t, c)
			if clientGetErr != nil || code != http.StatusOK {
				t.Fatalf("request %d after the open timeout: %d, %v", i, code, clientGetErr)
			}
		}
		n := up.requests.Load()
		if n != 5 {
			t.Errorf("origin saw %d requests, want the 2 failures and 3 after recovery", n)
		}
	})
}

// A stale response within stale-while-revalidate is served at once, while
// one revalidation refreshes the cache behind it.
func TestClientServesStaleWhileRevalidating(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := &countingOrigin{header: []string{"Cache-Control", "max-age=1"}}
		c := httpxtest.Must(NewClient(WithTransport(up), WithCache(nil, cache.WithStaleWhileRevalidate(10*time.Second))))

		_, _, first, err := clientGet(t, c)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second) // stale, within the revalidation window

		start := time.Now()
		_, _, stale, err := clientGet(t, c)
		if err != nil {
			t.Fatal(err)
		}
		unexpected := stale != first || time.Since(start) != 0
		if unexpected {
			t.Errorf("got %q after %v, want the stale %q at once", stale, time.Since(start), first)
		}
		synctest.Wait()
		n := up.requests.Load()
		if n != 2 {
			t.Fatalf("origin saw %d requests, want one revalidation", n)
		}
		_, _, fresh, _ := clientGet(t, c)
		if fresh != "response-2" {
			t.Errorf("after revalidation got %q, want the refreshed response-2", fresh)
		}
	})
}

// A stale response within stale-if-error answers for an origin that fails.
func TestClientServesStaleIfError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failing atomic.Bool
		up := &countingOrigin{
			header: []string{"Cache-Control", "max-age=1"},
			status: func() int {
				if failing.Load() {
					return http.StatusBadGateway
				}
				return http.StatusOK
			},
		}
		c := httpxtest.Must(NewClient(WithTransport(up), WithCache(nil, cache.WithStaleIfError(time.Minute))))

		_, _, first, err := clientGet(t, c)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		failing.Store(true)

		code, cacheStatus, body, err := clientGet(t, c)
		if err != nil || code != http.StatusOK || body != first {
			t.Fatalf("got %d %q, %v; want the stale 200 %q", code, body, err, first)
		}
		if !strings.HasPrefix(cacheStatus, "httpx; hit") {
			t.Errorf("Cache-Status = %q, want a stale hit", cacheStatus)
		}
	})
}

// The client's retry waits the Retry-After the origin asks for, exactly so
// without jitter.
func TestClientRetryHonoursRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		up := httpxtest.NewTimedUpstream(httpxtest.RetryAfterReply(http.StatusTooManyRequests, "1"), httpxtest.StatusReply(http.StatusOK))
		c := httpxtest.Must(NewClient(WithTransport(up), WithRetry(retry.WithMaxAttempts(3), retry.WithJitter(0),
			retry.WithBackoff(time.Millisecond, 2*time.Second, 1)))) // max wait admits Retry-After: 1

		code, _, _, err := clientGet(t, c)
		if err != nil || code != http.StatusOK {
			t.Fatalf("got %d, %v; want 200 after the retry", code, err)
		}
		got := up.AttemptTimes()
		if len(got) != 2 || got[1] != time.Second {
			t.Errorf("attempts at %v, want [0s 1s]", got)
		}
	})
}

// With the retry layer above the limiter, as the client builds them, a retried
// attempt and every later call wait out the pause a 429 set.
func TestClientRetriesWaitOutTheServerPause(t *testing.T) {
	const fallback = 30 * time.Second
	tests := []struct {
		name  string
		reply httpxtest.TimedReply
		want  []time.Duration
	}{
		// The pause is longer than a retry may wait, so the first call returns
		// its 429 and the next one is held.
		{name: "Retry-After past the retry's limit", reply: httpxtest.RetryAfterReply(429, "60"),
			want: []time.Duration{0, time.Minute}},
		// The retry comes back after its own backoff, and the limiter holds it.
		{name: "no Retry-After", reply: httpxtest.StatusReply(429),
			want: []time.Duration{0, fallback, fallback}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := httpxtest.NewTimedUpstream(tt.reply, httpxtest.StatusReply(200))
				c := httpxtest.Must(NewClient(WithTransport(up), WithTimeout(0),
					WithRateLimit(5, 5, limit.WithWait(), limit.WithServerPause(fallback)),
					WithRetry(retry.WithMaxAttempts(3), retry.WithBackoff(100*time.Millisecond, 10*time.Second, 2))))
				for range 2 {
					resp, err := c.Do(httpxtest.NewGet(t, "https://api.example.com/x"))
					if err != nil {
						t.Fatal(err)
					}
					_ = resp.Body.Close()
				}
				got := up.AttemptTimes()
				if !slices.Equal(got, tt.want) {
					t.Fatalf("attempts arrived at %v, want %v", got, tt.want)
				}
			})
		})
	}
}

func TestTokenConcurrent401RefreshAndReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rejected, refreshed atomic.Int32
		allRejected := make(chan struct{})
		source := httpxtest.Must(auth.NewTokenSource("old", time.Time{}, func(context.Context) (string, time.Time, error) { refreshed.Add(1); return "new", time.Time{}, nil }))
		defer httpxtest.Close(t, source)
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil || string(body) != "payload" {
				t.Errorf("body=%q err=%v", body, err)
			}
			authorization := r.Header.Get("Authorization")
			if authorization == "Bearer old" {
				n := rejected.Add(1)
				if n == 100 {
					close(allRejected)
				}
				<-allRejected
				response := httpxtest.Reply(401, "rejected")
				return response, nil
			}
			authorization = r.Header.Get("Authorization")
			if authorization != "Bearer new" {
				t.Error("incorrect replay credential")
			}
			response := httpxtest.Reply(200, "accepted")
			return response, nil
		})
		client := httpxtest.Must(NewClient(WithTransport(base), WithTokenAuth("https://api.example", source)))
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example/items", strings.NewReader("payload"))
				resp, err := client.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != 200 {
					t.Errorf("status=%d", resp.StatusCode)
				}
			})
		}
		wg.Wait()
		unexpected := rejected.Load() != 100 || refreshed.Load() != 1
		if unexpected {
			t.Fatalf("401s=%d refreshes=%d", rejected.Load(), refreshed.Load())
		}
	})
}
