//go:build unit

package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// BenchmarkHedgingRoundTrip measures the hedging layer's own cost over an
// upstream that answers at once, so no hedge fires: the per-request work
// of choosing the delay and recording a sample, at full concurrency, with a
// full sample window.
func BenchmarkHedgingRoundTrip(b *testing.B) {
	upstream := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})
	for _, tt := range []struct {
		name string
		rt   http.RoundTripper
	}{
		{"static", httpxtest.Must(NewHedging(upstream, time.Hour))},
		{"adaptive", httpxtest.Must(NewAdaptiveHedging(upstream, 0.95))},
	} {
		b.Run(tt.name, func(b *testing.B) {
			req, _ := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://api.example.com/x", nil)
			for range 2000 {
				resp, err := tt.rt.RoundTrip(req)
				if err != nil {
					b.Fatal(err)
				}
				_ = resp.Body.Close()
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					resp, err := tt.rt.RoundTrip(req)
					if err != nil {
						b.Error(err)
						return
					}
					_ = resp.Body.Close()
				}
			})
		})
	}
}

// hedgedGet sends method through rt and returns the winning body and how
// long the round trip took.
func hedgedGet(t *testing.T, rt http.RoundTripper, method string) (string, time.Duration) {
	t.Helper()
	req, _ := http.NewRequest(method, "https://api.example.com/x", nil)
	start := time.Now()
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	s := string(body)
	return s, took
}

// A hedge is launched exactly one delay after each attempt still pending, up
// to the concurrency cap, and the first response wins.
func TestHedgingLaunchesAfterItsDelay(t *testing.T) {
	slowFirst := func(n int) time.Duration {
		if n == 0 {
			return time.Second
		}
		return 0
	}
	allSlow := func(int) time.Duration { return 500 * time.Millisecond }
	tests := []struct {
		name     string
		delay    time.Duration
		opts     []HedgingOption
		method   string
		latency  func(int) time.Duration
		launches []time.Duration
		winner   string
		took     time.Duration
		hedges   int64
		wins     int64
	}{
		{"a fast attempt is not hedged", time.Hour, nil, http.MethodGet,
			func(int) time.Duration { return 10 * time.Millisecond }, []time.Duration{0}, "0", 10 * time.Millisecond, 0, 0},
		{"a slow attempt is hedged and the hedge wins", 50 * time.Millisecond, nil, http.MethodGet,
			slowFirst, []time.Duration{0, 50 * time.Millisecond}, "1", 50 * time.Millisecond, 1, 1},
		{"two attempts by default", 10 * time.Millisecond, nil, http.MethodGet,
			allSlow, []time.Duration{0, 10 * time.Millisecond}, "0", 500 * time.Millisecond, 1, 0},
		{"WithMaxHedgedRequests raises the cap", 10 * time.Millisecond, []HedgingOption{WithMaxHedgedRequests(3)}, http.MethodGet,
			allSlow, []time.Duration{0, 10 * time.Millisecond, 20 * time.Millisecond}, "0", 500 * time.Millisecond, 2, 0},
		{"POST is not hedged by default", 10 * time.Millisecond, nil, http.MethodPost,
			slowFirst, []time.Duration{0}, "0", time.Second, 0, 0},
		{"WithHedgeIf hedges POST", 10 * time.Millisecond, []HedgingOption{WithHedgeIf(func(r *http.Request) bool {
			matched := r.Method == http.MethodPost
			return matched
		})}, http.MethodPost,
			slowFirst, []time.Duration{0, 10 * time.Millisecond}, "1", 10 * time.Millisecond, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := httpxtest.NewHedgedUpstream(tt.latency)
				hook := &retryEvents{}
				opts := append([]HedgingOption{WithHedgingHook(hook)}, tt.opts...)
				winner, took := hedgedGet(t, httpxtest.Must(NewHedging(up, tt.delay, opts...)), tt.method)
				synctest.Wait()
				if winner != tt.winner || took != tt.took {
					t.Errorf("attempt %s won after %v, want attempt %s after %v", winner, took, tt.winner, tt.took)
				}
				got := up.Launches()
				if !slices.Equal(got, tt.launches) {
					t.Errorf("attempts launched at %v, want %v", got, tt.launches)
				}
				hedges, wins := hook.Hedges.Load(), hook.HedgeWins.Load()
				if hedges != tt.hedges || wins != tt.wins {
					t.Errorf("hook saw %d hedges and %d hedge wins, want %d and %d", hedges, wins, tt.hedges, tt.wins)
				}
			})
		})
	}
}

