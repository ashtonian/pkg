//go:build unit

package oauth2

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	xoauth2 "golang.org/x/oauth2"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	roundTrip, err := f(r)
	return roundTrip, err
}

func TestSourceForcesRefreshAndRetainsRotatedCredential(t *testing.T) {
	calls, rotations := 0, 0
	storageErr := errors.New("private persistence error")
	client, err := httpx.NewClient(httpx.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		err := r.ParseForm()
		if err != nil {
			t.Error(err)
			return nil, err
		}
		want := "refresh-old"
		if calls == 2 {
			want = "refresh-new"
		}
		unexpected := r.Form.Get("refresh_token") != want || r.Form.Get("grant_type") != "refresh_token"
		if unexpected {
			t.Error("refresh grant not using newest credential")
		}
		response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"access-new","refresh_token":"refresh-new","token_type":"Bearer","expires_in":3600}`))}
		return response, nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx := t.Context()
	tok := &xoauth2.Token{AccessToken: "access-old", RefreshToken: "refresh-old", Expiry: time.Now().Add(time.Hour)}
	cfg := &xoauth2.Config{ClientID: "test", Endpoint: xoauth2.Endpoint{TokenURL: "https://auth.example/token", AuthStyle: xoauth2.AuthStyleInParams}}
	source, err := Source(client, cfg, tok, WithOnRotate(func(_ context.Context, token *xoauth2.Token) error {
		rotations++
		if token.RefreshToken != "refresh-new" {
			t.Error("rotation snapshot")
		}
		token.RefreshToken = "mutated callback"
		if rotations == 1 {
			return storageErr
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	token, _, err := source.Token(ctx)
	if err != nil || token != "access-old" || calls != 0 {
		t.Fatal(token, err, calls)
	}
	_, _, err = source.Refresh(ctx, "access-old")
	unexpected := !errors.Is(err, storageErr) || !errors.Is(err, auth.ErrRefresh) || strings.Contains(err.Error(), "private")
	if unexpected {
		t.Fatal(err)
	}
	token, _, err = source.Token(ctx)
	if err != nil || token != "access-new" || calls != 1 || rotations != 1 {
		t.Fatal(token, err, calls, rotations)
	}
	_, _, err = source.Refresh(ctx, "access-new")
	if err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	if tok.AccessToken != "access-old" || tok.RefreshToken != "refresh-old" {
		t.Fatal("mutated caller token")
	}
}

// A nil option is a callback the caller does not have, and every
// WithTokenOptions reaches the token source.
func TestSourceOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 7 * time.Second
		var allowed time.Duration
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			deadline, _ := r.Context().Deadline()
			allowed = time.Until(deadline)
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"access-new","token_type":"Bearer","expires_in":3600}`))}
			return response, nil
		})}
		tok := &xoauth2.Token{AccessToken: "access-old", RefreshToken: "refresh", Expiry: time.Now().Add(time.Minute)}
		cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: "https://auth.example/token", AuthStyle: xoauth2.AuthStyleInParams}}
		refreshes := 0
		source, err := Source(client, cfg, tok, nil,
			WithTokenOptions(auth.WithOnRefresh(func(context.Context, error) { refreshes++ })),
			WithOnRotate(nil),
			WithTokenOptions(auth.WithRefreshTimeout(timeout)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = source.Close() }()
		time.Sleep(2 * time.Minute)
		token, _, err := source.Token(t.Context())
		if err != nil || token != "access-new" || refreshes != 1 || allowed != timeout {
			t.Fatalf("token %q, %v after %d observed refreshes of at most %s; want access-new after 1 of %s", token, err, refreshes, allowed, timeout)
		}
	})
}

