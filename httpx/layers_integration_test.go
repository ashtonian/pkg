//go:build integration

package httpx

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/credname"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/logging"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
)

func TestAuthDoesNotApplyCredentialsToAnOverriddenAuthority(t *testing.T) {
	for _, provider := range []auth.Provider{
		auth.NewBearer("secret"),
		auth.NewBasic("user", "secret"),
		auth.NewAPIKey("secret"),
		auth.NewQueryParam("token", "secret"),
	} {
		origin := newCredentialRecorder(t, ok)
		client := httpxtest.Must(NewClient(WithAuth(origin.srv.URL, provider)))
		t.Cleanup(client.CloseIdleConnections)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.srv.URL, nil)
		req.Host = "unbound.example"
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		seen := origin.requests()
		if len(seen) != 1 || seen[0].authorization != "" || seen[0].apiKey != "" || seen[0].queryToken != "" {
			t.Fatalf("provider %T leaked to overridden authority: %+v", provider, seen)
		}
	}
}

// credentialRecorder is an origin server that records the credential-bearing
// parts of every request it receives.
type credentialRecorder struct {
	srv *httptest.Server

	mu   sync.Mutex
	seen []seenRequest
}

type seenRequest struct {
	path          string
	authorization string
	apiKey        string
	queryToken    string
}

func newCredentialRecorder(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *credentialRecorder {
	t.Helper()
	rec := &credentialRecorder{}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.seen = append(rec.seen, seenRequest{
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("X-Api-Key"),
			queryToken:    r.URL.Query().Get("token"),
		})
		rec.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(rec.srv.Close)
	return rec
}

func (r *credentialRecorder) requests() []seenRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	requests := append([]seenRequest(nil), r.seen...)
	return requests
}

func ok(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func TestAuthCredentialsStayOnTheirOrigin(t *testing.T) {
	providers := []struct {
		name     string
		provider auth.Provider
		leaked   func(seenRequest) bool
	}{
		{"bearer", auth.NewBearer("secret"), func(s seenRequest) bool {
			matched := s.authorization != ""
			return matched
		}},
		{"basic", auth.NewBasic("user", "secret"), func(s seenRequest) bool {
			matched := s.authorization != ""
			return matched
		}},
		{"api key", auth.NewAPIKey("secret"), func(s seenRequest) bool {
			matched := s.apiKey != ""
			return matched
		}},
		{"query param", auth.NewQueryParam("token", "secret"), func(s seenRequest) bool {
			matched := s.queryToken != ""
			return matched
		}},
	}

	for _, p := range providers {
		t.Run(p.name+"/cross-origin redirect", func(t *testing.T) {
			other := newCredentialRecorder(t, ok)
			bound := newCredentialRecorder(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.srv.URL+"/landing", http.StatusFound)
			})

			client := httpxtest.Must(NewClient(WithAuth(bound.srv.URL, p.provider)))
			resp, err := client.Do(httpxtest.NewGet(t, bound.srv.URL+"/start"))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			got := bound.requests()
			if len(got) != 1 || !p.leaked(got[0]) {
				t.Fatalf("bound origin should receive the credential once, got %+v", got)
			}
			for _, s := range other.requests() {
				if p.leaked(s) {
					t.Fatalf("credential forwarded to another origin: %+v", s)
				}
			}
			requests := other.requests()
			if len(requests) != 1 {
				t.Fatalf("redirect target should be reached once, got %d", len(other.requests()))
			}
		})

		t.Run(p.name+"/same-origin redirect", func(t *testing.T) {
			srv := newCredentialRecorder(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					http.Redirect(w, r, "/landing", http.StatusFound)
					return
				}
				w.WriteHeader(http.StatusOK)
			})

			client := httpxtest.Must(NewClient(WithAuth(srv.srv.URL, p.provider)))
			resp, err := client.Do(httpxtest.NewGet(t, srv.srv.URL+"/start"))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			got := srv.requests()
			if len(got) != 2 || !p.leaked(got[0]) || !p.leaked(got[1]) {
				t.Fatalf("both same-origin hops should carry the credential, got %+v", got)
			}
		})

		t.Run(p.name+"/unbound origin", func(t *testing.T) {
			bound := newCredentialRecorder(t, ok)
			other := newCredentialRecorder(t, ok)

			client := httpxtest.Must(NewClient(WithAuth(bound.srv.URL, p.provider)))
			resp, err := client.Do(httpxtest.NewGet(t, other.srv.URL+"/direct"))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()

			s := other.requests()
			if len(s) != 1 || p.leaked(s[0]) {
				t.Fatalf("unbound origin must not receive the credential, got %+v", s)
			}
		})
	}
}