// The adaptive transport hedges after its initial delay until it has ten
// samples, then after the configured percentile of the latencies it saw.
func TestAdaptiveHedgingDelayFollowsObservedLatency(t *testing.T) {
	t.Run("the initial delay before ten samples", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			up := httpxtest.NewHedgedUpstream(func(n int) time.Duration {
				if n == 0 {
					return time.Second
				}
				return 0
			})
			_, took := hedgedGet(t, httpxtest.Must(NewAdaptiveHedging(up, 0.95)), http.MethodGet)
			if took != 100*time.Millisecond {
				t.Errorf("hedged after %v, want the initial 100ms", took)
			}
		})
	})
	t.Run("the percentile after ten samples", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			up := httpxtest.NewHedgedUpstream(func(n int) time.Duration {
				switch {
				case n < 10:
					return 30 * time.Millisecond // ten quick requests, under the initial delay
				case n == 10:
					return time.Second // the next request's first attempt
				}
				return 0
			})
			rt := httpxtest.Must(NewAdaptiveHedging(up, 0.95))
			for range 10 {
				hedgedGet(t, rt, http.MethodGet)
			}
			winner, took := hedgedGet(t, rt, http.MethodGet)
			synctest.Wait()
			if winner != "11" || took != 30*time.Millisecond {
				t.Errorf("attempt %s won after %v, want the hedge after the observed 30ms", winner, took)
			}
		})
	})
}

// eligibilityUpstream answers each attempt after latency(r), or fails it
// with err(r), and counts attempts.
type eligibilityUpstream struct {
	latency  func(*http.Request) time.Duration
	err      func(*http.Request) error
	attempts atomic.Int32
}

func (u *eligibilityUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	u.attempts.Add(1)
	select {
	case <-time.After(u.latency(r)):
	case <-r.Context().Done():
		err := r.Context().Err()
		return nil, err
	}
	if u.err != nil {
		err := u.err(r)
		if err != nil {
			return nil, err
		}
	}
	roundTrip := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
	return roundTrip, nil
}

// The adaptive delay is trained only by the requests it controls: hedged
// requests that got a response. Ten cheap POSTs, unhedged by default, or
// ten cheap failed GETs leave a later 40ms GET unhedged under the initial
// delay, as on a cold transport; ten cheap successful GETs, or POSTs a
// custom predicate hedges, lower the delay and the same GET is hedged.
func TestAdaptiveHedgingTrainsOnHedgedResponses(t *testing.T) {
	slowGet := func(r *http.Request) time.Duration {
		matched := r.Method == http.MethodGet && r.Header.Get("X-Warmup") == ""
		if matched {
			return 40 * time.Millisecond
		}
		return time.Millisecond
	}
	failWarmup := func(r *http.Request) error {
		xWarmup := r.Header.Get("X-Warmup")
		if xWarmup != "" {
			err := errors.New("refused")
			return err
		}
		return nil
	}
	postsHedged := WithHedgeIf(func(r *http.Request) bool {
		matched := r.Method == http.MethodGet || r.Method == http.MethodPost
		return matched
	})
	for _, tt := range []struct {
		name         string
		opts         []HedgingOption
		warmupMethod string
		warmupBody   func() io.Reader // nil: no body
		failWarmup   bool
		wantAttempts int32 // for the 40ms GET
	}{
		{name: "cold", wantAttempts: 1},
		{name: "after POSTs", warmupMethod: http.MethodPost, warmupBody: func() io.Reader {
			warmupBody := strings.NewReader("x")
			return warmupBody
		}, wantAttempts: 1},
		{name: "after failed GETs", warmupMethod: http.MethodGet, failWarmup: true, wantAttempts: 1},
		{name: "after GETs", warmupMethod: http.MethodGet, wantAttempts: 2},
		{name: "after POSTs a predicate hedges", opts: []HedgingOption{postsHedged}, warmupMethod: http.MethodPost, warmupBody: func() io.Reader {
			warmupBody := strings.NewReader("x")
			return warmupBody
		}, wantAttempts: 2},
		{name: "after unreplayable POSTs a predicate selects", opts: []HedgingOption{postsHedged}, warmupMethod: http.MethodPost, warmupBody: func() io.Reader {
			warmupBody := io.MultiReader(strings.NewReader("x"))
			return warmupBody
		}, wantAttempts: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := &eligibilityUpstream{latency: slowGet}
				if tt.failWarmup {
					up.err = failWarmup
				}
				rt := httpxtest.Must(NewAdaptiveHedging(up, 0.95, tt.opts...))
				if tt.warmupMethod != "" {
					for range 10 {
						var body io.Reader
						if tt.warmupBody != nil {
							body = tt.warmupBody()
						}
						req, _ := http.NewRequest(tt.warmupMethod, "https://api.example.com/x", body)
						req.Header.Set("X-Warmup", "1")
						resp, err := rt.RoundTrip(req)
						if err == nil {
							resp.Body.Close()
						}
					}
				}
				synctest.Wait()
				up.attempts.Store(0)
				hedgedGet(t, rt, http.MethodGet)
				synctest.Wait()
				got := up.attempts.Load()
				if got != tt.wantAttempts {
					t.Fatalf("the 40ms GET made %d attempts, want %d", got, tt.wantAttempts)
				}
			})
		})
	}
}

