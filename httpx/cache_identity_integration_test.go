//go:build integration

package httpx

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
)

func TestCachePartitionsNonCanonicalWireAuthorization(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		fmt.Fprint(w, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	tr := must(NewCacheTransport(base, nil))
	defer tr.Close()
	client := &http.Client{Transport: tr}
	for _, identity := range []string{"Bearer A", "Bearer B", "Bearer A"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
		req.Header["authorization"] = []string{identity}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != identity {
			t.Fatalf("request %q received %q: %v", identity, body, err)
		}
	}
	callCount := calls.Load()
	if callCount != 2 {
		t.Fatalf("origin calls=%d, want one per identity", calls.Load())
	}
}

// echoOrigin answers every request with the value of header and allows a
// minute's reuse.
func echoOrigin(t *testing.T, header string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = io.WriteString(w, r.Header.Get(header))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func cachingClient(t *testing.T, store CacheStore, opts ...Option) *http.Client {
	t.Helper()
	lifecycle := &Lifecycle{}
	t.Cleanup(func() { _ = lifecycle.Close() })
	client := must(NewClient(append(opts, WithCache(store), WithLifecycle(lifecycle))...))
	return client
}

// fetch GETs target and returns the body and whether the cache answered.
func fetch(t *testing.T, client *http.Client, target string, header http.Header) (string, bool) {
	t.Helper()
	req := must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
	req.Header = header.Clone()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	hit := resp.Header.Get("Cache-Status") == "httpx; hit"
	return text, hit
}

func TestCacheSeparatesCredentialHeaders(t *testing.T) {
	names := slices.Concat(credentialHeaders[:], []string{"X-Tenant-Token", "X-Acme-Api-Key", "X-Session-Id"})
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			srv := echoOrigin(t, name)
			client := cachingClient(t, nil)
			for _, want := range []struct {
				value string
				hit   bool
			}{{"key=one", false}, {"key=two", false}, {"key=one", true}} {
				body, hit := fetch(t, client, srv.URL, http.Header{name: {want.value}})
				if body != want.value || hit != want.hit {
					t.Fatalf("%s: %s received %q, hit %v; want hit %v", name, want.value, body, hit, want.hit)
				}
			}
		})
	}
}

func TestCacheSharesAcrossOtherHeaders(t *testing.T) {
	for _, name := range []string{IdempotencyKeyHeader, "X-Request-Id", "Traceparent"} {
		t.Run(name, func(t *testing.T) {
			srv := echoOrigin(t, name)
			client := cachingClient(t, nil)
			fetch(t, client, srv.URL, http.Header{name: {"one"}})
			body, hit := fetch(t, client, srv.URL, http.Header{name: {"two"}})
			if body != "one" || !hit {
				t.Fatalf("received %q, hit %v; want the stored response", body, hit)
			}
		})
	}
}

// Clients that share a store stay apart by the header their API key provider
// sends, although nothing in X-Acme-Caller's name says credential.
func TestClientCacheSeparatesAPIKeyProviders(t *testing.T) {
	tests := []struct {
		name     string
		header   string
		provider func(key, header string) AuthProvider
	}{
		{"named like a credential", "X-Custom-Key", func(key, header string) AuthProvider {
			provider := NewAPIKeyProviderWithHeader(key, header)
			return provider
		}},
		{"any name", "X-Acme-Caller", func(key, header string) AuthProvider {
			provider := NewAPIKeyProviderWithHeader(key, header)
			return provider
		}},
		{"in a chain", "X-Acme-Caller", func(key, header string) AuthProvider {
			provider := NewChainAuthProvider(NewBasicAuthProvider("shared", "pw"), NewAPIKeyProviderWithHeader(key, header))
			return provider
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := echoOrigin(t, tt.header)
			store := must(NewMemoryCache())
			first := cachingClient(t, store, WithAuth(srv.URL, tt.provider("one", tt.header)))
			second := cachingClient(t, store, WithAuth(srv.URL, tt.provider("two", tt.header)))
			fetch(t, first, srv.URL, nil)

			body, hit := fetch(t, second, srv.URL, nil)
			if body != "two" || hit {
				t.Errorf("the second key received %q, hit %v", body, hit)
			}
			body, hit = fetch(t, first, srv.URL, nil)
			if body != "one" || !hit {
				t.Errorf("the first key received %q, hit %v; want its stored response", body, hit)
			}
		})
	}
}

// Two users of one store: the second is served the first's stored response,
// and its jar stays empty.
func TestCacheKeepsSetCookieFromOtherJars(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "first-caller"})
		_, _ = io.WriteString(w, "page")
	}))
	defer srv.Close()
	store := must(NewMemoryCache())
	first, second := cachingClient(t, store), cachingClient(t, store)
	first.Jar, second.Jar = must(cookiejar.New(nil)), must(cookiejar.New(nil))

	fetch(t, first, srv.URL, nil)
	body, hit := fetch(t, second, srv.URL, nil)

	if body != "page" || !hit {
		t.Fatalf("the second user received %q, hit %v; want the stored response", body, hit)
	}
	origin := must(http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)).URL
	cookies := first.Jar.Cookies(origin)
	if len(cookies) != 1 {
		t.Errorf("the first user's jar holds %v, want its session cookie", cookies)
	}
	cookies = second.Jar.Cookies(origin)
	if len(cookies) != 0 {
		t.Errorf("the second user's jar holds %v", cookies)
	}
}