func TestAuthBindsEachOriginToItsOwnProvider(t *testing.T) {
	a := newCredentialRecorder(t, ok)
	b := newCredentialRecorder(t, ok)

	client := httpxtest.Must(NewClient(
		WithAuth(a.srv.URL, auth.NewBearer("token-a")),
		WithAuth(b.srv.URL, auth.NewBearer("token-b")),
	))
	for _, u := range []string{a.srv.URL, b.srv.URL} {
		resp, err := client.Do(httpxtest.NewGet(t, u))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}

	got := a.requests()[0].authorization
	if got != "Bearer token-a" {
		t.Errorf("origin a got %q", got)
	}
	got = b.requests()[0].authorization
	if got != "Bearer token-b" {
		t.Errorf("origin b got %q", got)
	}
}

func TestCachePartitionsNonCanonicalWireAuthorization(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	tr := httpxtest.Must(cache.New(base, nil))
	defer httpxtest.Close(t, tr)
	client := &http.Client{Transport: tr}
	for _, identity := range []string{"Bearer A", "Bearer B", "Bearer A"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		req.Header["authorization"] = []string{identity}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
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

func cachingClient(t *testing.T, store cache.Store, opts ...Option) *http.Client {
	t.Helper()
	lifecycle := &Lifecycle{}
	t.Cleanup(func() { _ = lifecycle.Close() })
	client := httpxtest.Must(NewClient(append(opts, WithCache(store), WithLifecycle(lifecycle))...))
	return client
}

// fetch GETs target and returns the body and whether the cache answered.
func fetch(t *testing.T, client *http.Client, target string, header http.Header) (string, bool) {
	t.Helper()
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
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
	names := slices.Concat(credname.Headers[:], []string{"X-Tenant-Token", "X-Acme-Api-Key", "X-Session-Id"})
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
	for _, name := range []string{retry.IdempotencyKeyHeader, "X-Request-Id", "Traceparent"} {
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
		provider func(key, header string) auth.Provider
	}{
		{"named like a credential", "X-Custom-Key", func(key, header string) auth.Provider {
			provider := auth.NewAPIKeyWithHeader(key, header)
			return provider
		}},
		{"any name", "X-Acme-Caller", func(key, header string) auth.Provider {
			provider := auth.NewAPIKeyWithHeader(key, header)
			return provider
		}},
		{"in a chain", "X-Acme-Caller", func(key, header string) auth.Provider {
			provider := auth.NewChain(auth.NewBasic("shared", "pw"), auth.NewAPIKeyWithHeader(key, header))
			return provider
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := echoOrigin(t, tt.header)
			store := httpxtest.Must(cache.NewMemory())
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

// The key a store holds hides what a query parameter provider sends, whatever
// the parameter's name.
func TestClientCacheKeyHidesAQueryParamProvidersValue(t *testing.T) {
	srv := echoOrigin(t, "X-Unused")
	store := &keyLog{Store: httpxtest.Must(cache.NewMemory())}
	client := cachingClient(t, store, WithAuth(srv.URL, auth.NewChain(auth.NewQueryParam("caller", "s3cret"))))
	fetch(t, client, srv.URL, nil)
	_, hit := fetch(t, client, srv.URL, nil)
	if !hit || len(store.keys) == 0 {
		t.Fatalf("hit %v with %d keys stored", hit, len(store.keys))
	}
	for _, key := range store.keys {
		if strings.Contains(key, "s3cret") || !strings.Contains(key, "caller=[REDACTED]") {
			t.Errorf("key %q shows the provider's credential", key)
		}
	}
}

// keyLog keeps the keys given to Set.
type keyLog struct {
	cache.Store
	keys []string
}

func (s *keyLog) Set(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
	s.keys = append(s.keys, key)
	err := s.Store.Set(ctx, key, value, ttl)
	return err
}

// A request for the encoded body neither takes a decoded one from the cache nor
// leaves an encoded one there.
func TestWithoutDecodingPassesTheCacheBy(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, _ = io.WriteString(compressed, "plain")
		_ = compressed.Close()
	}))
	defer srv.Close()
	client := cachingClient(t, httpxtest.Must(cache.NewMemory()), WithCompression())
	get := func(ctx context.Context) (string, string) {
		t.Helper()
		req := httpxtest.Must(http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil))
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
		coding := resp.Header.Get("Content-Encoding")
		return text, coding
	}
	encoded := compress.WithoutDecoding(t.Context())
	for i, ctx := range []context.Context{encoded, t.Context(), encoded, t.Context()} {
		body, coding := get(ctx)
		if ctx == encoded {
			if coding != "gzip" || body == "plain" {
				t.Errorf("request %d: %q with Content-Encoding %q, want the gzip bytes", i+1, body, coding)
			}
			continue
		}
		if coding != "" || body != "plain" {
			t.Errorf("request %d: %q with Content-Encoding %q, want the decoded body", i+1, body, coding)
		}
	}
	n := requests.Load()
	if n != 3 {
		t.Errorf("%d origin requests, want 3: the last is served from the cache", n)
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
	store := httpxtest.Must(cache.NewMemory())
	first, second := cachingClient(t, store), cachingClient(t, store)
	first.Jar, second.Jar = httpxtest.Must(cookiejar.New(nil)), httpxtest.Must(cookiejar.New(nil))

	fetch(t, first, srv.URL, nil)
	body, hit := fetch(t, second, srv.URL, nil)

	if body != "page" || !hit {
		t.Fatalf("the second user received %q, hit %v; want the stored response", body, hit)
	}
	origin := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)).URL
	cookies := first.Jar.Cookies(origin)
	if len(cookies) != 1 {
		t.Errorf("the first user's jar holds %v, want its session cookie", cookies)
	}
	cookies = second.Jar.Cookies(origin)
	if len(cookies) != 0 {
		t.Errorf("the second user's jar holds %v", cookies)
	}
}

const negotiationPayload = "negotiated payload"

// negotiationOrigin answers in gzip when the request accepts it and in
// identity otherwise, and reports each Accept-Encoding it receives.
func negotiationOrigin(t *testing.T) (*httptest.Server, <-chan string) {
	t.Helper()
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := r.Header.Get("Accept-Encoding")
		seen <- accept
		if !strings.Contains(accept, "gzip") {
			_, _ = io.WriteString(w, negotiationPayload)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = io.WriteString(gz, negotiationPayload)
		_ = gz.Close()
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// A client without httpx's compression layer keeps net/http's transparent
// gzip, whichever builder made its base transport.
func TestTransparentGzipWithoutCompressionLayer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func() (*http.Client, error)
	}{
		{"NewClient", func() (*http.Client, error) {
			client, err := NewClient(WithRetry())
			return client, err
		}},
		{"transport.New", func() (*http.Client, error) {
			base, err := transport.New()
			if err != nil {
				return nil, err
			}
			client := &http.Client{Transport: base, Timeout: 5 * time.Second}
			return client, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := negotiationOrigin(t)
			client := httpxtest.Must(tc.build())
			defer client.CloseIdleConnections()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			accept := <-seen
			unexpected := accept != "gzip" || string(body) != negotiationPayload || !resp.Uncompressed
			if unexpected {
				t.Fatalf("Accept-Encoding %q, body %q, uncompressed %t", accept, body, resp.Uncompressed)
			}
		})
	}
}

// With the compression layer present, the origin sees only that layer's
// decision, even over a base that negotiates gzip on its own.
func TestCompressionLayerOwnsNegotiation(t *testing.T) {
	bases := []struct {
		name string
		opts func() []Option
	}{
		{"NewClient base", func() []Option { return nil }},
		{"net/http default transport", func() []Option {
			base := http.DefaultTransport.(*http.Transport).Clone()
			opts := []Option{WithTransport(base)}
			return opts
		}},
	}
	cases := []struct {
		name   string
		opts   []compress.Option
		method string
		header http.Header
		want   string
	}{
		{"advertised list", []compress.Option{compress.WithEncodings("gzip", "deflate")}, http.MethodGet, nil, "gzip, deflate"},
		{"empty list asks for identity", []compress.Option{compress.WithEncodings()}, http.MethodGet, nil, "identity"},
		{"caller's own value", nil, http.MethodGet, http.Header{"Accept-Encoding": {"deflate"}}, "deflate"},
		{"caller's own value under a non-canonical key", nil, http.MethodGet, http.Header{"accept-encoding": {"deflate"}}, "deflate"},
		{"HEAD", nil, http.MethodHead, nil, ""},
		{"Range", nil, http.MethodGet, http.Header{"Range": {"bytes=0-3"}}, ""},
		{"Range under a non-canonical key", nil, http.MethodGet, http.Header{"range": {"bytes=0-3"}}, ""},
	}
	for _, base := range bases {
		for _, tc := range cases {
			t.Run(base.name+"/"+tc.name, func(t *testing.T) {
				srv, seen := negotiationOrigin(t)
				opts := append(base.opts(), WithCompression(tc.opts...))
				client := httpxtest.Must(NewClient(opts...))
				defer client.CloseIdleConnections()
				req, _ := http.NewRequestWithContext(t.Context(), tc.method, srv.URL, nil)
				maps.Copy(req.Header, tc.header)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Fatal(closeErr)
				}
				accept := <-seen
				if accept != tc.want {
					t.Fatalf("origin saw Accept-Encoding %q, want %q", accept, tc.want)
				}
			})
		}
	}
}

