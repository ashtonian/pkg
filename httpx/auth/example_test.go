package auth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
)

func ExampleNew() {
	echo := func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "auth=%q", r.Header.Get("Authorization"))
	}
	api := httptest.NewServer(http.HandlerFunc(echo))
	defer api.Close()
	other := httptest.NewServer(http.HandlerFunc(echo))
	defer other.Close()

	// The token is bound to the api server's origin only.
	transport, err := auth.New(
		api.Client().Transport,
		auth.Binding{URL: api.URL, Provider: auth.NewBearer("my-secret-token")},
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, u := range []string{api.URL, other.URL} {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			fmt.Println(err)
			return
		}
		var resp *http.Response
		resp, err = client.Do(req)
		if err != nil {
			fmt.Println(err)
			return
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		closeErr := resp.Body.Close()
		if readErr != nil {
			fmt.Println(readErr)
			return
		}
		if closeErr != nil {
			fmt.Println(closeErr)
			return
		}
		if resp.StatusCode != http.StatusOK {
			fmt.Println("unexpected status:", resp.Status)
			return
		}
		fmt.Println(string(body))
	}

	// Output:
	// auth="Bearer my-secret-token"
	// auth=""
}

// A 401 refreshes the token through the callback and replays the request
// once with the new token.
func ExampleNewTokenSource() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer fresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, "authorized")
	}))
	defer server.Close()
	originURL := server.URL
	initialToken := "stale-token"
	var expiresAt time.Time // Unknown: refresh only when the server rejects the token.
	// refresh stands for the application's own acquisition and persistence.
	refresh := func(ctx context.Context) (string, time.Time, error) {
		return "fresh-token", time.Time{}, nil
	}

	run := func(ctx context.Context) (err error) {
		source, err := auth.NewTokenSource(initialToken, expiresAt, refresh,
			auth.WithRefreshMargin(30*time.Second),
			auth.WithRefreshTimeout(10*time.Second),
		)
		if err != nil {
			return err
		}
		client, err := httpx.NewClient(httpx.WithTokenAuth(originURL, source))
		if err != nil {
			err = errors.Join(err, source.Close())
			return err
		}
		// Defers run in reverse: the source closes before the connections.
		defer client.CloseIdleConnections()
		defer func() { err = errors.Join(err, source.Close()) }()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, originURL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("HTTP %d: %s\n", resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: HTTP 200: authorized
}
