//go:build integration

package oauth2

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	xoauth2 "golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

func TestTokenEndpointAndAPIWorkflow(t *testing.T) {
	var grants atomic.Int32
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grants.Add(1)
		err := r.ParseForm()
		if err != nil {
			t.Error(err)
		}
		refreshToken := r.Form.Get("refresh_token")
		if refreshToken != "refresh" {
			t.Error("missing refresh grant")
		}
		w.Header().Set("Content-Type", "application/json")
		_, err = io.WriteString(w, `{"access_token":"new","refresh_token":"rotated","token_type":"Bearer","expires_in":3600}`)
		if err != nil {
			t.Error(err)
		}
	}))
	defer issuer.Close()
	var persisted atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization == "Bearer new" {
			if !persisted.Load() {
				t.Error("replayed before persistence")
			}
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(401)
	}))
	defer api.Close()
	grantClient, err := httpx.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	defer grantClient.CloseIdleConnections()
	source, err := Source(grantClient, &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: issuer.URL, AuthStyle: xoauth2.AuthStyleInParams}}, &xoauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)}, WithOnRotate(func(context.Context, *xoauth2.Token) error { persisted.Store(true); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	client, err := httpx.NewClient(httpx.WithTokenAuth(api.URL, source))
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, api.URL, nil)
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
	unexpected := resp.StatusCode != 204 || grants.Load() != 1
	if unexpected {
		t.Fatal(resp.StatusCode, grants.Load())
	}
}

// markGrantClient marks each request it carries, so the issuer can tell the
// source's grant client from any other client.
type markGrantClient struct{ base *http.Transport }

func (m markGrantClient) RoundTrip(r *http.Request) (*http.Response, error) {
	marked := r.Clone(r.Context())
	marked.Header.Set("X-Grant-Client", "source")
	resp, err := m.base.RoundTrip(marked)
	return resp, err
}

