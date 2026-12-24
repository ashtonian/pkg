//go:build unit

package httpx

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// pipeListener connects an http.Transport to an http.Server over net.Pipe, so
// that net/http's own timeouts run on a bubble's clock.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	close  func()
}

func newPipeListener() *pipeListener {
	closed := make(chan struct{})
	l := &pipeListener{
		conns:  make(chan net.Conn),
		closed: closed,
		close:  sync.OnceFunc(func() { close(closed) }),
	}
	return l
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.close()
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	addr := &net.UnixAddr{Name: "pipe", Net: "pipe"}
	return addr
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		err := ctx.Err()
		return nil, err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// pipeServer serves handler until the test ends and returns the base option
// that dials it.
func pipeServer(t *testing.T, handler http.HandlerFunc) BaseOption {
	t.Helper()
	l := newPipeListener()
	server := &http.Server{Handler: handler}
	var serving sync.WaitGroup
	serving.Go(func() { _ = server.Serve(l) })
	t.Cleanup(func() {
		_ = server.Close()
		serving.Wait()
	})
	option := dialWith(l.dial)
	return option
}

func dialWith(dial func(context.Context, string, string) (net.Conn, error)) BaseOption {
	option := WithTransportSettings(func(tr *http.Transport) {
		tr.Proxy = nil
		tr.DialContext = dial
	})
	return option
}

// stallFirst holds the first n requests until their client goes away and
// answers the rest at once.
func stallFirst(n int64, hits *atomic.Int64) http.HandlerFunc {
	handler := func(w http.ResponseWriter, r *http.Request) {
		hit := hits.Add(1)
		if hit <= n {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "ok")
	}
	return handler
}

const stallAlways = int64(1 << 32)

// steadyRetry is a retry of three attempts, 100ms and 200ms apart, reporting to
// hook.
func steadyRetry(hook MetricsHook, opts ...RetryOption) Option {
	all := append([]RetryOption{
		WithMaxAttempts(3), WithBackoff(100*time.Millisecond, time.Second, 2), WithJitter(0), WithRetryHook(hook),
	}, opts...)
	option := WithRetry(all...)
	return option
}

const exampleURL = "http://api.example.com/x"

// getBody returns the status and body of a GET of url through c with ctx, or
// its error.
func getBody(ctx context.Context, c *http.Client, url string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	body, readErr := io.ReadAll(resp.Body)
	err = errors.Join(readErr, resp.Body.Close())
	text := string(body)
	return resp.StatusCode, text, err
}

// A server that takes a request and never answers is retried once the
// transport's response header timeout has passed.
func TestRetryRetriesResponseHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int64
		hook := &causeHook{}
		c := must(NewClient(
			WithBaseTransport(pipeServer(t, stallFirst(1, &hits)), WithResponseHeaderTimeout(200*time.Millisecond)),
			steadyRetry(hook),
		))
		defer c.CloseIdleConnections()

		start := time.Now()
		code, body, err := getBody(t.Context(), c, exampleURL)
		if err != nil || code != http.StatusOK || body != "ok" {
			t.Fatalf("got %d %q, %v; want the second attempt's 200", code, body, err)
		}
		elapsed := time.Since(start)
		if elapsed != 300*time.Millisecond {
			t.Errorf("took %v, want the 200ms timeout and the 100ms backoff", elapsed)
		}
		n := hits.Load()
		if n != 2 {
			t.Errorf("server saw %d requests, want 2", n)
		}
		causes := hook.recorded()
		if !slices.Equal(causes, []RetryCause{RetryCauseTimeout}) {
			t.Errorf("retry causes = %v, want one timeout", causes)
		}
	})
}

