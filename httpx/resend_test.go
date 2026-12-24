//go:build unit

package httpx

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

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
		retry := must(NewRetryTransport(base, WithMaxAttempts(2), WithBackoff(500*time.Millisecond, 500*time.Millisecond, 2)))
		return retry
	}
	hedgingOf := func(base http.RoundTripper) http.RoundTripper {
		hedging := must(NewHedgingTransport(base, 100*time.Millisecond))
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
				req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://a.example.com/x", nil))
				before := ResendCount(req.Context())
				if before != 0 {
					t.Fatalf("a context no layer has seen has resend count %d", before)
				}

				resp, err := rt.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				must(0, resp.Body.Close())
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