// Every token request goes through the grant client the source was built
// with, whichever request starts the refresh and whatever client its context
// names.
func TestTokenRequestsUseTheGrantClient(t *testing.T) {
	var marked, unmarked atomic.Int32
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mark := r.Header.Get("X-Grant-Client")
		if mark == "source" {
			marked.Add(1)
		} else {
			unmarked.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"access_token":"new","token_type":"Bearer","expires_in":3600}`)
		if err != nil {
			t.Error(err)
		}
	}))
	defer issuer.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()

	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	grantClient, err := httpx.NewClient(httpx.WithTransport(markGrantClient{base: base}), httpx.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	otherClient, err := httpx.NewClient(httpx.WithTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer otherClient.CloseIdleConnections()

	sources := []struct {
		name string
		new  func() (*auth.RefreshingTokenSource, error)
	}{
		{"Source", func() (*auth.RefreshingTokenSource, error) {
			cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: issuer.URL, AuthStyle: xoauth2.AuthStyleInParams}}
			tok := &xoauth2.Token{AccessToken: "old", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)}
			source, err := Source(grantClient, cfg, tok)
			return source, err
		}},
		{"Reacquire", func() (*auth.RefreshingTokenSource, error) {
			ccfg := &clientcredentials.Config{ClientID: "service", ClientSecret: "secret", TokenURL: issuer.URL, AuthStyle: xoauth2.AuthStyleInParams}
			newGrant := func(ctx context.Context) xoauth2.TokenSource {
				grant := ccfg.TokenSource(ctx)
				return grant
			}
			source, err := Reacquire(grantClient, newGrant)
			return source, err
		}},
	}
	contexts := []struct {
		name string
		ctx  context.Context
	}{
		{"request context names no client", t.Context()},
		{"request context names another client", context.WithValue(t.Context(), xoauth2.HTTPClient, otherClient)},
	}
	for _, s := range sources {
		for _, c := range contexts {
			t.Run(s.name+"/"+c.name, func(t *testing.T) {
				marked.Store(0)
				unmarked.Store(0)
				source, err := s.new()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = source.Close() }()
				client, err := httpx.NewClient(httpx.WithTokenAuth(api.URL, source), httpx.WithTimeout(5*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				defer client.CloseIdleConnections()
				req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, api.URL, nil)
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
				if resp.StatusCode != http.StatusNoContent {
					t.Fatalf("status %d", resp.StatusCode)
				}
				throughGrant := marked.Load()
				throughOther := unmarked.Load()
				if throughGrant != 1 || throughOther != 0 {
					t.Fatalf("token requests: %d through the grant client, %d through another client", throughGrant, throughOther)
				}
			})
		}
	}
}

func TestGrantFailuresBeforeAndAfterAccessTokenRejection(t *testing.T) {
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := r.ParseForm()
		if err != nil {
			t.Error(err)
		}
		refreshToken := r.Form.Get("refresh_token")
		w.Header().Set("Content-Type", "application/json")
		if refreshToken == "mac" {
			_, err = io.WriteString(w, `{"access_token":"new","token_type":"mac","expires_in":3600}`)
		} else {
			w.WriteHeader(http.StatusBadRequest)
			_, err = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token revoked"}`)
		}
		if err != nil {
			t.Error(err)
		}
	}))
	defer issuer.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer api.Close()
	grantClient, err := httpx.NewClient(httpx.WithTimeout(5 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer grantClient.CloseIdleConnections()

	revoked := func(t *testing.T, err error) {
		var retrieveErr *xoauth2.RetrieveError
		ok := errors.As(err, &retrieveErr)
		if !ok || retrieveErr.ErrorCode != "invalid_grant" {
			t.Fatalf("no invalid_grant RetrieveError in %v", err)
		}
	}
	t.Run("revoked during early refresh", func(t *testing.T) {
		now := time.Unix(1000, 0)
		expiry := now.Add(time.Minute)
		cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: issuer.URL, AuthStyle: xoauth2.AuthStyleInParams}}
		tok := &xoauth2.Token{AccessToken: "old", RefreshToken: "revoked", Expiry: expiry}
		var observed error
		source, err := Source(grantClient, cfg, tok, WithTokenOptions(
			auth.WithTokenClock(func() time.Time { return now }),
			auth.WithOnRefresh(func(_ context.Context, err error) { observed = err }),
		))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = source.Close() }()
		now = expiry.Add(-time.Second)
		token, _, err := source.Token(t.Context())
		if err != nil || token != tok.AccessToken {
			t.Fatalf("early refresh lost the usable token, err = %v", err)
		}
		revoked(t, observed)
		now = expiry
		token, _, err = source.Token(t.Context())
		if token != "" || !errors.Is(err, auth.ErrRefresh) {
			t.Fatalf("expired grant yielded a token or lost its error: %v", err)
		}
		revoked(t, err)
	})
	closed := func(t *testing.T, err error) {
		if !errors.Is(err, auth.ErrTokenSourceClosed) {
			t.Fatalf("not ErrTokenSourceClosed: %v", err)
		}
	}
	notBearer := func(t *testing.T, err error) {
		_, isRetrieveErr := errors.AsType[*xoauth2.RetrieveError](err)
		if isRetrieveErr {
			t.Fatalf("unexpected issuer error: %v", err)
		}
	}
	for _, tc := range []struct {
		name         string
		refreshToken string
		closeFirst   bool
		check        func(*testing.T, error)
	}{
		{"revoked grant", "revoked", false, revoked},
		{"closed source", "revoked", true, closed},
		{"token type is not bearer", "mac", false, notBearer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: issuer.URL, AuthStyle: xoauth2.AuthStyleInParams}}
			tok := &xoauth2.Token{AccessToken: "old", RefreshToken: tc.refreshToken, Expiry: time.Now().Add(time.Hour)}
			source, err := Source(grantClient, cfg, tok)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.Close() }()
			if tc.closeFirst {
				err = source.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			client, err := httpx.NewClient(httpx.WithTokenAuth(api.URL, source), httpx.WithTimeout(5*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, api.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				t.Fatalf("got a response, status %d, close %v", resp.StatusCode, closeErr)
			}
			if !errors.Is(err, auth.ErrRefresh) {
				t.Fatalf("not auth.ErrRefresh: %v", err)
			}
			tc.check(t, err)
		})
	}
}
