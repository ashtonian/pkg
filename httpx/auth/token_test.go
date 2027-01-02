//go:build unit

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestDeferredTokenAcquisition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started, release := make(chan struct{}), make(chan struct{})
		source := httpxtest.Must(NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
			callCount := calls.Add(1)
			if callCount == 1 {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					err := ctx.Err()
					return "", time.Time{}, err
				}
			}
			now := time.Now().Add(time.Minute)
			return "new", now, nil
		}, WithDeferredAcquisition(), WithRefreshMargin(0)))
		t.Cleanup(func() {
			err := source.Close()
			if err != nil {
				t.Error(err)
			}
		})
		for range 3 {
			token, expiry, err := source.Token(t.Context())
			unexpected := token != "" || !expiry.IsZero() || err != nil || calls.Load() != 0
			if unexpected {
				t.Fatalf("initial token=%q expiry=%v err=%v calls=%d", token, expiry, err, calls.Load())
			}
		}
		refreshed := make(chan error, 1)
		go func() { _, _, err := source.Refresh(t.Context(), ""); refreshed <- err }()
		<-started
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		waiter := make(chan error, 1)
		go func() { _, _, err := source.Token(ctx); waiter <- err }()
		synctest.Wait()
		select {
		case err := <-waiter:
			t.Fatalf("Token bypassed active refresh: %v", err)
		default:
		}
		cancel()
		err := <-waiter
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		close(release)
		err = <-refreshed
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := source.Refresh(t.Context(), "")
		unexpected := token != "new" || err != nil || calls.Load() != 1
		if unexpected {
			t.Fatal(token, err, calls.Load())
		}
		time.Sleep(time.Minute)
		token, _, err = source.Token(t.Context())
		unexpected = token != "new" || err != nil || calls.Load() != 2
		if unexpected {
			t.Fatal(token, err, calls.Load())
		}
		err = source.Close()
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = source.Token(t.Context())
		if !errors.Is(err, ErrTokenSourceClosed) {
			t.Fatal(err)
		}
	})
}

func TestInitialTokenAuthBoundaries(t *testing.T) {
	for _, mode := range []string{"anonymous", "key", "query", "authority", "foreign", "initial-error", "source-error", "empty-refresh"} {
		t.Run(mode, func(t *testing.T) {
			cause := errors.New("private credential")
			var calls, initial, refreshes int
			source := httpxtest.Must(NewTokenSource("", time.Time{}, func(context.Context) (string, time.Time, error) {
				refreshes++
				if mode == "source-error" {
					return "", time.Time{}, cause
				}
				if mode == "empty-refresh" {
					return "", time.Time{}, nil
				}
				return "new", time.Time{}, nil
			}, WithDeferredAcquisition()))
			t.Cleanup(func() {
				err := source.Close()
				if err != nil {
					t.Error(err)
				}
			})
			if mode == "source-error" {
				err := source.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			provider := ProviderFunc(func(r *http.Request) error {
				initial++
				if mode == "initial-error" {
					return cause
				}
				if mode == "query" {
					err := NewQueryParam("key", "secret").AddAuth(r)
					return err
				}
				r.Header.Set("X-API-Key", "secret")
				return nil
			})
			binding := TokenBinding{URL: "https://api.example", Source: source}
			if mode != "anonymous" {
				binding.InitialAuth = provider
			}
			base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					authorization := r.Header.Get("Authorization")
					if authorization != "" {
						t.Error("empty bearer overwrote initial authentication")
					}
					unexpected := mode == "key" && r.Header.Get("X-API-Key") != "secret"
					if unexpected {
						t.Error("initial key missing")
					}
					unexpected = mode == "query" && r.URL.Query().Get("key") != "secret"
					if unexpected {
						t.Error("initial query missing")
					}
					if mode == "authority" || mode == "foreign" {
						unexpected = initial != 0 || r.Header.Get("X-API-Key") != ""
						if unexpected {
							t.Error("foreign authority received initial authentication")
						}
					}
					response := httpxtest.Reply(http.StatusUnauthorized, "rejected")
					return response, nil
				}
				unexpected := r.Header.Get("Authorization") != "Bearer new" || r.Header.Get("X-API-Key") != "" || r.URL.Query().Has("key")
				if unexpected {
					t.Error("bearer replay retained initial provider credentials")
				}
				response := httpxtest.Reply(http.StatusNoContent, "")
				return response, nil
			})
			transport := httpxtest.Must(NewTokenTransport(base, binding))
			req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example/resource", nil))
			if mode == "authority" {
				req.Host = "other.example"
			}
			if mode == "foreign" {
				req.URL.Host = "other.example"
			}
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			wantCalls, wantRefresh := 2, 1
			switch mode {
			case "initial-error", "source-error":
				wantCalls, wantRefresh = 0, 0
			case "empty-refresh":
				wantCalls = 1
			case "authority", "foreign":
				wantCalls, wantRefresh = 1, 0
			}
			if calls != wantCalls || refreshes != wantRefresh {
				t.Fatalf("calls=%d refreshes=%d, want %d/%d", calls, refreshes, wantCalls, wantRefresh)
			}
			if mode == "initial-error" || mode == "source-error" || mode == "empty-refresh" {
				unexpected := !errors.Is(err, ErrRefresh) || strings.Contains(err.Error(), "private credential")
				if unexpected {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			unexpected := req.Header.Get("X-API-Key") != "" || req.Header.Get("Authorization") != "" || req.URL.Query().Has("key")
			if unexpected {
				t.Error("mutated original request")
			}
		})
	}
}

func TestTokenSharedFlightCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		type key struct{}
		source := httpxtest.Must(NewTokenSource("old", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
			v := ctx.Value(key{})
			if v != "trace" {
				t.Error("lost caller context values")
			}
			close(started)
			select {
			case <-ctx.Done():
				err := ctx.Err()
				return "", time.Time{}, err
			case <-release:
				return "new", time.Time{}, nil
			}
		}))
		defer httpxtest.Close(t, source)
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "trace"))
		first := make(chan error, 1)
		second := make(chan error, 1)
		go func() { _, _, err := source.Refresh(ctx, "old"); first <- err }()
		<-started
		go func() {
			token, _, err := source.Refresh(t.Context(), "old")
			if token != "new" && err == nil {
				t.Error("second token")
			}
			second <- err
		}()
		synctest.Wait()
		cancel()
		err := <-first
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		close(release)
		err = <-second
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestTokenRefreshLifecycleAndMargin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		source := httpxtest.Must(NewTokenSource("old", time.Now().Add(100*time.Second), func(context.Context) (string, time.Time, error) {
			calls++
			now := time.Now().Add(time.Hour)
			return "new", now, nil
		}))
		defer httpxtest.Close(t, source)
		time.Sleep(89 * time.Second)
		token, _, err := source.Token(t.Context())
		if token != "old" || err != nil {
			t.Fatal(token, err)
		}
		time.Sleep(time.Second)
		token, _, err = source.Token(t.Context())
		if token != "new" || err != nil || calls != 1 {
			t.Fatal(token, err, calls)
		}
	})
	for _, closeSource := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			source := httpxtest.Must(NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				err := ctx.Err()
				return "", time.Time{}, err
			}))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, _, err := source.Token(ctx); done <- err }()
			<-started
			if closeSource {
				httpxtest.Close(t, source)
			} else {
				cancel()
			}
			err := <-done
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			<-stopped
			httpxtest.Close(t, source)
		})
	}
}

func TestTokenAuthorityReplayAndErrorBoundaries(t *testing.T) {
	for _, mode := range []string{"authority", "origin", "stream", "second-401", "refresh-error"} {
		t.Run(mode, func(t *testing.T) {
			calls, refreshes := 0, 0
			cause := errors.New("private token endpoint and secret")
			source := httpxtest.Must(NewTokenSource("old", time.Time{}, func(context.Context) (string, time.Time, error) {
				refreshes++
				if mode == "refresh-error" {
					return "", time.Time{}, cause
				}
				return "new", time.Time{}, nil
			}))
			defer httpxtest.Close(t, source)
			base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				unexpected := (mode == "authority" || mode == "origin") && r.Header.Get("Authorization") != ""
				if unexpected {
					t.Error("credential leaked")
				}
				if r.Body != nil {
					_ = r.Body.Close()
				}
				response := httpxtest.Reply(401, "unauthorized")
				return response, nil
			})
			transport := httpxtest.Must(NewTokenTransport(base, TokenBinding{URL: "https://api.example", Source: source}))
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example/items", strings.NewReader("body"))
			if mode == "authority" {
				req.Host = "other.example"
			}
			if mode == "origin" {
				req.URL.Host = "other.example"
			}
			if mode == "stream" {
				req.GetBody = nil
			}
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if mode == "refresh-error" {
				unexpected := !errors.Is(err, ErrRefresh) || !errors.Is(err, cause) || strings.Contains(err.Error(), "secret")
				if unexpected {
					t.Fatal(err)
				}
				return
			}
			if err != nil || resp.StatusCode != 401 {
				t.Fatal(resp, err)
			}
			wantCalls, wantRefresh := 1, 0
			if mode == "second-401" {
				wantCalls, wantRefresh = 2, 1
			}
			if calls != wantCalls || refreshes != wantRefresh {
				t.Fatalf("calls=%d refreshes=%d", calls, refreshes)
			}
		})
	}
}

