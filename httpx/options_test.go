//go:build unit

package httpx

import (
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

// A client timeout longer than the default is also how long the server may take
// to answer, unless the caller bounds that apart.
func TestWithTimeoutAllowsASlowAnswer(t *testing.T) {
	const minutes = 2 * time.Minute
	header := func(d time.Duration) Option {
		option := WithBaseTransport(transport.WithResponseHeaderTimeout(d))
		return option
	}
	tests := []struct {
		name string
		opts []Option
		want time.Duration // when the client gives up on a server that never answers
	}{
		{"default", nil, 30 * time.Second},
		{"longer", []Option{WithTimeout(minutes)}, minutes},
		{"longer, with a header timeout before it", []Option{header(time.Minute), WithTimeout(minutes)}, time.Minute},
		{"longer, with a header timeout after it", []Option{WithTimeout(minutes), header(time.Minute)}, time.Minute},
		{"none", []Option{WithTimeout(0)}, 30 * time.Second},
	}
	builders := map[string]func(...Option) (*http.Client, error){
		"NewClient": NewClient,
		"NewStandard": func(opts ...Option) (*http.Client, error) {
			// One attempt, so that a server that never answers is not asked again.
			once := WithRetry(retry.WithMaxAttempts(1))
			client, err := NewStandard(append(opts, once)...)
			return client, err
		},
	}
	for builder, build := range builders {
		for _, tt := range tests {
			t.Run(builder+" "+tt.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					want := tt.want
					standard := builder == "NewStandard"
					if standard && want == 30*time.Second {
						want = 9 * time.Second
					}
					var hits atomic.Int64
					opts := append([]Option{WithBaseTransport(pipeServer(t, stallFirst(stallAlways, &hits)))}, tt.opts...)
					client := httpxtest.Must(build(opts...))
					start := time.Now()
					_, _, err := httpxtest.GetBody(t.Context(), client, httpxtest.ExampleURL)
					elapsed := time.Since(start)
					n := hits.Load()
					if err == nil || elapsed != want || n != 1 {
						t.Errorf("err = %v after %v and %d requests, want an error after %v and 1", err, elapsed, n, want)
					}
				})
			})
		}
	}
}

// WithoutRetry drops the retries configured before it, and a retry configured
// after it starts afresh.
func TestWithoutRetry(t *testing.T) {
	tests := []struct {
		name string
		opts []Option
		want int
	}{
		{"standard", nil, 3},
		{"without", []Option{WithRetry(retry.WithMaxAttempts(5)), WithoutRetry()}, 1},
		{"again", []Option{WithRetry(retry.WithMaxAttempts(5)), WithoutRetry(), WithRetry()}, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
				client := httpxtest.Must(NewStandard(append([]Option{WithTransport(upstream)}, tt.opts...)...))
				_, _, err := httpxtest.GetBody(t.Context(), client, httpxtest.ItemsURL)
				if err != nil {
					t.Fatal(err)
				}
				sent := int(upstream.Attempts())
				if sent != tt.want {
					t.Errorf("sent %d requests, want %d", sent, tt.want)
				}
			})
		})
	}
}

// A client that hedges and retries bounds the two together unless the caller
// says otherwise: past the ten a second every client has, one for five requests.
func TestHedgingWithRetryHasABudget(t *testing.T) {
	generous := httpxtest.Must(retry.NewBudget(1000, 1000))
	tests := []struct {
		name    string
		opts    []Option
		bounded bool
	}{
		{"both", []Option{WithRetry(), WithHedging(time.Hour)}, true},
		{"retry alone", []Option{WithRetry()}, false},
		{"both, without a budget", []Option{WithRetry(), WithHedging(time.Hour), WithBudget(nil)}, false},
		{"both, with the caller's", []Option{WithRetry(), WithHedging(time.Hour), WithBudget(generous)}, false},
	}
	const requests = 500
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hook := &metrics.CountingHook{}
				upstream := &httpxtest.ScriptedUpstream{Statuses: []int{http.StatusServiceUnavailable}}
				opts := []Option{WithTransport(upstream), WithMetrics(hook)}
				client := httpxtest.Must(NewClient(append(opts, tt.opts...)...))
				// At once, so that all of them fall in one window.
				answered := make([]<-chan error, requests)
				for i := range answered {
					answered[i] = httpxtest.SendAsync(t.Context(), client.Transport, httpxtest.ItemsURL)
				}
				for _, answer := range answered {
					err := <-answer
					if err != nil {
						t.Fatal(err)
					}
				}
				retries := hook.Retries.Load()
				want := int64(2 * requests)
				if tt.bounded {
					want = requests/5 + 100
				}
				if retries != want {
					t.Errorf("%d requests were retried %d times, want %d", requests, retries, want)
				}
			})
		})
	}
}

func TestWithCheckRedirect(t *testing.T) {
	upstream := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		moved := httpxtest.Reply(http.StatusFound, "moved", "Location", "/elsewhere")
		return moved
	}}
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := httpxtest.Must(NewClient(WithTransport(upstream), WithCheckRedirect(stay)))
	req := httpxtest.NewGet(t, httpxtest.ItemsURL)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	count := upstream.Count()
	if err != nil || resp.StatusCode != http.StatusFound || string(body) != "moved" || count != 1 {
		t.Errorf("got %d %q, %v after %d requests; want the 302 after one", resp.StatusCode, body, err, count)
	}

	_, err = NewClient(WithCheckRedirect(nil))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("a nil policy = %v, want ErrInvalidConfig", err)
	}
}

func TestWithJarKeepsCookies(t *testing.T) {
	upstream := &httpxtest.Upstream{Respond: func(int, *http.Request) *http.Response {
		reply := httpxtest.Reply(http.StatusOK, "ok", "Set-Cookie", "session=one")
		return reply
	}}
	jar := httpxtest.Must(cookiejar.New(nil))
	client := httpxtest.Must(NewClient(WithTransport(upstream), WithJar(jar)))
	for range 2 {
		_, _, err := httpxtest.GetBody(t.Context(), client, httpxtest.ItemsURL)
		if err != nil {
			t.Fatal(err)
		}
	}
	sent := upstream.Last().Header.Get("Cookie")
	if sent != "session=one" {
		t.Errorf("the second request sent Cookie %q, want the one the first response set", sent)
	}
}