// A connection that cannot be made in time is retried whether the dial or the
// TLS handshake ran out, and the last attempt's timeout is returned.
func TestRetryRetriesConnectTimeouts(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		base    func(t *testing.T) []BaseOption
		message string
	}{
		{
			name: "dial", url: "http://127.0.0.1:1/x", message: "i/o timeout",
			base: func(*testing.T) []BaseOption {
				// A deadline in the past times out before a socket is opened.
				options := []BaseOption{WithDialer(&net.Dialer{Deadline: time.Now().Add(-time.Second)})}
				return options
			},
		},
		{
			name: "TLS handshake", url: "https://api.example.com/x", message: "TLS handshake timeout",
			base: func(t *testing.T) []BaseOption {
				silent := func(context.Context, string, string) (net.Conn, error) {
					client, server := net.Pipe() // nothing reads the ClientHello
					t.Cleanup(func() { _ = server.Close() })
					return client, nil
				}
				options := []BaseOption{
					dialWith(silent),
					WithTLSHandshakeTimeout(time.Second),
					WithTLSConfig(&tls.Config{ServerName: "api.example.com", MinVersion: tls.VersionTLS12}),
				}
				return options
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hook := &causeHook{}
				c := must(NewClient(WithBaseTransport(tt.base(t)...), steadyRetry(hook)))
				_, _, err := getBody(t.Context(), c, tt.url)
				if err == nil {
					t.Fatal("want a timeout")
				}
				netErr, ok := errors.AsType[net.Error](err)
				named := strings.Contains(err.Error(), tt.message)
				if !ok || !netErr.Timeout() || !named {
					t.Errorf("err = %v, want the transport's %q", err, tt.message)
				}
				causes := hook.recorded()
				if !slices.Equal(causes, []RetryCause{RetryCauseTimeout, RetryCauseTimeout}) {
					t.Errorf("retry causes = %v, want two timeouts", causes)
				}
			})
		})
	}
}

// The end of the caller's own time is never retried, with or without an
// attempt timeout, however it ends.
func TestRetryStopsWhenTheCallersTimeEnds(t *testing.T) {
	const limit = 150 * time.Millisecond
	cancelled := func(ctx context.Context) (context.Context, context.CancelFunc) {
		limited, cancel := context.WithCancel(ctx)
		time.AfterFunc(limit, cancel)
		return limited, cancel
	}
	retryAll := func(*http.Response, error) bool { return true }
	tests := []struct {
		name    string
		options []Option
		context func(context.Context) (context.Context, context.CancelFunc)
		want    error
	}{
		{
			name: "deadline", want: context.DeadlineExceeded,
			context: func(ctx context.Context) (context.Context, context.CancelFunc) {
				limited, cancel := context.WithTimeout(ctx, limit)
				return limited, cancel
			},
		},
		{
			name: "client timeout", want: context.DeadlineExceeded,
			options: []Option{WithTimeout(limit)},
			context: func(ctx context.Context) (context.Context, context.CancelFunc) {
				unlimited, cancel := context.WithCancel(ctx)
				return unlimited, cancel
			},
		},
		{name: "cancellation", want: context.Canceled, context: cancelled},
		{
			name: "cancellation under a predicate that retries everything", want: context.Canceled,
			options: []Option{WithRetry(WithRetryIf(retryAll))}, context: cancelled,
		},
	}
	for _, attemptTimeout := range []time.Duration{0, time.Second} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s, attempt timeout %s", tt.name, attemptTimeout), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var hits atomic.Int64
					hook := &causeHook{}
					options := append([]Option{
						WithBaseTransport(pipeServer(t, stallFirst(stallAlways, &hits))),
						steadyRetry(hook, WithAttemptTimeout(attemptTimeout)),
					}, tt.options...)
					c := must(NewClient(options...))
					ctx, cancel := tt.context(t.Context())
					defer cancel()

					start := time.Now()
					_, _, err := getBody(ctx, c, exampleURL)
					if !errors.Is(err, tt.want) || errors.Is(err, ErrAttemptTimeout) {
						t.Errorf("err = %v, want %v and not ErrAttemptTimeout", err, tt.want)
					}
					elapsed := time.Since(start)
					if elapsed != limit {
						t.Errorf("returned after %v, want %v", elapsed, limit)
					}
					n := hits.Load()
					causes := hook.recorded()
					if n != 1 || len(causes) != 0 {
						t.Errorf("%d attempts and retries %v, want one attempt", n, causes)
					}
				})
			})
		}
	}
}

// An attempt the caller's deadline ended returns the transport's own error,
// which says where the time went.
func TestRetryKeepsTheErrorOfTheAttemptTheDeadlineEnded(t *testing.T) {
	for _, attemptTimeout := range []time.Duration{0, time.Minute} {
		t.Run(fmt.Sprintf("attempt timeout %s", attemptTimeout), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var sent error
				base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					sent = fmt.Errorf("awaiting headers: %w", r.Context().Err())
					return nil, sent
				})
				rt := must(NewRetryTransport(base, WithAttemptTimeout(attemptTimeout)))
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
				resp, err := rt.RoundTrip(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				if err != sent { //nolint:errorlint // identity: the same error, not one that wraps it
					t.Errorf("err = %v, want the transport's %v", err, sent)
				}
			})
		})
	}
}