// While a failed refresh holds off the next one, the caller gets that failure
// and the issuer no request.
func TestAFailedRefreshHoldsOffTheNextTokenRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requests := 0
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			requests++
			response := &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`))}
			return response, nil
		})}
		tok := &xoauth2.Token{AccessToken: "access-old", RefreshToken: "refresh", Expiry: time.Now().Add(-time.Minute)}
		cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: "https://auth.example/token", AuthStyle: xoauth2.AuthStyleInParams}}
		source, err := Source(client, cfg, tok, WithTokenOptions(
			auth.WithRefreshBackoff(time.Minute, time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = source.Close() }()
		calls := []struct {
			after    time.Duration
			requests int
		}{{0, 1}, {59 * time.Second, 1}, {time.Second, 2}}
		for _, call := range calls {
			time.Sleep(call.after)
			_, _, err = source.Token(t.Context())
			var refused *xoauth2.RetrieveError
			if !errors.As(err, &refused) || !errors.Is(err, auth.ErrRefresh) {
				t.Errorf("Token = %v, want the issuer's refusal", err)
			}
			if requests != call.requests {
				t.Errorf("%d token requests %s later, want %d", requests, call.after, call.requests)
			}
		}
	})
}

// An early refresh that fails leaves the token that is still valid in use, and
// its failure is the caller's once that token has expired.
func TestAGrantRevokedDuringAnEarlyRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`))}
			return response, nil
		})}
		revoked := func(err error) {
			var refused *xoauth2.RetrieveError
			if !errors.As(err, &refused) || refused.ErrorCode != "invalid_grant" {
				t.Fatalf("no invalid_grant RetrieveError in %v", err)
			}
		}
		cfg := &xoauth2.Config{Endpoint: xoauth2.Endpoint{TokenURL: "https://auth.example/token", AuthStyle: xoauth2.AuthStyleInParams}}
		tok := &xoauth2.Token{AccessToken: "old", RefreshToken: "revoked", Expiry: time.Now().Add(time.Minute)}
		var observed error
		source, err := Source(client, cfg, tok, WithTokenOptions(auth.WithOnRefresh(func(_ context.Context, err error) { observed = err })))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = source.Close() }()
		time.Sleep(59 * time.Second)
		token, _, err := source.Token(t.Context())
		if err != nil || token != tok.AccessToken {
			t.Fatalf("early refresh lost the usable token, err = %v", err)
		}
		revoked(observed)
		time.Sleep(time.Second)
		token, _, err = source.Token(t.Context())
		if token != "" || !errors.Is(err, auth.ErrRefresh) {
			t.Fatalf("expired grant yielded a token or lost its error: %v", err)
		}
		revoked(err)
	})
}

type grantFunc func() (*xoauth2.Token, error)

func (f grantFunc) Token() (*xoauth2.Token, error) {
	token, err := f()
	return token, err
}

func TestReacquireRebuildsGrantWithCurrentContext(t *testing.T) {
	type key struct{}
	values := []string{}
	grantClient := &http.Client{}
	source, err := Reacquire(grantClient, func(ctx context.Context) xoauth2.TokenSource {
		values = append(values, ctx.Value(key{}).(string))
		named := ctx.Value(xoauth2.HTTPClient)
		if named != grantClient {
			t.Error("grant context does not name the grant client")
		}
		source := grantFunc(func() (*xoauth2.Token, error) {
			token := &xoauth2.Token{AccessToken: ctx.Value(key{}).(string)}
			return token, nil
		})
		return source
	})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	ctx := context.WithValue(t.Context(), key{}, "first")
	token, _, err := source.Token(ctx)
	if err != nil || token != "first" {
		t.Fatal(token, err)
	}
	ctx = context.WithValue(t.Context(), key{}, "second")
	token, _, err = source.Refresh(ctx, "first")
	if err != nil || token != "second" {
		t.Fatal(token, err)
	}
	if len(values) != 2 {
		t.Fatal(values)
	}
}

func TestInvalidSourceConfiguration(t *testing.T) {
	grantClient := &http.Client{}
	cfg := &xoauth2.Config{}
	tok := &xoauth2.Token{RefreshToken: "refresh"}
	newGrant := func(context.Context) xoauth2.TokenSource { return nil }
	for _, tc := range []struct {
		name string
		new  func() error
	}{
		{"Source without a grant client", func() error {
			_, err := Source(nil, cfg, tok)
			return err
		}},
		{"Source without config or token", func() error {
			_, err := Source(grantClient, nil, nil)
			return err
		}},
		{"Reacquire without a grant client", func() error {
			_, err := Reacquire(nil, newGrant)
			return err
		}},
		{"Reacquire without a factory", func() error {
			_, err := Reacquire(grantClient, nil)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.new()
			if !errors.Is(err, httpx.ErrInvalidConfig) {
				t.Fatal(err)
			}
		})
	}
}
