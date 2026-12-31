//go:build integration

package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/transport"
)

func TestTokenChallengeAuthentication(t *testing.T) {
	for _, mode := range []string{"anonymous-success", "anonymous-401", "api-key-401", "eager"} {
		t.Run(mode, func(t *testing.T) {
			var requests, refreshes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				if mode != "eager" && n == 1 {
					authorization := r.Header.Get("Authorization")
					if authorization != "" {
						t.Error("acquired token before challenge")
					}
					wantKey := ""
					if mode == "api-key-401" {
						wantKey = "initial-key"
					}
					xAPIKey := r.Header.Get("X-API-Key")
					if xAPIKey != wantKey {
						t.Error("incorrect initial credentials")
					}
					if mode != "anonymous-success" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
				} else {
					unexpected := r.Header.Get("Authorization") != "Bearer new" || r.Header.Get("X-API-Key") != ""
					if unexpected {
						t.Error("incorrect bearer credentials")
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			var opts []TokenOption
			if mode != "eager" {
				opts = append(opts, WithDeferredAcquisition())
			}
			source, err := NewTokenSource("", time.Time{}, func(context.Context) (string, time.Time, error) {
				refreshes.Add(1)
				wantRequests := int32(1)
				if mode == "eager" {
					wantRequests = 0
				}
				requestCount := requests.Load()
				if requestCount != wantRequests {
					t.Error("callback ran at the wrong stage")
				}
				return "new", time.Time{}, nil
			}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				closeErr := source.Close()
				if closeErr != nil {
					t.Error(closeErr)
				}
			})
			binding := TokenBinding{URL: server.URL, Source: source}
			if mode == "api-key-401" {
				binding.InitialAuth = NewAPIKey("initial-key")
			}
			base, err := transport.New()
			if err != nil {
				t.Fatal(err)
			}
			defer base.CloseIdleConnections()
			authed, err := NewTokenTransport(base, binding)
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: authed, Timeout: 5 * time.Second}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			err = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			wantRequests, wantRefreshes := int32(2), int32(1)
			switch mode {
			case "anonymous-success":
				wantRequests, wantRefreshes = 1, 0
			case "eager":
				wantRequests = 1
			}
			unexpected := resp.StatusCode != http.StatusNoContent || requests.Load() != wantRequests || refreshes.Load() != wantRefreshes
			if unexpected {
				t.Fatalf("status=%d requests=%d refreshes=%d", resp.StatusCode, requests.Load(), refreshes.Load())
			}
		})
	}
}

func TestRejectedTokenStaysRejectedAfterRefreshCancellation(t *testing.T) {
	var rejections, grants atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := r.Header.Get("Authorization")
		switch credential {
		case "Bearer old":
			rejections.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer new":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected credentials")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refresh := func(work context.Context) (string, time.Time, error) {
		n := grants.Add(1)
		if n == 1 {
			cancel()
			<-work.Done()
			err := work.Err()
			return "", time.Time{}, err
		}
		return "new", time.Time{}, nil
	}
	source := httpxtest.Must(NewTokenSource("old", time.Time{}, refresh))
	defer httpxtest.Close(t, source)
	base := httpxtest.Must(transport.New())
	defer base.CloseIdleConnections()
	rt := httpxtest.Must(NewTokenTransport(base, TokenBinding{URL: server.URL, Source: source}))
	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}
	first := httpxtest.NewGet(t, server.URL).WithContext(ctx)
	resp, err := client.Do(first)
	if resp != nil {
		closeErr := resp.Body.Close()
		t.Fatalf("got a response after cancellation: status %d, close %v", resp.StatusCode, closeErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first request: %v, want cancellation", err)
	}
	resp, err = client.Do(httpxtest.NewGet(t, server.URL))
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	rejected := rejections.Load()
	if resp.StatusCode != http.StatusNoContent || rejected != 1 {
		t.Fatalf("second status %d, old token sent %d times", resp.StatusCode, rejected)
	}
}
