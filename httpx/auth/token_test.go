//go:build unit

package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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
					err := (&QueryParam{Key: "key", Value: "secret"}).AddAuth(r)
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
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	source := httpxtest.Must(NewTokenSource("newer", now.Add(time.Minute), func(context.Context) (string, time.Time, error) {
		calls++
		ts := now.Add(time.Hour)
		return "fresh", ts, nil
	}, WithTokenClock(func() time.Time { return now })))
	defer httpxtest.Close(t, source)
	now = now.Add(2 * time.Minute)
	token, _, err := source.Refresh(t.Context(), "older")
	if err != nil || token != "fresh" || calls != 1 {
		t.Fatal(token, calls, err)
	}
}