// A refusal by a layer inside the retry is returned at once: another attempt
// would only spend the budget that refused it.
func TestRetryLeavesLocalRefusalsAlone(t *testing.T) {
	refused := stubRoundTripper(func(*http.Request) (*http.Response, error) {
		err := fmt.Errorf("dialing: %w", ErrDestinationRefused)
		return nil, err
	})
	tests := []struct {
		name    string
		base    http.RoundTripper
		options []Option
		first   bool // a first request spends the budget
		want    error
	}{
		{"rate limit", newTimedUpstream(status(200)), []Option{WithRateLimit(0.001, 1)}, true, ErrRateLimited},
		{"limiter", newTimedUpstream(status(200)), []Option{WithLimiter(1, WithAcquireTimeout(time.Second))}, true, ErrLimiterTimeout},
		{"circuit breaker", newTimedUpstream(status(500)), []Option{WithCircuitBreaker(WithFailureThreshold(1))}, true, ErrCircuitOpen},
		{"egress policy", refused, nil, false, ErrDestinationRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hook := &causeHook{}
				// The body stays open, so the first request keeps its limiter slot.
				base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
					resp, err := tt.base.RoundTrip(r)
					if err != nil {
						return nil, err
					}
					resp.Body = io.NopCloser(strings.NewReader("held"))
					return resp, nil
				})
				options := append([]Option{WithTransport(base), steadyRetry(hook, WithAttemptTimeout(time.Minute))}, tt.options...)
				c := must(NewClient(options...))
				if tt.first {
					req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, exampleURL, nil)
					held, err := c.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = held.Body.Close() }()
				}
				_, _, err := getBody(t.Context(), c, exampleURL)
				if !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
				causes := hook.recorded()
				if len(causes) != 0 {
					t.Errorf("retried %v, want no retry", causes)
				}
			})
		})
	}
}

// An attempt that outlasts WithAttemptTimeout is abandoned and the next one
// answers.
func TestAttemptTimeoutRetriesAStalledAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int64
		hook := &causeHook{}
		c := must(NewClient(
			WithBaseTransport(pipeServer(t, stallFirst(1, &hits))),
			steadyRetry(hook, WithAttemptTimeout(time.Second)),
		))
		defer c.CloseIdleConnections()

		start := time.Now()
		code, body, err := getBody(t.Context(), c, exampleURL)
		if err != nil || code != http.StatusOK || body != "ok" {
			t.Fatalf("got %d %q, %v; want the second attempt's 200", code, body, err)
		}
		elapsed := time.Since(start)
		if elapsed != 1100*time.Millisecond {
			t.Errorf("took %v, want the 1s attempt timeout and the 100ms backoff", elapsed)
		}
		causes := hook.recorded()
		if !slices.Equal(causes, []RetryCause{RetryCauseTimeout}) {
			t.Errorf("retry causes = %v, want one timeout", causes)
		}
	})
}

// The attempt timeout ends with the response headers: a body that takes far
// longer is read whole.
func TestAttemptTimeoutDoesNotBoundTheBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := func(w http.ResponseWriter, _ *http.Request) {
			flush := http.NewResponseController(w).Flush
			_ = flush()
			for range 5 {
				time.Sleep(time.Second)
				_, _ = io.WriteString(w, "part ")
				_ = flush()
			}
		}
		c := must(NewClient(
			WithBaseTransport(pipeServer(t, handler)),
			steadyRetry(&causeHook{}, WithAttemptTimeout(time.Second)),
		))
		defer c.CloseIdleConnections()

		start := time.Now()
		_, body, err := getBody(t.Context(), c, exampleURL)
		want := strings.Repeat("part ", 5)
		if err != nil || body != want {
			t.Errorf("body = %q, %v; want %q", body, err, want)
		}
		elapsed := time.Since(start)
		if elapsed != 5*time.Second {
			t.Errorf("read in %v, want the server's 5s", elapsed)
		}
	})
}