func TestLoggingTransportThroughClient(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"})
		_, _ = io.WriteString(w, "hello")
	}))
	defer server.Close()

	hook := &httpxtest.LogRecorder{}
	client := httpxtest.Must(NewClient(
		WithAuth(server.URL, auth.NewBearer("secret")),
		WithLogging(hook),
	))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/?access_token=abc", nil)
	req.Header.Set("Cookie", "session=abc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	unexpected := gotAuth != "Bearer secret" || string(body) != "hello" || resp.Header.Get("Set-Cookie") == ""
	if unexpected {
		t.Fatalf("the wire exchange must be unaffected: auth=%q body=%q", gotAuth, body)
	}
	unexpected = hook.Req.Header.Get("Cookie") != logging.Redacted || hook.Req.URL.Query().Get("access_token") != logging.Redacted
	if unexpected {
		t.Errorf("request snapshot not redacted: %v %s", hook.Req.Header, hook.Req.URL)
	}
	setCookie := hook.Resp.Header.Get("Set-Cookie")
	if setCookie != logging.Redacted {
		t.Errorf("response snapshot not redacted: %v", hook.Resp.Header)
	}
}

// No vendor's credential header or query parameter reaches the hook in clear,
// on the request, on the response or in the error of a failed one.
func TestLoggingRedactsCredentialNamesThroughClient(t *testing.T) {
	headers := []string{
		"Api-Key", "X-Goog-Api-Key", "Private-Token", "X-Vault-Token", "X-Gitlab-Token", "X-Auth-Key",
		"X-Upstream-Authorization", "X-Session-Id", "X-Client-Secret", "X-Signature",
	}
	const query = "/?auth=CLEAR&jwt=CLEAR&session=CLEAR&sessionid=CLEAR&assertion=CLEAR&id=42"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range headers {
			got := r.Header.Get(name)
			if got != "CLEAR" {
				t.Errorf("the origin received %s = %q, want it unchanged", name, got)
			}
		}
		uri := r.URL.RequestURI()
		if uri != query {
			t.Errorf("the origin received %s, want %s", uri, query)
		}
		w.Header().Set("X-Next-Session-Token", "CLEAR")
	}))
	defer server.Close()

	var entries []logging.Entry
	client := httpxtest.Must(NewClient(
		WithTimeout(5*time.Second),
		WithLogging(&logging.StructuredHook{LogFunc: func(e logging.Entry) { entries = append(entries, e) }}),
	))
	defer client.CloseIdleConnections()

	for _, target := range []string{server.URL, "http://127.0.0.1:1"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range headers {
			req.Header.Set(name, "CLEAR")
		}
		resp, err := client.Do(req)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		reachable := target == server.URL
		if reachable != (err == nil) {
			t.Fatalf("GET %s: %v", target, err)
		}
	}

	if len(entries) != 4 {
		t.Fatalf("got %d entries, want a request and a response entry for each target", len(entries))
	}
	for _, e := range entries {
		if strings.Contains(e.URL, "CLEAR") || strings.Contains(e.Error, "CLEAR") {
			t.Errorf("%s entry logs a credential query parameter: url=%s error=%s", e.Type, e.URL, e.Error)
		}
		if !strings.Contains(e.URL, "id=42") {
			t.Errorf("%s entry hides an ordinary query parameter: %s", e.Type, e.URL)
		}
		for name, value := range e.Headers {
			if strings.Contains(value, "CLEAR") {
				t.Errorf("%s entry logs header %s in clear", e.Type, name)
			}
		}
	}
}

