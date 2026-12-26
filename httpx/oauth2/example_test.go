package oauth2_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	httpxoauth2 "github.com/ashtonian/pkg/httpx/oauth2"
	xoauth2 "golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

func ExampleSource() {
	// A local issuer that rotates the refresh token on each grant, and an API
	// that accepts only the newest access token. Write failures end these
	// local fixture responses.
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		refreshToken := r.PostFormValue("refresh_token")
		if refreshToken != "refresh-1" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"access-2","refresh_token":"refresh-2","token_type":"Bearer","expires_in":3600}`)
	}))
	defer issuer.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer access-2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()
	tokenURL := issuer.URL + "/token"
	apiURL := api.URL
	// The grant stored at sign-in. The API has revoked its access token
	// before the token's expiry.
	saved := &xoauth2.Token{AccessToken: "access-1", RefreshToken: "refresh-1", Expiry: time.Now().Add(time.Hour)}

	// Token requests get their own bounded client. It must not use the
	// source it serves.
	grantClient, err := httpx.NewClient(httpx.WithTimeout(10 * time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer grantClient.CloseIdleConnections()
	cfg := &xoauth2.Config{
		ClientID:     "example-client",
		ClientSecret: "example-secret",
		Endpoint:     xoauth2.Endpoint{TokenURL: tokenURL},
	}
	// persist runs before the rejected request is replayed. A service writes
	// the rotated grant to durable storage here.
	persist := func(_ context.Context, rotated *xoauth2.Token) error {
		saved = rotated
		return nil
	}
	var refreshFailures atomic.Int64
	countFailures := auth.WithOnRefresh(func(_ context.Context, err error) {
		if err != nil {
			refreshFailures.Add(1)
		}
	})
	source, err := httpxoauth2.Source(grantClient, cfg, saved,
		httpxoauth2.WithOnRotate(persist),
		httpxoauth2.WithTokenOptions(countFailures))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = source.Close() }()
	client, err := httpx.NewClient(httpx.WithTokenAuth(apiURL, source), httpx.WithTimeout(10*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()

	// The API answers 401. The source refreshes the grant, persists the
	// rotated refresh token and replays the request once.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, apiURL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = resp.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(resp.StatusCode, saved.RefreshToken, refreshFailures.Load())
	// Output: 200 refresh-2 0
}

func ExampleReacquire() {
	// A local issuer that grants client credentials, and an API that accepts
	// the token it issues. Write failures end these local fixture responses.
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		grantType := r.PostFormValue("grant_type")
		if grantType != "client_credentials" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"service-token","token_type":"Bearer","expires_in":3600}`)
	}))
	defer issuer.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer service-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()
	tokenURL := issuer.URL + "/token"
	apiURL := api.URL
	grantClient, err := httpx.NewClient(httpx.WithTimeout(10 * time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer grantClient.CloseIdleConnections()

	ccfg := &clientcredentials.Config{
		ClientID:     "example-service",
		ClientSecret: "example-secret",
		TokenURL:     tokenURL,
		Scopes:       []string{"inventory.read"},
	}
	// Build a fresh grant from each refresh context, which names grantClient.
	newGrant := func(ctx context.Context) xoauth2.TokenSource {
		grant := ccfg.TokenSource(ctx)
		return grant
	}
	source, err := httpxoauth2.Reacquire(grantClient, newGrant)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = source.Close() }()

	client, err := httpx.NewClient(httpx.WithTokenAuth(apiURL, source), httpx.WithTimeout(10*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, apiURL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = resp.Body.Close()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(resp.StatusCode)
	// Output: 200
}

func ExampleSource_revokedGrant() {
	// An issuer that has revoked the stored refresh token, and an API that
	// rejects the stored access token. Write failures end these local
	// fixture responses.
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token revoked"}`)
	}))
	defer issuer.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer api.Close()
	grantClient, err := httpx.NewClient(httpx.WithTimeout(10 * time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer grantClient.CloseIdleConnections()
	cfg := &xoauth2.Config{ClientID: "example-client", Endpoint: xoauth2.Endpoint{TokenURL: issuer.URL + "/token"}}
	saved := &xoauth2.Token{AccessToken: "access-1", RefreshToken: "refresh-1", Expiry: time.Now().Add(time.Hour)}
	source, err := httpxoauth2.Source(grantClient, cfg, saved)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = source.Close() }()
	client, err := httpx.NewClient(httpx.WithTokenAuth(api.URL, source), httpx.WithTimeout(10*time.Second))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, api.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := client.Do(req)
	if err == nil {
		closeErr := resp.Body.Close()
		fmt.Println("unexpected status:", resp.StatusCode, closeErr)
		return
	}

	// Retrying cannot repair a revoked or expired grant: the user or
	// operator has to authorize the client again.
	var retrieveErr *xoauth2.RetrieveError
	revoked := errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant"
	if revoked {
		fmt.Println("authorize again:", retrieveErr.ErrorCode)
		return
	}
	if errors.Is(err, auth.ErrRefresh) {
		fmt.Println("token refresh failed; retry later")
		return
	}
	fmt.Println(err)
	// Output: authorize again: invalid_grant
}
