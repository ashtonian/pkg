//go:build unit

package prometheus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func newHookOn(t *testing.T, reg *prom.Registry, opts ...Option) *Hook {
	t.Helper()
	hook, err := New(reg, "billing", opts...)
	if err != nil {
		t.Fatal(err)
	}
	return hook
}

func mustOrigin(t *testing.T, rawURL string) origin.Origin {
	t.Helper()
	o, err := origin.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestNewExportsZerosBeforeAnyEvent(t *testing.T) {
	reg := prom.NewRegistry()
	newHookOn(t, reg)

	got := series(t, reg)
	want := map[string]float64{
		`httpx_requests_in_flight{client="billing"}`:                         0,
		`httpx_cache_requests_total{client="billing",result="fresh"}`:        0,
		`httpx_cache_requests_total{client="billing",result="stale"}`:        0,
		`httpx_cache_requests_total{client="billing",result="miss"}`:         0,
		`httpx_circuit_breakers_tripped{client="billing",state="open"}`:      0,
		`httpx_circuit_breakers_tripped{client="billing",state="half-open"}`: 0,
		`httpx_limiter_blocked_total{client="billing"}`:                      0,
		`httpx_rate_limited_total{client="billing"}`:                         0,
		`httpx_rate_wait_seconds{client="billing"}`:                          0,
		`httpx_hedges_total{client="billing"}`:                               0,
		`httpx_hedges_won_total{client="billing"}`:                           0,
		`httpx_budget_exhausted_total{client="billing",kind="retry"}`:        0,
		`httpx_budget_exhausted_total{client="billing",kind="hedge"}`:        0,

		`httpx_circuit_transitions_total{client="billing",from="closed",to="open"}`:      0,
		`httpx_circuit_transitions_total{client="billing",from="open",to="half-open"}`:   0,
		`httpx_circuit_transitions_total{client="billing",from="half-open",to="open"}`:   0,
		`httpx_circuit_transitions_total{client="billing",from="half-open",to="closed"}`: 0,
		`httpx_circuit_transitions_total{client="billing",from="open",to="closed"}`:      0,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("scraped %v, want %v", got, want)
	}
}

func TestEventsReachTheirSeries(t *testing.T) {
	o := mustOrigin(t, "https://api.example.com")
	tests := []struct {
		name string
		fire func(t *testing.T, hook *Hook)
		want map[string]float64
	}{
		{
			name: "a request in flight",
			fire: func(t *testing.T, hook *Hook) {
				hook.OnRequest(newRequest(t, http.MethodGet, "https://api.example.com/invoices"))
			},
			want: map[string]float64{`httpx_requests_in_flight{client="billing"}`: 1},
		},
		{
			name: "a response",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				hook.OnRequest(req)
				hook.OnResponse(req, &http.Response{StatusCode: http.StatusNoContent}, 20*time.Millisecond, nil)
			},
			want: map[string]float64{
				`httpx_requests_in_flight{client="billing"}`:                                       0,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="2xx"}`: 1,
			},
		},
		{
			name: "an error",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodPost, "https://api.example.com/invoices")
				hook.OnRequest(req)
				err := fmt.Errorf("sending: %w", breaker.ErrOpen)
				hook.OnResponse(req, nil, time.Millisecond, err)
			},
			want: map[string]float64{
				`httpx_requests_in_flight{client="billing"}`:                                          0,
				`httpx_request_duration_seconds{client="billing",method="POST",status_class="error"}`: 1,
				`httpx_request_errors_total{client="billing",method="POST",reason="circuit_open"}`:    1,
			},
		},
		{
			name: "a method outside the standard ones",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, "PROPFIND", "https://api.example.com/invoices")
				hook.OnResponse(req, &http.Response{StatusCode: http.StatusMultiStatus}, time.Millisecond, nil)
				hook.OnRetry(req, 1, retry.CauseNetwork, errors.New("reset"))
			},
			want: map[string]float64{
				`httpx_request_duration_seconds{client="billing",method="other",status_class="2xx"}`: 1,
				`httpx_retries_total{cause="network",client="billing",method="other"}`:               1,
			},
		},
		{
			name: "an empty method and the QUERY method",
			fire: func(t *testing.T, hook *Hook) {
				empty := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				empty.Method = ""
				hook.OnResponse(empty, &http.Response{StatusCode: http.StatusNotFound}, time.Millisecond, nil)
				query := newRequest(t, httpx.MethodQuery, "https://api.example.com/invoices")
				hook.OnResponse(query, &http.Response{StatusCode: http.StatusBadGateway}, time.Millisecond, nil)
			},
			want: map[string]float64{
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="4xx"}`:   1,
				`httpx_request_duration_seconds{client="billing",method="QUERY",status_class="5xx"}`: 1,
			},
		},
		{
			name: "status codes at the edges of the classes",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				for _, code := range []int{100, 304, 599, 600, 99, 0} {
					hook.OnResponse(req, &http.Response{StatusCode: code}, time.Millisecond, nil)
				}
				hook.OnResponse(req, nil, time.Millisecond, nil)
			},
			want: map[string]float64{
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="1xx"}`:   1,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="3xx"}`:   1,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="5xx"}`:   1,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="other"}`: 3,
				`httpx_request_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
			},
		},
		{
			name: "retries by cause",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodPut, "https://api.example.com/invoices/7")
				hook.OnRetry(req, 1, retry.CauseStatus, nil)
				hook.OnRetry(req, 2, retry.CauseTimeout, context.DeadlineExceeded)
				hook.OnRetry(req, 3, retry.CauseUnknown, nil)
				hook.OnRetry(req, 4, retry.Cause("https://api.example.com/invoices/7"), nil)
			},
			want: map[string]float64{
				`httpx_retries_total{cause="status",client="billing",method="PUT"}`:  1,
				`httpx_retries_total{cause="timeout",client="billing",method="PUT"}`: 1,
				`httpx_retries_total{cause="unknown",client="billing",method="PUT"}`: 2,
			},
		},
		{
			name: "attempts by how each ended",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				hook.OnAttempt(req, 1, nil, time.Millisecond, errors.New("reset"))
				hook.OnAttempt(req, 2, &http.Response{StatusCode: http.StatusServiceUnavailable}, time.Millisecond, nil)
				hook.OnAttempt(req, 3, &http.Response{StatusCode: http.StatusOK}, time.Millisecond, nil)
			},
			want: map[string]float64{
				`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="error"}`: 1,
				`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="5xx"}`:   1,
				`httpx_attempt_duration_seconds{client="billing",method="GET",status_class="2xx"}`:   1,
			},
		},
		{
			name: "cache results",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				hook.OnCacheHit(req, true)
				hook.OnCacheHit(req, true)
				hook.OnCacheHit(req, false)
				hook.OnCacheMiss(req)
			},
			want: map[string]float64{
				`httpx_cache_requests_total{client="billing",result="fresh"}`: 2,
				`httpx_cache_requests_total{client="billing",result="stale"}`: 1,
				`httpx_cache_requests_total{client="billing",result="miss"}`:  1,
			},
		},
		{
			name: "a breaker that opens",
			fire: func(_ *testing.T, hook *Hook) {
				hook.OnCircuitStateChange(o, breaker.StateClosed, breaker.StateOpen)
			},
			want: map[string]float64{
				`httpx_circuit_transitions_total{client="billing",from="closed",to="open"}`: 1,
				`httpx_circuit_breakers_tripped{client="billing",state="open"}`:             1,
				`httpx_circuit_breakers_tripped{client="billing",state="half-open"}`:        0,
			},
		},
		{
			name: "a breaker that probes and closes",
			fire: func(_ *testing.T, hook *Hook) {
				hook.OnCircuitStateChange(o, breaker.StateClosed, breaker.StateOpen)
				hook.OnCircuitStateChange(o, breaker.StateOpen, breaker.StateHalfOpen)
				hook.OnCircuitStateChange(o, breaker.StateHalfOpen, breaker.StateClosed)
			},
			want: map[string]float64{
				`httpx_circuit_transitions_total{client="billing",from="closed",to="open"}`:      1,
				`httpx_circuit_transitions_total{client="billing",from="open",to="half-open"}`:   1,
				`httpx_circuit_transitions_total{client="billing",from="half-open",to="closed"}`: 1,
				`httpx_circuit_breakers_tripped{client="billing",state="open"}`:                  0,
				`httpx_circuit_breakers_tripped{client="billing",state="half-open"}`:             0,
			},
		},
		{
			name: "two origins open and one is reset",
			fire: func(t *testing.T, hook *Hook) {
				other := mustOrigin(t, "https://files.example.com")
				hook.OnCircuitStateChange(o, breaker.StateClosed, breaker.StateOpen)
				hook.OnCircuitStateChange(other, breaker.StateClosed, breaker.StateOpen)
				hook.OnCircuitStateChange(other, breaker.StateOpen, breaker.StateClosed)
			},
			want: map[string]float64{
				`httpx_circuit_transitions_total{client="billing",from="closed",to="open"}`: 2,
				`httpx_circuit_transitions_total{client="billing",from="open",to="closed"}`: 1,
				`httpx_circuit_breakers_tripped{client="billing",state="open"}`:             1,
			},
		},
		{
			name: "limiter, rate limit, hedges and budgets",
			fire: func(t *testing.T, hook *Hook) {
				req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
				hook.OnLimiterBlocked(req)
				hook.OnRateLimited(req)
				hook.OnRateLimited(req)
				hook.OnRateWait(req, 250*time.Millisecond)
				hook.OnRateWait(req, time.Second)
				hook.OnRateWait(req, time.Minute)
				hook.OnHedge(req, 2)
				hook.OnHedge(req, 3)
				hook.OnHedgeWon(req, 3)
				hook.OnRetryBudgetExhausted(req)
				hook.OnHedgeBudgetExhausted(req)
				hook.OnHedgeBudgetExhausted(req)
			},
			want: map[string]float64{
				`httpx_limiter_blocked_total{client="billing"}`:               1,
				`httpx_rate_limited_total{client="billing"}`:                  2,
				`httpx_rate_wait_seconds{client="billing"}`:                   3,
				`httpx_hedges_total{client="billing"}`:                        2,
				`httpx_hedges_won_total{client="billing"}`:                    1,
				`httpx_budget_exhausted_total{client="billing",kind="retry"}`: 1,
				`httpx_budget_exhausted_total{client="billing",kind="hedge"}`: 2,
			},
		},
		{
			name: "events without a request",
			fire: func(_ *testing.T, hook *Hook) {
				hook.OnRequest(nil)
				hook.OnResponse(nil, nil, time.Millisecond, errors.New("no request"))
				hook.OnRetry(nil, 1, retry.CauseNetwork, nil)
			},
			want: map[string]float64{
				`httpx_requests_in_flight{client="billing"}`:                                           0,
				`httpx_request_duration_seconds{client="billing",method="other",status_class="error"}`: 1,
				`httpx_request_errors_total{client="billing",method="other",reason="other"}`:           1,
				`httpx_retries_total{cause="network",client="billing",method="other"}`:                 1,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := prom.NewRegistry()
			hook := newHookOn(t, reg)
			tt.fire(t, hook)
			requireSeries(t, reg, tt.want)
		})
	}
}

// pastDeadline is a context whose deadline has passed and which has not
// reported it yet.
type pastDeadline struct{ context.Context }

func (pastDeadline) Deadline() (time.Time, bool) {
	deadline := time.Unix(0, 0)
	return deadline, true
}

func TestErrorReasons(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, release := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer release()
	pending := pastDeadline{Context: t.Context()}
	later, stop := context.WithTimeout(t.Context(), time.Hour)
	defer stop()
	stopped := errors.New("net/http: request canceled")

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{name: "transport stopped after the caller cancelled", ctx: cancelled, err: stopped, want: "canceled"},
		{name: "transport stopped after the deadline", ctx: expired, err: stopped, want: "deadline_exceeded"},
		{name: "transport stopped at a deadline the context has not reported", ctx: pending, err: stopped, want: "deadline_exceeded"},
		{name: "transport failed before the deadline", ctx: later, err: stopped, want: "other"},
		{name: "refusal with the deadline passed", ctx: expired, err: breaker.ErrOpen, want: "circuit_open"},
		{name: "open breaker", err: breaker.ErrOpen, want: "circuit_open"},
		{name: "rate limit", err: fmt.Errorf("origin: %w", limit.ErrRateLimited), want: "rate_limited"},
		{name: "limiter wait", err: limit.ErrAcquireTimeout, want: "limiter_timeout"},
		{name: "attempt timeout over a deadline", err: errors.Join(retry.ErrAttemptTimeout, context.DeadlineExceeded), want: "attempt_timeout"},
		{name: "egress policy", err: transport.ErrDestinationRefused, want: "destination_refused"},
		{name: "token refresh", err: fmt.Errorf("%w: %w", auth.ErrRefresh, context.DeadlineExceeded), want: "auth_refresh"},
		{name: "caller cancelled", err: fmt.Errorf("round trip: %w", context.Canceled), want: "canceled"},
		{name: "caller deadline", err: context.DeadlineExceeded, want: "deadline_exceeded"},
		{name: "network timeout", err: &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, want: "timeout"},
		{name: "network failure", err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, want: "other"},
		{name: "anything else", err: errors.New("tls: bad certificate"), want: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := prom.NewRegistry()
			hook := newHookOn(t, reg)
			req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
			if tt.ctx != nil {
				req = req.WithContext(tt.ctx)
			}
			hook.OnResponse(req, nil, time.Millisecond, tt.err)
			key := fmt.Sprintf(`httpx_request_errors_total{client="billing",method="GET",reason=%q}`, tt.want)
			requireSeries(t, reg, map[string]float64{key: 1})
		})
	}
}

func TestOriginLabel(t *testing.T) {
	known := mustOrigin(t, "https://api.example.com")
	label := func(o origin.Origin) string {
		switch {
		case o == known:
			return "billing-api"
		case o.IsZero():
			return "none"
		default:
			return "other"
		}
	}

	t.Run("every metric carries the mapped origin and nothing else of the URL", func(t *testing.T) {
		reg := prom.NewRegistry()
		hook := newHookOn(t, reg, WithOriginLabel(label))
		req := newRequest(t, http.MethodGet, "https://api.example.com/invoices/42?token=secret")
		stray := newRequest(t, http.MethodGet, "https://203.0.113.9:8443/probe")
		hook.OnRequest(req)
		hook.OnResponse(req, &http.Response{StatusCode: http.StatusOK}, time.Millisecond, nil)
		hook.OnRequest(stray)
		hook.OnResponse(stray, nil, time.Millisecond, transport.ErrDestinationRefused)
		hook.OnAttempt(req, 1, &http.Response{StatusCode: http.StatusOK}, time.Millisecond, nil)
		hook.OnRetry(req, 1, retry.CauseStatus, nil)
		hook.OnCacheMiss(req)
		hook.OnCircuitStateChange(known, breaker.StateClosed, breaker.StateOpen)
		hook.OnLimiterBlocked(req)
		hook.OnRateLimited(stray)
		hook.OnRateWait(req, time.Second)
		hook.OnHedge(req, 2)
		hook.OnHedgeWon(req, 2)
		hook.OnRetryBudgetExhausted(req)
		hook.OnHedgeBudgetExhausted(nil)

		got := series(t, reg)
		want := map[string]float64{
			`httpx_requests_in_flight{client="billing",origin="billing-api"}`:                                       0,
			`httpx_request_duration_seconds{client="billing",method="GET",origin="billing-api",status_class="2xx"}`: 1,
			`httpx_request_duration_seconds{client="billing",method="GET",origin="other",status_class="error"}`:     1,
			`httpx_request_errors_total{client="billing",method="GET",origin="other",reason="destination_refused"}`: 1,
			`httpx_attempt_duration_seconds{client="billing",method="GET",origin="billing-api",status_class="2xx"}`: 1,
			`httpx_retries_total{cause="status",client="billing",method="GET",origin="billing-api"}`:                1,
			`httpx_cache_requests_total{client="billing",origin="billing-api",result="miss"}`:                       1,
			`httpx_circuit_transitions_total{client="billing",from="closed",origin="billing-api",to="open"}`:        1,
			`httpx_circuit_breakers_tripped{client="billing",origin="billing-api",state="open"}`:                    1,
			`httpx_limiter_blocked_total{client="billing",origin="billing-api"}`:                                    1,
			`httpx_rate_limited_total{client="billing",origin="other"}`:                                             1,
			`httpx_rate_wait_seconds{client="billing",origin="billing-api"}`:                                        1,
			`httpx_hedges_total{client="billing",origin="billing-api"}`:                                             1,
			`httpx_hedges_won_total{client="billing",origin="billing-api"}`:                                         1,
			`httpx_budget_exhausted_total{client="billing",kind="retry",origin="billing-api"}`:                      1,
			`httpx_budget_exhausted_total{client="billing",kind="hedge",origin="none"}`:                             1,
			`httpx_requests_in_flight{client="billing",origin="other"}`:                                             0,
		}
		if !maps.Equal(got, want) {
			t.Fatalf("scraped %v, want %v", got, want)
		}
	})

	t.Run("a label that is not UTF-8 is repaired", func(t *testing.T) {
		reg := prom.NewRegistry()
		raw := func(origin.Origin) string { return "host\xff" }
		hook := newHookOn(t, reg, WithOriginLabel(raw))
		hook.OnRateLimited(newRequest(t, http.MethodGet, "https://api.example.com/"))
		requireSeries(t, reg, map[string]float64{
			"httpx_rate_limited_total{client=\"billing\",origin=\"host\uFFFD\"}": 1,
		})
	})
}

// The hook asks for the label of an authority once, and of one it does not
// keep on every event.
func TestOriginLabelIsKeptPerAuthority(t *testing.T) {
	long := "https://" + strings.Repeat("a", maxRememberedAuthorityLen) + ".example.com/"
	tests := []struct {
		name    string
		targets []string // one event each
		calls   int64
		want    map[string]float64
	}{
		{
			"one authority", []string{"https://api.example.com/a", "https://api.example.com/b?x=1", "https://api.example.com/"}, 1,
			map[string]float64{`httpx_rate_limited_total{client="billing",origin="https://api.example.com:443"}`: 3},
		},
		{
			"spellings of one origin", []string{"https://api.example.com/", "HTTPS://API.example.com:443/", "https://api.example.com/"}, 2,
			map[string]float64{`httpx_rate_limited_total{client="billing",origin="https://api.example.com:443"}`: 3},
		},
		{
			"a scheme of its own", []string{"http://api.example.com/", "https://api.example.com/", "http://api.example.com/"}, 2,
			map[string]float64{
				`httpx_rate_limited_total{client="billing",origin="http://api.example.com:80"}`:   2,
				`httpx_rate_limited_total{client="billing",origin="https://api.example.com:443"}`: 1,
			},
		},
		{
			"no origin", []string{"ftp://files.example.com/", "ftp://files.example.com/"}, 1,
			map[string]float64{`httpx_rate_limited_total{client="billing",origin=""}`: 2},
		},
		{
			"longer than it keeps", []string{long, long}, 2,
			map[string]float64{`httpx_rate_limited_total{client="billing",origin="` + strings.TrimSuffix(long, "/") + `:443"}`: 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := prom.NewRegistry()
			var calls atomic.Int64
			label := func(o origin.Origin) string {
				calls.Add(1)
				text := o.String()
				return text
			}
			hook := newHookOn(t, reg, WithOriginLabel(label))
			for _, target := range tt.targets {
				hook.OnRateLimited(newRequest(t, http.MethodGet, target))
			}
			requireSeries(t, reg, tt.want)
			got := calls.Load()
			if got != tt.calls {
				t.Errorf("asked for a label %d times, want %d", got, tt.calls)
			}
		})
	}

	t.Run("a request without a URL", func(t *testing.T) {
		reg := prom.NewRegistry()
		zero := func(o origin.Origin) string {
			if o.IsZero() {
				return "none"
			}
			return "some"
		}
		hook := newHookOn(t, reg, WithOriginLabel(zero))
		hook.OnRateLimited(nil)
		hook.OnRateLimited(&http.Request{})
		requireSeries(t, reg, map[string]float64{`httpx_rate_limited_total{client="billing",origin="none"}`: 2})
	})
}

// A client that calls more hosts than the hook keeps still has each event
// under its own label.
func TestOriginLabelKeepsABoundedNumberOfAuthorities(t *testing.T) {
	reg := prom.NewRegistry()
	label := func(o origin.Origin) string {
		text := o.String()
		return text
	}
	hook := newHookOn(t, reg, WithOriginLabel(label))
	const hosts = maxRememberedAuthorities + 40
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range hosts {
				target := fmt.Sprintf("https://h%d.example.com/", i)
				hook.OnRateLimited(newRequest(t, http.MethodGet, target))
			}
		})
	}
	wg.Wait()

	want := map[string]float64{}
	for i := range hosts {
		want[fmt.Sprintf(`httpx_rate_limited_total{client="billing",origin="https://h%d.example.com:443"}`, i)] = 4
	}
	requireSeries(t, reg, want)
	kept := len(*hook.originLabels.known.Load())
	if kept != maxRememberedAuthorities {
		t.Errorf("keeps %d authorities, want %d", kept, maxRememberedAuthorities)
	}
}

// An event of an authority the hook knows is counted without an allocation.
func TestOriginLabelOfAKnownAuthorityDoesNotAllocate(t *testing.T) {
	label := func(o origin.Origin) string {
		text := o.String()
		return text
	}
	hook := newHookOn(t, prom.NewRegistry(), WithOriginLabel(label))
	req := newRequest(t, http.MethodGet, "https://api.example.com/invoices/42")
	hook.OnRequest(req)
	allocs := testing.AllocsPerRun(100, func() {
		hook.OnRequest(req)
		hook.OnCacheHit(req, true)
		hook.OnResponse(req, nil, time.Millisecond, nil)
	})
	if allocs != 0 {
		t.Errorf("%v allocations for an authority it knows, want none", allocs)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name   string
		reg    prom.Registerer
		client string
		opts   []Option
		detail string
	}{
		{name: "no registerer", reg: nil, client: "billing", detail: "Registerer"},
		{name: "no client name", reg: prom.NewRegistry(), client: "", detail: "client name"},
		{name: "nil origin function", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithOriginLabel(nil)}, detail: "WithOriginLabel"},
		{name: "no buckets", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithDurationBuckets()}, detail: "WithDurationBuckets"},
		{name: "buckets out of order", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithDurationBuckets(0.1, 0.05)}, detail: "WithDurationBuckets"},
		{name: "repeated bucket", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithDurationBuckets(0.1, 0.1)}, detail: "WithDurationBuckets"},
		{name: "no rate wait buckets", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithRateWaitBuckets()}, detail: "WithRateWaitBuckets"},
		{name: "rate wait buckets out of order", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithRateWaitBuckets(1, 0.5)}, detail: "WithRateWaitBuckets"},
		{name: "bucket that is not a number", reg: prom.NewRegistry(), client: "billing", opts: []Option{WithDurationBuckets(0.1, math.NaN())}, detail: "WithDurationBuckets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hook, err := New(tt.reg, tt.client, tt.opts...)
			if !errors.Is(err, httpx.ErrInvalidConfig) {
				t.Fatalf("New error = %v, want httpx.ErrInvalidConfig", err)
			}
			if hook != nil {
				t.Fatal("New returned a hook with its error")
			}
			message := err.Error()
			if !strings.Contains(message, tt.detail) {
				t.Fatalf("New error %q does not name %s", message, tt.detail)
			}
			reg, ok := tt.reg.(*prom.Registry)
			if !ok {
				return
			}
			got := series(t, reg)
			if len(got) != 0 {
				t.Fatalf("a rejected hook left %v on the registry", got)
			}
		})
	}
}

func TestDurationBuckets(t *testing.T) {
	reg := prom.NewRegistry()
	bounds := []float64{0.25, 1}
	hook := newHookOn(t, reg, WithDurationBuckets(bounds...))
	bounds[0] = 99
	req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
	hook.OnResponse(req, &http.Response{StatusCode: http.StatusOK}, 500*time.Millisecond, nil)

	gotBounds, gotCounts, _ := histogramBuckets(t, reg, "httpx_request_duration_seconds")
	wantBounds := []float64{0.25, 1}
	wantCounts := []uint64{0, 1}
	if !slices.Equal(gotBounds, wantBounds) || !slices.Equal(gotCounts, wantCounts) {
		t.Fatalf("buckets %v with counts %v, want %v with %v", gotBounds, gotCounts, wantBounds, wantCounts)
	}
}

// The rate wait histogram counts each wait in its bucket and sums the time
// waited, under the bounds it is given or its own default.
func TestRateWaitBuckets(t *testing.T) {
	req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
	tests := []struct {
		name       string
		opts       []Option
		wantBounds []float64
		wantCounts []uint64
	}{
		{
			name:       "the default bounds reach 60 s",
			wantBounds: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
			wantCounts: []uint64{0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 2, 2},
		},
		{
			name:       "the bounds an option sets",
			opts:       []Option{WithRateWaitBuckets(0.5, 20)},
			wantBounds: []float64{0.5, 20},
			wantCounts: []uint64{1, 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := prom.NewRegistry()
			hook := newHookOn(t, reg, tt.opts...)
			hook.OnRateWait(req, 250*time.Millisecond)
			hook.OnRateWait(req, 20*time.Second)

			gotBounds, gotCounts, gotSum := histogramBuckets(t, reg, "httpx_rate_wait_seconds")
			if !slices.Equal(gotBounds, tt.wantBounds) || !slices.Equal(gotCounts, tt.wantCounts) {
				t.Fatalf("buckets %v with counts %v, want %v with %v", gotBounds, gotCounts, tt.wantBounds, tt.wantCounts)
			}
			if gotSum != 20.25 {
				t.Fatalf("time waited = %v s, want 20.25", gotSum)
			}
		})
	}
}

func TestHooksOnOneRegistry(t *testing.T) {
	reg := prom.NewRegistry()
	billing, err := New(reg, "billing")
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(reg, "search")
	if err != nil {
		t.Fatalf("a second client name was refused: %v", err)
	}

	_, err = New(reg, "billing")
	_, already := errors.AsType[prom.AlreadyRegisteredError](err)
	if !already {
		t.Fatalf("a repeated client name returned %v, want AlreadyRegisteredError", err)
	}
	message := err.Error()
	if !strings.Contains(message, `"billing"`) {
		t.Fatalf("error %q does not name the client", message)
	}

	label := func(origin.Origin) string { return "other" }
	_, err = New(reg, "files", WithOriginLabel(label))
	if err == nil {
		t.Fatal("a hook with an origin label joined a registry whose hooks have none")
	}

	if !reg.Unregister(billing) {
		t.Fatal("the registry did not unregister the hook")
	}
	_, err = New(reg, "billing")
	if err != nil {
		t.Fatalf("the client name was refused after its hook was unregistered: %v", err)
	}
}

func TestMetricNamesFollowPrometheusConventions(t *testing.T) {
	reg := prom.NewRegistry()
	hook := newHookOn(t, reg)
	req := newRequest(t, http.MethodGet, "https://api.example.com/invoices")
	hook.OnRequest(req)
	hook.OnResponse(req, nil, time.Millisecond, limit.ErrRateLimited)
	hook.OnAttempt(req, 1, nil, time.Millisecond, limit.ErrRateLimited)
	hook.OnRetry(req, 1, retry.CauseStatus, nil)
	hook.OnCircuitStateChange(mustOrigin(t, "https://api.example.com"), breaker.StateClosed, breaker.StateOpen)

	problems, err := testutil.GatherAndLint(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Errorf("%s: %s", problem.Metric, problem.Text)
	}
	got := series(t, reg)
	for key := range got {
		if !strings.HasPrefix(key, "httpx_") {
			t.Errorf("series %s lacks the httpx_ prefix", key)
		}
	}
}

type unavailableOrigin struct {
	attempts int
}

func (o *unavailableOrigin) RoundTrip(r *http.Request) (*http.Response, error) {
	o.attempts++
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Request: r}
	return resp, nil
}

func TestRetryCountIncludesCancellationDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := prom.NewRegistry()
		base := &unavailableOrigin{}
		transport, err := retry.New(base, retry.WithHook(newHookOn(t, reg)),
			retry.WithMaxAttempts(2), retry.WithBackoff(time.Second, time.Second, 2))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := newRequest(t, http.MethodGet, "https://example.com").WithContext(ctx)
		done := make(chan error, 1)
		go func() {
			resp, requestErr := transport.RoundTrip(req)
			if resp != nil {
				requestErr = errors.Join(requestErr, resp.Body.Close())
			}
			done <- requestErr
		}()
		synctest.Wait()
		cancel()
		err = <-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled during backoff: %v", err)
		}
		got := series(t, reg)
		retries := got[`httpx_retries_total{cause="status",client="billing",method="GET"}`]
		if retries != 1 || base.attempts != 1 {
			t.Fatalf("scheduled retries = %v, attempts = %d, want one each", retries, base.attempts)
		}
	})
}