// The published delay is the window's percentile at each recomputation,
// which happens every adaptiveRecomputeEvery samples; between them it holds.
func TestLatencyWindowPublishesThePercentile(t *testing.T) {
	const size = 100
	w := newLatencyWindow(0.9, size, time.Hour)
	exact := func(samples []time.Duration) time.Duration {
		window := slices.Clone(samples[max(0, len(samples)-size):])
		slices.Sort(window)
		exact := window[min(int(float64(len(window))*0.9), len(window)-1)]
		return exact
	}
	var samples []time.Duration
	for n := 1; n <= 1000; n++ {
		d := time.Duration((n*7919)%997) * time.Microsecond // a scrambled sequence
		samples = append(samples, d)
		before := w.delay()
		w.record(d)
		switch {
		case n < adaptiveMinSamples:
			delay := w.delay()
			if delay != time.Hour {
				t.Fatalf("after %d samples the delay is %v, want the initial delay", n, w.delay())
			}
		case n <= adaptiveRecomputeEvery || n%adaptiveRecomputeEvery == 0:
			got, want := w.delay(), exact(samples)
			if got != want {
				t.Fatalf("after %d samples the delay is %v, want %v", n, got, want)
			}
		default:
			delay := w.delay()
			if delay != before {
				t.Fatalf("the delay changed between recomputations, at sample %d", n)
			}
		}
	}
}

// Concurrent recording keeps every published delay one of the recorded
// latencies, and never blocks a reader.
func TestLatencyWindowConcurrentRecording(t *testing.T) {
	w := newLatencyWindow(0.95, adaptiveWindow, adaptiveInitialDelay)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 2000 {
				w.record(time.Duration(1+(g*2000+i)%50) * time.Millisecond)
				d := w.delay()
				if d != adaptiveInitialDelay && (d < time.Millisecond || d > 50*time.Millisecond || d%time.Millisecond != 0) {
					t.Errorf("published %v, not a recorded latency", d)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestHedgingWinnerBodyOutlivesRoundTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 200, Body: httpxtest.NewCtxBody(r.Context(), "payload"), Request: r}
			return response, nil
		})
		ht := httpxtest.Must(NewHedging(base, time.Hour)) // no hedge is ever launched

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
		resp, err := ht.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != "payload" {
			t.Fatalf("winner body unreadable after RoundTrip returned: %q, %v", body, err)
		}
		_ = resp.Body.Close()
	})
}

func TestHedgingClosesLosingResponses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu     sync.Mutex
			bodies []*httpxtest.CtxBody
		)
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			time.Sleep(10 * time.Millisecond) // both attempts are in flight together
			b := httpxtest.NewCtxBody(context.Background(), "payload")
			mu.Lock()
			bodies = append(bodies, b)
			mu.Unlock()
			response := &http.Response{StatusCode: 200, Body: b, Request: r}
			return response, nil
		})
		ht := httpxtest.Must(NewHedging(base, time.Millisecond))

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
		resp, err := ht.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		time.Sleep(20 * time.Millisecond) // the losing attempt returns
		synctest.Wait()                   // and is cleaned up

		mu.Lock()
		defer mu.Unlock()
		if len(bodies) != 2 {
			t.Fatalf("expected 2 attempts, got %d", len(bodies))
		}
		for i, b := range bodies {
			select {
			case <-b.Closed:
			default:
				t.Errorf("attempt %d body left open", i)
			}
		}
	})
}

func TestHedgingCancelsAttemptsWithTheCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cancelled atomic.Int32
		base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			cancelled.Add(1)
			err := r.Context().Err()
			return nil, err
		})
		ht := httpxtest.Must(NewHedging(base, time.Millisecond))

		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
		go func() {
			time.Sleep(5 * time.Millisecond) // after the hedge launched
			cancel()
		}()
		resp, err := ht.RoundTrip(req)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
		synctest.Wait()
		n := cancelled.Load()
		if n != 2 {
			t.Fatalf("expected both attempts cancelled, got %d", cancelled.Load())
		}
	})
}

func TestQueryHedgesOnlyByOptIn(t *testing.T) {
	for _, optIn := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			up := httpxtest.NewHedgedUpstream(func(int) time.Duration { return time.Second })
			var opts []HedgingOption
			want := 1
			if optIn {
				opts = append(opts, WithHedgeIf(func(req *http.Request) bool {
					ok := req.Method == semantics.MethodQuery
					return ok
				}))
				want = 2
			}
			transport := httpxtest.Must(NewHedging(up, time.Millisecond, opts...))
			req := httpxtest.Must(http.NewRequestWithContext(t.Context(), semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader("{}")))
			resp, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			launches := up.Launches()
			if len(launches) != want {
				t.Fatalf("opt-in %t: %d launches, want %d", optIn, len(launches), want)
			}
		})
	}
}
