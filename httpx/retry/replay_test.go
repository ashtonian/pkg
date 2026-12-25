//go:build unit

package retry

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

func TestQueryReplayLimits(t *testing.T) {
	for _, tt := range []struct {
		name     string
		method   string
		body     string
		length   int64
		attempts int
	}{
		{"over limit", semantics.MethodQuery, "123", 0, 1},
		{"at limit", semantics.MethodQuery, "12", 0, 2},
		{"known length", semantics.MethodQuery, "12", 2, 2},
		{"short", semantics.MethodQuery, "1", 2, 1},
		{"excess", semantics.MethodQuery, "12", 1, 1},
		{"lowercase", "query", "12", 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := &httpxtest.ScriptedUpstream{Statuses: []int{503}}
				retrying := httpxtest.Must(New(up,
					WithBackoff(time.Millisecond, 10*time.Millisecond, 2), WithMaxReplayBytes(2), WithMaxAttempts(2)))
				req := httpxtest.Must(http.NewRequestWithContext(t.Context(), tt.method, httpxtest.ItemsURL, httpxtest.OpaqueBody(tt.body)))
				req.ContentLength = tt.length
				resp, err := retrying.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				n := up.Attempts()
				if n != tt.attempts {
					t.Fatalf("got %d attempts, want %d", n, tt.attempts)
				}
			})
		})
	}
}

func fastRetry(up http.RoundTripper, opts ...Option) *Transport {
	retry := httpxtest.Must(New(up, append([]Option{
		WithMaxAttempts(3),
		WithBackoff(time.Millisecond, 10*time.Millisecond, 2),
	}, opts...)...))
	return retry
}

func TestRetryReplaysOnlySafeRequests(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		key      string
		declared bool
		opts     []Option
		attempts int
	}{
		{"POST is sent once", http.MethodPost, "", false, nil, 1},
		{"PATCH is sent once", http.MethodPatch, "", false, nil, 1},
		{"POST with Idempotency-Key is retried", http.MethodPost, "k-1", false, nil, 3},
		{"POST retried when explicitly allowed", http.MethodPost, "", false, []Option{WithNonIdempotent()}, 3},
		{"POST declared replay-safe is retried", http.MethodPost, "", true, nil, 3},
		{"PATCH declared replay-safe is retried", http.MethodPatch, "", true, nil, 3},
		{"GET is retried", http.MethodGet, "", false, nil, 3},
		{"PUT is retried", http.MethodPut, "", false, nil, 3},
		{"DELETE is retried", http.MethodDelete, "", false, nil, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
			rt := fastRetry(up, tt.opts...)
			ctx := t.Context()
			if tt.declared {
				ctx = WithReplaySafe(ctx)
			}
			req, _ := http.NewRequestWithContext(ctx, tt.method, "https://api.example.com/things", strings.NewReader("payload"))
			if tt.key != "" {
				req.Header.Set(IdempotencyKeyHeader, tt.key)
			}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			got := up.Attempts()
			if got != tt.attempts {
				t.Fatalf("attempts = %d, want %d", got, tt.attempts)
			}
			for i, b := range up.Bodies {
				if b != "payload" {
					t.Errorf("attempt %d body = %q", i+1, b)
				}
			}
		})
	}
}

// A token refresh is a request of its own: one a replay-safe request
// starts does not inherit the declaration, so a refresh sent as a POST
// through a retrying client is sent once.
func TestTokenRefreshDoesNotInheritReplaySafe(t *testing.T) {
	refreshUpstream := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
	refreshClient := &http.Client{Transport: fastRetry(refreshUpstream)}
	refresh := func(ctx context.Context) (string, time.Time, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://auth.example.com/token", strings.NewReader("grant"))
		if err != nil {
			return "", time.Time{}, err
		}
		resp, err := refreshClient.Do(req)
		if err != nil {
			return "", time.Time{}, err
		}
		_ = resp.Body.Close()
		return "fresh", time.Time{}, nil
	}
	source := httpxtest.Must(auth.NewTokenSource("", time.Time{}, refresh))
	ctx := WithReplaySafe(t.Context())
	token, _, err := source.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if token != "fresh" {
		t.Fatalf("token = %q, want the refreshed one", token)
	}
	got := refreshUpstream.Attempts()
	if got != 1 {
		t.Fatalf("refresh attempts = %d, want 1: the refresh inherited the request's declaration", got)
	}
}