func TestLoggingTransportReportsDialErrors(t *testing.T) {
	hook := &httpxtest.LogRecorder{}
	client := httpxtest.Must(NewClient(WithLogging(hook), WithTimeout(time.Second)))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if resp != nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}
	if err == nil {
		t.Fatal("expected a dial error")
	}
	if hook.Resp != nil || hook.Err == nil {
		t.Fatalf("hook should see the error and no response, got resp=%v err=%v", hook.Resp, hook.Err)
	}
}

func TestTokenClientCacheAndRedirects(t *testing.T) {
	var calls, refreshes atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		if authorization != "" {
			t.Error("redirect leaked token")
		}
		w.WriteHeader(401)
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer new" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = io.WriteString(w, "accepted")
	}))
	defer server.Close()
	source, err := auth.NewTokenSource("old", time.Time{}, func(context.Context) (string, time.Time, error) { refreshes.Add(1); return "new", time.Time{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer httpxtest.Close(t, source)
	store, err := cache.NewMemory()
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(WithTokenAuth(server.URL, source), WithCache(store))
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	for _, layer := range TransportStack(client) {
		caching, transportOK := layer.(*cache.Transport)
		if transportOK {
			defer httpxtest.Close(t, caching)
		}
	}
	for range 2 {
		req, requestErr := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/items", nil)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if readErr != nil || closeErr != nil || resp.StatusCode != http.StatusOK || string(body) != "accepted" {
			t.Fatal(resp.StatusCode, string(body), readErr, closeErr)
		}
	}
	unexpected := calls.Load() != 2 || refreshes.Load() != 1 || store.Len() != 1
	if unexpected {
		t.Fatalf("calls=%d refreshes=%d entries=%d", calls.Load(), refreshes.Load(), store.Len())
	}
	resp, err := client.Do(httpxtest.NewGet(t, server.URL+"/redirect"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	unexpected = resp.StatusCode != 401 || refreshes.Load() != 1
	if unexpected {
		t.Fatalf("foreign 401 triggered refresh: %d %d", resp.StatusCode, refreshes.Load())
	}
}