// The attempt's context stays live while the caller reads the body, and is
// released when the caller is done with it.
func TestAttemptTimeoutReleasesItsContextWithTheBody(t *testing.T) {
	tests := []struct {
		name   string
		finish func(io.ReadCloser) error
	}{
		{"closed", func(body io.ReadCloser) error { err := body.Close(); return err }},
		{"read to the end", func(body io.ReadCloser) error { _, err := io.Copy(io.Discard, body); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var attempt context.Context
				base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
					attempt = r.Context()
					resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Request: r}
					return resp, nil
				})
				rt := must(NewRetryTransport(base, WithAttemptTimeout(time.Second)))
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
				resp, err := rt.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				time.Sleep(time.Minute) // long past the attempt timeout
				err = attempt.Err()
				if err != nil {
					t.Errorf("with the body open the attempt's context has ended: %v", err)
				}
				err = tt.finish(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				err = attempt.Err()
				if err == nil {
					t.Error("the attempt's context outlived the body")
				}
			})
		})
	}
}

// When every attempt times out the caller can tell from the error, which names
// the last attempt and reads as a timeout wherever net/http's own do.
func TestAttemptTimeoutOnTheLastAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hits atomic.Int64
		c := must(NewClient(
			WithBaseTransport(pipeServer(t, stallFirst(stallAlways, &hits))),
			steadyRetry(&causeHook{}, WithAttemptTimeout(time.Second)),
		))
		_, _, err := getBody(t.Context(), c, exampleURL)
		if !errors.Is(err, ErrAttemptTimeout) {
			t.Fatalf("err = %v, want ErrAttemptTimeout", err)
		}
		named := strings.Contains(err.Error(), "attempt 3 ")
		if !named {
			t.Errorf("err = %v, want ErrAttemptTimeout naming attempt 3", err)
		}
		netErr, ok := errors.AsType[net.Error](err)
		if !ok || !netErr.Timeout() || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v does not read as a timeout", err)
		}
		n := hits.Load()
		if n != 3 {
			t.Errorf("server saw %d requests, want 3", n)
		}
	})
}

// NewStandard's attempt timeout fits its three attempts and their backoff in its
// client timeout, so that it retries a server that never answers. Without it the
// first attempt lasts until the client gives up.
func TestStandardRetriesAStalledServer(t *testing.T) {
	tests := []struct {
		name     string
		opts     []Option
		attempts int64
		timedOut bool // the last attempt timed out, not the client
	}{
		{"defaults", nil, 3, true},
		{"no attempt timeout", []Option{WithRetry(WithAttemptTimeout(0))}, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var hits atomic.Int64
				options := append([]Option{WithBaseTransport(pipeServer(t, stallFirst(stallAlways, &hits)))}, tt.opts...)
				c := must(NewStandard(options...))
				_, _, err := getBody(t.Context(), c, exampleURL)
				timedOut := errors.Is(err, ErrAttemptTimeout)
				n := hits.Load()
				if err == nil || timedOut != tt.timedOut || n != tt.attempts {
					t.Errorf("err = %v after %d attempts, want ErrAttemptTimeout %v after %d", err, n, tt.timedOut, tt.attempts)
				}
			})
		})
	}
}

// NewStandard's attempt timeout also ends a request that is only slow, to upload
// as well as to answer, and a longer client timeout does not lengthen it.
func TestStandardBoundsSlowRequests(t *testing.T) {
	const slow = 20 * time.Second
	longer := WithTimeout(90 * time.Second)
	tests := []struct {
		name     string
		upload   time.Duration // before the server reads the body
		answer   time.Duration // after it has
		opts     []Option
		timedOut bool
	}{
		{"slow answer", 0, slow, nil, true},
		{"slow upload", slow, 0, nil, true},
		{"slow answer, longer client timeout", 0, slow, []Option{longer}, true},
		{"slow answer, both longer", 0, slow, []Option{longer, WithRetry(WithAttemptTimeout(25 * time.Second))}, false},
		{"slow upload, both longer", slow, 0, []Option{longer, WithRetry(WithAttemptTimeout(25 * time.Second))}, false},
		{"slow answer, no attempt timeout", 0, slow, []Option{WithRetry(WithAttemptTimeout(0))}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				handler := func(_ http.ResponseWriter, r *http.Request) {
					time.Sleep(tt.upload)
					_, _ = io.Copy(io.Discard, r.Body)
					time.Sleep(tt.answer)
				}
				c := must(NewStandard(append([]Option{WithBaseTransport(pipeServer(t, handler))}, tt.opts...)...))
				defer c.CloseIdleConnections()
				// More than the connection buffers, so that sending it takes
				// until the server reads it.
				body := strings.NewReader(strings.Repeat("x", 1<<20))
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, exampleURL, body)
				start := time.Now()
				resp, err := c.Do(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				elapsed := time.Since(start)
				want := slow
				if tt.timedOut {
					want = 9 * time.Second
				}
				timedOut := errors.Is(err, ErrAttemptTimeout)
				if timedOut != tt.timedOut || (err != nil) != tt.timedOut || elapsed != want {
					t.Errorf("err = %v after %v, want ErrAttemptTimeout %v after %v", err, elapsed, tt.timedOut, want)
				}
				// Outlast the handler the client gave up on: the bubble's clock
				// stops when this returns.
				time.Sleep(slow)
			})
		})
	}
}