func TestRefreshDoesNotReturnExpiredNewerToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		source := httpxtest.Must(NewTokenSource("newer", time.Now().Add(time.Minute), func(context.Context) (string, time.Time, error) {
			calls++
			ts := time.Now().Add(time.Hour)
			return "fresh", ts, nil
		}))
		defer httpxtest.Close(t, source)
		time.Sleep(2 * time.Minute)
		token, _, err := source.Refresh(t.Context(), "older")
		if err != nil || token != "fresh" || calls != 1 {
			t.Fatal(token, calls, err)
		}
	})
}

// issuer is a token endpoint that can be down.
type issuer struct {
	calls int
	token string // what a callback returns
	err   error
}

var errIssuerDown = errors.New("issuer unavailable")

func (i *issuer) refresh(context.Context) (string, time.Time, error) {
	i.calls++
	if i.token == "" {
		return "", time.Time{}, i.err
	}
	expiry := time.Now().Add(time.Hour)
	return i.token, expiry, i.err
}

// issuedSource returns a source holding "held", which expires in an hour and is
// refreshed five minutes before that, and the issuer it calls, which is down.
// Tests call it in a synctest bubble, where time.Sleep moves the clock.
func issuedSource(t *testing.T, opts ...TokenOption) (*RefreshingTokenSource, *issuer) {
	t.Helper()
	down := &issuer{err: errIssuerDown}
	base := []TokenOption{
		WithRefreshMargin(5 * time.Minute),
		WithRefreshBackoff(time.Second, 4*time.Second),
	}
	source := httpxtest.Must(NewTokenSource("held", time.Now().Add(time.Hour), down.refresh, append(base, opts...)...))
	t.Cleanup(func() { httpxtest.Close(t, source) })
	return source, down
}

// tokenCall is a source's Token, or its Refresh of one stale token.
type tokenCall func(context.Context) (string, time.Time, error)

func refreshOf(source *RefreshingTokenSource, stale string) tokenCall {
	call := func(ctx context.Context) (string, time.Time, error) {
		token, expiry, err := source.Refresh(ctx, stale)
		return token, expiry, err
	}
	return call
}

func wantToken(t *testing.T, call tokenCall, want string) {
	t.Helper()
	token, _, err := call(t.Context())
	if token != want || err != nil {
		t.Fatalf("token=%q err=%v, want %q", token, err, want)
	}
}

func wantRefreshError(t *testing.T, call tokenCall, cause error) {
	t.Helper()
	token, _, err := call(t.Context())
	unexpected := token != "" || !errors.Is(err, ErrRefresh) || !errors.Is(err, cause)
	if unexpected {
		t.Fatalf("token=%q err=%v, want ErrRefresh for %v", token, err, cause)
	}
}

func TestValidTokenIsServedWhileItsRefreshFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var observed []error
		source, down := issuedSource(t, WithOnRefresh(func(_ context.Context, err error) { observed = append(observed, err) }))

		time.Sleep(56 * time.Minute)
		wantToken(t, source.Token, "held")
		if len(observed) != 1 || !errors.Is(observed[0], errIssuerDown) {
			t.Fatalf("WithOnRefresh saw %v, want the failed refresh", observed)
		}
		// Served from the hold-off as well as from the refresh that began it.
		wantToken(t, source.Token, "held")
		if down.calls != 1 {
			t.Fatalf("%d callbacks, want 1", down.calls)
		}

		time.Sleep(4 * time.Minute)
		wantRefreshError(t, source.Token, errIssuerDown)
		if down.calls != 2 {
			t.Fatalf("%d callbacks, want 2", down.calls)
		}
	})
}

func TestTokenReturnedWithAnErrorStillReturnsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, down := issuedSource(t)
		time.Sleep(56 * time.Minute)
		down.token = "rotated"
		token, _, err := source.Token(t.Context())
		unexpected := token != "rotated" || !errors.Is(err, ErrRefresh) || !errors.Is(err, errIssuerDown)
		if unexpected {
			t.Fatalf("token=%q err=%v, want the rotated token with its error", token, err)
		}
		wantToken(t, source.Token, "rotated")

		// The issuer answered, so a rejection of the new token is refreshed at once.
		down.token, down.err = "new", nil
		wantToken(t, refreshOf(source, "rotated"), "new")
	})
}

func TestFailingRefreshIsNotCalledForEveryRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, down := issuedSource(t)
		start := time.Now().Add(2 * time.Hour) // the token has expired
		sleepUntil := func(at time.Time) {
			left := time.Until(at)
			time.Sleep(left)
		}

		// Each failure doubles the wait, up to the 4s the source is given.
		calls := 0
		for _, at := range []time.Duration{0, 1, 3, 7, 11} {
			sleepUntil(start.Add(at*time.Second - 1))
			if at > 0 {
				wantRefreshError(t, source.Token, errIssuerDown)
				if down.calls != calls {
					t.Fatalf("a callback ran before %ds, inside the hold-off", at)
				}
			}
			sleepUntil(start.Add(at * time.Second))
			for range 200 {
				wantRefreshError(t, source.Token, errIssuerDown)
			}
			calls++
			if down.calls != calls {
				t.Fatalf("%d callbacks by %ds, want %d", down.calls, at, calls)
			}
		}

		// A success ends the hold-off, and the next failure starts from the first wait.
		sleepUntil(start.Add(15 * time.Second))
		down.token, down.err = "new", nil
		wantToken(t, source.Token, "new")
		down.token, down.err = "", errIssuerDown
		refresh := refreshOf(source, "new")
		wantRefreshError(t, refresh, errIssuerDown)
		calls = down.calls
		time.Sleep(time.Second)
		wantRefreshError(t, refresh, errIssuerDown)
		if down.calls != calls+1 {
			t.Fatalf("%d callbacks a second after the first failure, want %d", down.calls, calls+1)
		}
	})
}

func TestRejectedTokenIsNotReturnedDuringAHoldOff(t *testing.T) {
	for _, tt := range []struct {
		name string
		// early makes an early refresh begin the hold-off, before the rejection.
		early bool
	}{{"the forced refresh fails", false}, {"rejected inside the hold-off", true}} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source, down := issuedSource(t)
				if tt.early {
					time.Sleep(56 * time.Minute)
					wantToken(t, source.Token, "held")
				}
				// A caller that holds an older token gets the one installed since.
				wantToken(t, refreshOf(source, "older"), "held")

				for range 3 {
					wantRefreshError(t, refreshOf(source, "held"), errIssuerDown)
					wantRefreshError(t, source.Token, errIssuerDown)
					wantRefreshError(t, refreshOf(source, "older"), errIssuerDown)
				}
				if down.calls != 1 {
					t.Fatalf("%d callbacks in one hold-off, want 1", down.calls)
				}
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, _, err := source.Refresh(ctx, "held")
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRefresh) {
					t.Fatalf("err=%v, want the caller's own context error", err)
				}

				// The origin refused it, so Token replaces it once the hold-off ends.
				time.Sleep(time.Second)
				down.token, down.err = "new", nil
				wantToken(t, source.Token, "new")
			})
		})
	}
}

// A rejection counts when it reaches a refresh that is already running for
// another reason, here the token's coming expiry.
func TestTokenRejectedDuringItsEarlyRefreshIsNotServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		source := httpxtest.Must(NewTokenSource("held", time.Now().Add(100*time.Second), func(context.Context) (string, time.Time, error) {
			<-release
			return "", time.Time{}, errIssuerDown
		}))
		defer httpxtest.Close(t, source)
		time.Sleep(95 * time.Second)
		early, forced := make(chan error, 1), make(chan error, 1)
		go func() { _, _, err := source.Token(t.Context()); early <- err }()
		synctest.Wait()
		go func() { _, _, err := source.Refresh(t.Context(), "held"); forced <- err }()
		synctest.Wait()
		close(release)
		for _, waiter := range []chan error{early, forced} {
			err := <-waiter
			if !errors.Is(err, errIssuerDown) {
				t.Errorf("err=%v, want the failed refresh", err)
			}
		}
		wantRefreshError(t, source.Token, errIssuerDown)
	})
}