func TestRetryBuffersBodiesWithoutGetBody(t *testing.T) {
	up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
	rt := fastRetry(up, WithMaxReplayBytes(16))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://api.example.com/x", httpxtest.OpaqueBody("small body"))
	if req.GetBody != nil {
		t.Fatal("test needs a request without GetBody")
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	attempts := up.Attempts()
	if attempts != 2 || up.Bodies[0] != "small body" || up.Bodies[1] != "small body" {
		t.Fatalf("bodies = %q", up.Bodies)
	}
}

func TestRetrySendsOversizedUnreplayableBodyOnce(t *testing.T) {
	up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
	rt := fastRetry(up, WithMaxReplayBytes(4))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://api.example.com/x", httpxtest.OpaqueBody("larger than four bytes"))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	attempts := up.Attempts()
	if attempts != 1 || up.Bodies[0] != "larger than four bytes" {
		t.Fatalf("an unreplayable body must be sent once and whole, got %q", up.Bodies)
	}
}

func TestRetryDoesNotModifyTheCallersRequest(t *testing.T) {
	up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
	rt := fastRetry(up)

	body := strings.NewReader("payload")
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://api.example.com/x", body)
	origBody := req.Body
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if req.Body != origBody {
		t.Error("the caller's request body was replaced")
	}
}

func TestRetryHonoursRetryAfterLimits(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter string
		deadline   time.Duration
	}{
		{"longer than max wait", "60", 0},
		{"too large for a duration", "9223372037", 0},
		{"outlasts the request deadline", "1", 50 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				up := &httpxtest.ScriptedUpstream{
					Statuses: []int{http.StatusServiceUnavailable},
					Header:   http.Header{"Retry-After": {tt.retryAfter}},
				}
				rt := httpxtest.Must(New(up, WithMaxAttempts(3), WithBackoff(time.Millisecond, 2*time.Second, 2)))

				ctx := context.Background()
				if tt.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.deadline)
					defer cancel()
				}
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
				start := time.Now()
				resp, err := rt.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				unexpected := resp.StatusCode != http.StatusServiceUnavailable || up.Attempts() != 1
				if unexpected {
					t.Fatalf("want the 503 back after one attempt, got %d after %d", resp.StatusCode, up.Attempts())
				}
				elapsed := time.Since(start)
				if elapsed != 0 {
					t.Fatalf("returned after %s; it should not wait", elapsed)
				}
			})
		})
	}
}

// The replay limit is a byte count compared without arithmetic that could
// wrap: the largest limit still records and replays.
func TestRetryRecordsUnderTheLargestLimit(t *testing.T) {
	up := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
	rt := fastRetry(up, WithMaxReplayBytes(math.MaxInt64))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://api.example.com/x", httpxtest.OpaqueBody("payload"))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(up.Bodies) != 2 || up.Bodies[0] != "payload" || up.Bodies[1] != "payload" {
		t.Fatalf("bodies = %q", up.Bodies)
	}
}

// resendUpstream answers 503 a second after each send and records the
// resend count the send carried.
type resendUpstream struct {
	mu     sync.Mutex
	counts []int
}

func (u *resendUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	count := ResendCount(r.Context())
	u.mu.Lock()
	u.counts = append(u.counts, count)
	u.mu.Unlock()
	select {
	case <-time.After(time.Second):
	case <-r.Context().Done():
		err := r.Context().Err()
		return nil, err
	}
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody, Request: r}
	return resp, nil
}

func (u *resendUpstream) seen() []int {
	u.mu.Lock()
	defer u.mu.Unlock()
	seen := slices.Clone(u.counts)
	return seen
}

func TestResendCountNumbersEverySendOfARequest(t *testing.T) {
	retryOf := func(base http.RoundTripper) http.RoundTripper {
		retry := httpxtest.Must(New(base, WithMaxAttempts(2), WithBackoff(500*time.Millisecond, 500*time.Millisecond, 2)))
		return retry
	}
	hedgingOf := func(base http.RoundTripper) http.RoundTripper {
		hedging := httpxtest.Must(NewHedging(base, 100*time.Millisecond))
		return hedging
	}
	tests := []struct {
		name  string
		build func(base http.RoundTripper) http.RoundTripper
		sends int
	}{
		{"no layer that resends", func(base http.RoundTripper) http.RoundTripper { return base }, 1},
		{"retry", retryOf, 2},
		{"hedging", hedgingOf, 2},
		{"hedging over retry", func(base http.RoundTripper) http.RoundTripper {
			retry := retryOf(base)
			hedging := hedgingOf(retry)
			return hedging
		}, 4},
		{"retry over hedging", func(base http.RoundTripper) http.RoundTripper {
			hedging := hedgingOf(base)
			retry := retryOf(hedging)
			return retry
		}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &resendUpstream{}
				rt := tt.build(upstream)
				req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://a.example.com/x", nil))
				before := ResendCount(req.Context())
				if before != 0 {
					t.Fatalf("a context no layer has seen has resend count %d", before)
				}

				resp, err := rt.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				httpxtest.Must(0, resp.Body.Close())
				synctest.Wait()

				// Two branches can send in either order, so the numbers are
				// compared as a set: each send has its own, with none skipped.
				got := upstream.seen()
				slices.Sort(got)
				want := make([]int, tt.sends)
				for i := range want {
					want[i] = i
				}
				if !slices.Equal(got, want) {
					t.Errorf("resend counts = %v, want %v", got, want)
				}
				after := ResendCount(req.Context())
				if after != 0 {
					t.Errorf("the caller's context was given resend count %d", after)
				}
			})
		})
	}
}