// A request that is sent only once is bounded like any other attempt.
func TestAttemptTimeoutBoundsAnUnreplayableRequest(t *testing.T) {
	tests := []struct {
		name   string
		method string
		opts   []RetryOption
	}{
		{"POST without a replay signal", http.MethodPost, nil},
		{"a single attempt", http.MethodGet, []RetryOption{WithMaxAttempts(1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sent := 0
				base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
					sent++
					<-r.Context().Done()
					err := r.Context().Err()
					return nil, err
				})
				rt := must(NewRetryTransport(base, append(tt.opts, WithAttemptTimeout(time.Second))...))
				req, _ := http.NewRequestWithContext(t.Context(), tt.method, "https://api.example.com/x", nil)
				start := time.Now()
				resp, err := rt.RoundTrip(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				elapsed := time.Since(start)
				if !errors.Is(err, ErrAttemptTimeout) || sent != 1 || elapsed != time.Second {
					t.Errorf("err = %v after %d attempts and %v, want ErrAttemptTimeout after one of 1s", err, sent, elapsed)
				}
			})
		})
	}
}

// A response that arrives after its attempt ran out cannot be read, so it is
// closed and the attempt counts as timed out.
func TestAttemptTimeoutClosesALateResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var late []*ctxBody
		base := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Second) // deaf to the request's context
			body := newCtxBody(context.Background(), "late")
			late = append(late, body)
			resp := &http.Response{StatusCode: 200, Body: body, Request: r}
			return resp, nil
		})
		rt := must(NewRetryTransport(base, WithMaxAttempts(2), WithAttemptTimeout(time.Second)))
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrAttemptTimeout) || len(late) != 2 {
			t.Fatalf("err = %v after %d attempts, want ErrAttemptTimeout after 2", err, len(late))
		}
		for i, body := range late {
			select {
			case <-body.closed:
			default:
				t.Errorf("attempt %d's late response was left open", i+1)
			}
		}
	})
}

// Attempts that time out are the origin's failures, so a stalled origin opens
// its circuit; the caller giving up is not.
func TestAttemptTimeoutCountsAgainstTheCircuit(t *testing.T) {
	stalled := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		err := r.Context().Err()
		return nil, err
	})
	tests := []struct {
		name       string
		hedged     bool
		cancelled  bool
		want       State
		wantCaller error
	}{
		{"attempts time out", false, false, StateOpen, ErrAttemptTimeout},
		{"hedged attempts time out", true, false, StateOpen, ErrAttemptTimeout},
		{"the caller cancels", false, true, StateClosed, context.Canceled},
		{"the caller cancels hedged attempts", true, true, StateClosed, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				breaker := must(NewCircuitTransport(stalled, WithFailureThreshold(1)))
				var inner http.RoundTripper = breaker
				if tt.hedged {
					inner = must(NewHedgingTransport(breaker, time.Millisecond))
				}
				rt := must(NewRetryTransport(inner, WithMaxAttempts(1), WithAttemptTimeout(time.Second)))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tt.cancelled {
					time.AfterFunc(10*time.Millisecond, cancel)
				}
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil)
				resp, err := rt.RoundTrip(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				if !errors.Is(err, tt.wantCaller) {
					t.Errorf("err = %v, want %v", err, tt.wantCaller)
				}
				synctest.Wait() // hedges return after the call they were made for
				state := breaker.State(OriginOf(req.URL))
				if state != tt.want {
					t.Errorf("circuit is %s, want %s", state, tt.want)
				}
			})
		})
	}
}