func TestOnlyARefreshThatFailedStartsAHoldOff(t *testing.T) {
	// The first callback ends when its context does; the next succeeds.
	newSource := func(calls *atomic.Int32) *RefreshingTokenSource {
		source := httpxtest.Must(NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
			callCount := calls.Add(1)
			if callCount == 1 {
				<-ctx.Done()
				err := ctx.Err()
				return "", time.Time{}, err
			}
			return "new", time.Time{}, nil
		}, WithRefreshTimeout(time.Minute)))
		return source
	}
	t.Run("canceled by its waiters", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			source := newSource(&calls)
			defer httpxtest.Close(t, source)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, _, err := source.Token(ctx)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRefresh) {
				t.Fatalf("err=%v, want the caller's own context error", err)
			}
			wantToken(t, source.Token, "new")
		})
	})
	t.Run("out of time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			source := newSource(&calls)
			defer httpxtest.Close(t, source)
			wantRefreshError(t, source.Token, context.DeadlineExceeded)
			wantRefreshError(t, source.Token, context.DeadlineExceeded)
			callCount := calls.Load()
			if callCount != 1 {
				t.Fatalf("%d callbacks in the hold-off, want 1", callCount)
			}
			time.Sleep(DefaultRefreshBackoffInitial)
			wantToken(t, source.Token, "new")
		})
	})
}

func TestRefreshBackoffIsValidated(t *testing.T) {
	for _, tt := range []struct {
		initial, max time.Duration
		valid        bool
	}{
		{0, time.Second, false},
		{-time.Second, time.Second, false},
		{2 * time.Second, time.Second, false},
		{time.Second, time.Second, true},
	} {
		source, err := NewTokenSource("", time.Time{}, (&issuer{}).refresh, WithRefreshBackoff(tt.initial, tt.max))
		if tt.valid {
			if err != nil {
				t.Errorf("WithRefreshBackoff(%s, %s): %v", tt.initial, tt.max, err)
				continue
			}
			httpxtest.Close(t, source)
			continue
		}
		if !errors.Is(err, cfgerr.ErrInvalid) {
			t.Errorf("WithRefreshBackoff(%s, %s): err=%v, want ErrInvalid", tt.initial, tt.max, err)
		}
	}
}

func TestWithRefreshTimeoutBoundsARefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bound = 3 * time.Second
		source := httpxtest.Must(NewTokenSource("", time.Time{}, func(ctx context.Context) (string, time.Time, error) {
			<-ctx.Done()
			err := ctx.Err()
			return "", time.Time{}, err
		}, WithRefreshTimeout(bound)))
		defer httpxtest.Close(t, source)
		started := time.Now()
		_, _, err := source.Token(t.Context())
		took := time.Since(started)
		if !errors.Is(err, context.DeadlineExceeded) || took != bound {
			t.Errorf("Token failed after %s with %v, want context.DeadlineExceeded after %s", took, err, bound)
		}
	})
}

func TestTokenSourceNamesEveryInvalidOption(t *testing.T) {
	_, err := NewTokenSource("", time.Time{}, nil, WithRefreshMargin(-time.Second), WithRefreshTimeout(0), WithRefreshBackoff(0, 0))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
	for _, name := range []string{"refresh callback", "WithRefreshMargin", "-1s", "WithRefreshTimeout", "WithRefreshBackoff"} {
		named := strings.Contains(err.Error(), name)
		if !named {
			t.Errorf("err = %v, want it to name %s", err, name)
		}
	}
}

func TestTokenTransportRefusesANilSource(t *testing.T) {
	for _, source := range []TokenSource{nil, (*RefreshingTokenSource)(nil)} {
		_, err := NewTokenTransport(http.DefaultTransport, TokenBinding{URL: "https://api.example.com", Source: source})
		if !errors.Is(err, cfgerr.ErrInvalid) {
			t.Errorf("NewTokenTransport with source %#v: %v, want ErrInvalidConfig", source, err)
		}
	}
}

func TestTheTokenSourceDoesNotPrintItsToken(t *testing.T) {
	const secret = "credential-marker"
	source := httpxtest.Must(NewTokenSource(secret, time.Now().Add(time.Hour), (&issuer{}).refresh))
	defer httpxtest.Close(t, source)
	transport := httpxtest.Must(NewTokenTransport(&http.Transport{}, TokenBinding{URL: "https://api.example.com", Source: source}))
	held := struct{ Source *RefreshingTokenSource }{source}
	unexported := struct{ source *RefreshingTokenSource }{source}
	for _, value := range []any{source, held, unexported, transport} {
		t.Run(fmt.Sprintf("%T", value), func(t *testing.T) {
			assertNotPrinted(t, value, secret)
		})
	}
	text := fmt.Sprintf("%+v", source)
	if text != "RefreshingTokenSource{[REDACTED]}" {
		t.Errorf("%%+v = %s", text)
	}
}
