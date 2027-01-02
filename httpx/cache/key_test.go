//go:build unit

package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// sendItems sends a request without a body through rt, closes the response and
// returns its headers.
func sendItems(t *testing.T, rt http.RoundTripper, method string, header http.Header) http.Header {
	t.Helper()
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), method, httpxtest.ItemsURL, nil))
	maps.Copy(req.Header, header)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp.Header
}

// A write invalidates what its caller read, although it carries credentials
// the read did not, and leaves another caller's entry alone.
func TestCacheInvalidationReachesTheCallersReads(t *testing.T) {
	tests := []struct {
		name  string
		read  http.Header
		write http.Header
		other http.Header
	}{
		{
			name:  "api key on both",
			read:  http.Header{"X-Api-Key": {"one"}},
			write: http.Header{"X-Api-Key": {"one"}},
			other: http.Header{"X-Api-Key": {"two"}},
		},
		{
			name:  "csrf token on the write, session in the cookie",
			read:  http.Header{"Cookie": {"sid=one"}},
			write: http.Header{"Cookie": {"sid=one"}, "X-Csrf-Token": {"t"}},
			other: http.Header{"Cookie": {"sid=two"}},
		},
		{
			name:  "csrf token on the write, session in a header",
			read:  http.Header{"X-Session-Id": {"one"}},
			write: http.Header{"X-Session-Id": {"one"}, "X-Csrf-Token": {"t"}},
			other: http.Header{"X-Session-Id": {"two"}},
		},
		{
			name:  "public read, signed write",
			read:  http.Header{},
			write: http.Header{"X-Api-Key": {"one"}, "X-Signature": {"s"}},
			other: http.Header{"X-Api-Key": {"two"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(_ int, _ *http.Request) *http.Response {
				response := httpxtest.Reply(http.StatusOK, "b", "Cache-Control", "max-age=60")
				return response
			}}
			ct := newCache(t, o)
			sendItems(t, ct, http.MethodGet, tt.read)
			sendItems(t, ct, http.MethodGet, tt.other)

			sendItems(t, ct, http.MethodPost, tt.write)

			got := sendItems(t, ct, http.MethodGet, tt.read).Get("Cache-Status")
			if got != "httpx; fwd=miss; stored" {
				t.Errorf("the caller's read after its write: Cache-Status = %q, want a miss", got)
			}
			got = sendItems(t, ct, http.MethodGet, tt.other).Get("Cache-Status")
			if got != "httpx; hit" {
				t.Errorf("another caller's read: Cache-Status = %q, want a hit", got)
			}
		})
	}
}

// Each caller whose request reaches the origin receives the cookie it sets,
// and nobody else does.
func TestCacheSetCookieFollowsTheOriginRequest(t *testing.T) {
	respond := func(_ int, r *http.Request) *http.Response {
		validator := r.Header.Get("If-None-Match")
		if validator == "" {
			response := httpxtest.Reply(http.StatusOK, "b", "Cache-Control", "max-age=10", "ETag", `"e"`, "Set-Cookie", "sid=first")
			return response
		}
		response := httpxtest.Reply(http.StatusNotModified, "", "Cache-Control", "max-age=10", "ETag", `"e"`, "Set-Cookie", "sid=second")
		return response
	}
	type step struct {
		name string
		wait time.Duration
		want string
	}
	tests := []struct {
		name  string
		opts  []Option
		steps []step
	}{
		{"by default", nil, []step{
			{"miss", 0, "sid=first"},
			{"hit", 0, ""},
			{"validated", 11 * time.Second, "sid=second"},
			{"hit after the 304", 0, ""},
		}},
		{"with replay", []Option{WithSetCookieReplay()}, []step{
			{"miss", 0, "sid=first"},
			{"hit", 0, "sid=first"},
			{"validated", 11 * time.Second, "sid=second"},
			{"hit after the 304", 0, "sid=second"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ct := newCache(t, &httpxtest.Upstream{Respond: respond}, tt.opts...)
				for _, s := range tt.steps {
					time.Sleep(s.wait)
					got := sendItems(t, ct, http.MethodGet, nil).Get("Set-Cookie")
					if got != s.want {
						t.Errorf("%s: Set-Cookie = %q, want %q", s.name, got, s.want)
					}
				}
			})
		})
	}
}

// Transports that share a store: neither storing nor serving lets a cookie
// through unless both replay cookies.
func TestCacheSetCookieInASharedStore(t *testing.T) {
	replay := []Option{WithSetCookieReplay()}
	tests := []struct {
		name    string
		storing []Option
		serving []Option
		want    string
	}{
		{"stored without the cookie", nil, replay, ""},
		{"stored cookie not served", replay, nil, ""},
		{"both replay", replay, replay, "sid=first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := httpxtest.Must(NewMemory())
			o := &httpxtest.Upstream{Respond: func(_ int, _ *http.Request) *http.Response {
				response := httpxtest.Reply(http.StatusOK, "b", "Cache-Control", "max-age=60", "Set-Cookie", "sid=first")
				return response
			}}
			storing := httpxtest.Must(New(o, store, tt.storing...))
			t.Cleanup(func() { _ = storing.Close() })
			serving := httpxtest.Must(New(o, store, tt.serving...))
			t.Cleanup(func() { _ = serving.Close() })
			sendItems(t, storing, http.MethodGet, nil)

			h := sendItems(t, serving, http.MethodGet, nil)

			status, cookie := h.Get("Cache-Status"), h.Get("Set-Cookie")
			if status != "httpx; hit" || cookie != tt.want {
				t.Errorf("Cache-Status = %q, Set-Cookie = %q, want a hit with cookie %q", status, cookie, tt.want)
			}
		})
	}
}

// versionedOrigin serves the current version of every document and moves to
// the next one on each unsafe request, so a reread shows whether the cache
// served what an earlier write replaced.
func versionedOrigin(location string) *httpxtest.Upstream {
	var version atomic.Int64
	version.Store(1)
	p := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
		if r.Method != http.MethodGet {
			version.Add(1)
			if location != "" {
				respond := httpxtest.Reply(http.StatusCreated, "", "Location", location)
				return respond
			}
			respond := httpxtest.Reply(http.StatusNoContent, "")
			return respond
		}
		respond := httpxtest.Reply(200, "v"+strconv.FormatInt(version.Load(), 10), "Cache-Control", "max-age=600")
		return respond
	}}
	return p
}

func sendUnsafe(t *testing.T, rt http.RoundTripper, method, target string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader("{}"))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// A fragment never reaches the origin (RFC 9110 §7.1), so URLs that differ
// only by fragment name one stored response, and a write through any of them
// invalidates it.
func TestCacheKeyOmitsFragment(t *testing.T) {
	const doc = "https://api.example.com/doc"
	tests := []struct {
		name       string
		write      string // unsafe request target
		location   string // its response's Location
		wantOrigin int    // after three reads, the write and two rereads
	}{
		{"write without fragment", doc, "", 3},
		{"write with fragment", doc + "#details", "", 3},
		{"same-origin Location with fragment", "https://api.example.com/docs", "/doc#created", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := versionedOrigin(tt.location)
			ct := newCache(t, o)
			for _, target := range []string{doc + "#summary", doc + "#details", doc} {
				_, body, _ := httpxtest.Get(t, ct, target)
				if body != "v1" {
					t.Fatalf("GET %s = %q, want v1", target, body)
				}
			}
			count := o.Count()
			if count != 1 {
				t.Errorf("three reads of one resource reached the origin %d times, want 1", o.Count())
			}

			sendUnsafe(t, ct, http.MethodPut, tt.write)
			for _, target := range []string{doc + "#summary", doc} {
				_, body, _ := httpxtest.Get(t, ct, target)
				if body != "v2" {
					t.Errorf("GET %s after the write = %q, want v2", target, body)
				}
			}
			count = o.Count()
			if count != tt.wantOrigin {
				t.Errorf("origin requests = %d, want %d: one refetch serves every fragment", o.Count(), tt.wantOrigin)
			}
		})
	}
}

// Dropping the fragment leaves every part of the target the origin sees in
// the key: escaped and unescaped paths, and distinct queries, stay apart.
func TestCacheKeyKeepsTargetDistinctions(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(_ int, r *http.Request) *http.Response {
		respond := httpxtest.Reply(200, r.URL.RequestURI(), "Cache-Control", "max-age=600")
		return respond
	}}
	ct := newCache(t, o)
	targets := []string{
		"https://api.example.com/a/b",
		"https://api.example.com/a%2Fb",
		"https://api.example.com/a/b?q=1",
		"https://api.example.com/a/b?q=2",
		"https://api.example.com/a/b?q=1#frag",
	}
	for _, target := range targets {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		_, body, _ := httpxtest.Get(t, ct, target)
		requestURI := req.URL.RequestURI()
		if body != requestURI {
			t.Errorf("GET %s = %q, want %q", target, body, req.URL.RequestURI())
		}
	}
	count := o.Count()
	if count != 4 {
		t.Errorf("origin requests = %d, want 4 distinct targets", o.Count())
	}
}

// keyStore keeps the keys a cache uses.
type keyStore struct {
	Store
	keys map[string]bool
}

func (s *keyStore) Set(ctx context.Context, key string, value *Response, ttl time.Duration) error {
	s.keys[key] = true
	err := s.Store.Set(ctx, key, value, ttl)
	return err
}

// A store may write its keys anywhere, so none holds a credential the URL
// carries, and each still tells one credential from another.
func TestCacheKeyHidesTheCredentialsOfTheURL(t *testing.T) {
	const at = "https://api.example.com/export?"
	tests := []struct {
		name  string
		opts  []Option
		urls  [2]string // differ in the secret alone
		shown string    // what the key still says of the URL
	}{
		{"a credential by its name", nil, [2]string{at + "page=2&access_token=s3cret-a", at + "page=2&access_token=s3cret-b"}, "?page=2&access_token=[REDACTED]"},
		{"a presigned URL", nil, [2]string{at + "X-Amz-Signature=s3cret-a&x=1", at + "X-Amz-Signature=s3cret-b&x=1"}, "?X-Amz-Signature=[REDACTED]&x=1"},
		{"an escaped name", nil, [2]string{at + "%74oken=s3cret-a", at + "%74oken=s3cret-b"}, "?%74oken=[REDACTED]"},
		{"a name the caller adds", []Option{WithSensitiveQueryParams("Ticket")}, [2]string{at + "ticket=s3cret-a", at + "ticket=s3cret-b"}, "?ticket=[REDACTED]"},
		{"after a semicolon", nil, [2]string{at + "a=1;token=s3cret-a&b=2", at + "a=1;token=s3cret-b&b=2"}, "?[REDACTED]&b=2"},
		{"a malformed name", nil, [2]string{at + "%zz=s3cret-a", at + "%zz=s3cret-b"}, "?[REDACTED]"},
		{"userinfo", nil, [2]string{"https://ann:s3cret-a@api.example.com/export", "https://ann:s3cret-b@api.example.com/export"}, "GET https://api.example.com/export "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(n int, _ *http.Request) *http.Response {
				number := strconv.Itoa(n)
				resp := httpxtest.Reply(200, number, "Cache-Control", "max-age=600")
				return resp
			}}
			store := &keyStore{Store: httpxtest.Must(NewMemory()), keys: map[string]bool{}}
			ct := httpxtest.Must(New(o, store, tt.opts...))
			defer func() { _ = ct.Close() }()
			for i, want := range []string{"1", "2", "1", "2"} {
				_, body, _ := httpxtest.Get(t, ct, tt.urls[i%2])
				if body != want {
					t.Errorf("request %d received response %s, want %s", i+1, body, want)
				}
			}
			for key := range store.keys {
				if strings.Contains(key, "s3cret") || !strings.Contains(key, tt.shown) {
					t.Errorf("key %q, want one with %q and no secret", key, tt.shown)
				}
			}
			if len(store.keys) != 2 {
				t.Errorf("%d keys, want 2", len(store.keys))
			}
		})
	}
}

// Parameters that hold no credential leave the key as it was, so what a
// persistent store holds for them is still found.
func TestCacheKeyKeepsOrdinaryQueries(t *testing.T) {
	ct := newCache(t, &httpxtest.Upstream{})
	req := httpxtest.NewGet(t, "https://api.example.com/items?page=2&q=a%20b&empty=&flag")
	key := ct.targetKey(req)
	if key != "GET https://api.example.com/items?page=2&q=a%20b&empty=&flag" {
		t.Errorf("key %q", key)
	}
}

// The key of a caller is the target followed by the digest of the caller's
// identity, a line for each value: the URL's secrets, the identity headers in
// their order, then the detected credentials, a header's spellings in sorted
// order. A persistent store finds what it holds only while that stays so.
func TestCacheKeyKeepsItsDigest(t *testing.T) {
	const items = "https://api.example.com/items"
	digest := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		text := " id:" + hex.EncodeToString(sum[:])
		return text
	}
	long := strings.Repeat("credential", 40)
	tests := []struct {
		name   string
		opts   []Option
		url    string
		header http.Header
		want   string
	}{
		{"no identity", nil, items, http.Header{"Accept": {"text/html"}}, "GET " + items},
		{
			"identity headers in their order", nil, items,
			http.Header{"Cookie": {"c=1"}, "Authorization": {"Bearer a"}},
			"GET " + items + digest("Authorization:Bearer a\nCookie:c=1\n"),
		},
		{
			"a header spelled twice", nil, items,
			http.Header{"authorization": {"lower"}, "Authorization": {"canonical", "again"}},
			"GET " + items + digest("Authorization:canonical\nAuthorization:again\nAuthorization:lower\n"),
		},
		{
			"a header the caller names, then a detected credential", []Option{WithIdentityHeaders("X-Tenant-ID")}, items,
			http.Header{"X-Api-Key": {"k"}, "x-tenant-id": {"t"}, "Authorization": {"Bearer a"}},
			"GET " + items + digest("Authorization:Bearer a\nX-Tenant-Id:t\nX-Api-Key:k\n"),
		},
		{
			"a credential longer than most", nil, items,
			http.Header{"Authorization": {long}},
			"GET " + items + digest("Authorization:"+long+"\n"),
		},
		{
			"a credential in the query", nil, items + "?token=s3cret&page=2",
			http.Header{"Authorization": {"Bearer a"}},
			"GET " + items + "?token=[REDACTED]&page=2" + digest("url query:\"token=s3cret&page=2\"\nAuthorization:Bearer a\n"),
		},
		{
			"userinfo", nil, "https://ann:s3cret@api.example.com/items",
			nil,
			"GET " + items + digest("url userinfo:\"ann:s3cret\"\n"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct := newCache(t, &httpxtest.Upstream{}, tt.opts...)
			req := httpxtest.NewGet(t, tt.url)
			req.Header = tt.header
			key := ct.targetKey(req)
			if key != tt.want {
				t.Errorf("key %q, want %q", key, tt.want)
			}
		})
	}
}

func cacheQuery(t *testing.T, rt http.RoundTripper, body, directives string, status int) string {
	t.Helper()
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "identity")
	if directives != "" {
		req.Header.Set("Cache-Control", directives)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("QUERY %q %q returned %d %q, %v, want %d", body, directives, resp.StatusCode, b, err, status)
	}
	got := string(b)
	return got
}

func TestQueryCacheRevalidation(t *testing.T) {
	for _, tt := range []struct{ name, policy string }{
		{"synchronous", "max-age=0"},
		{"background", "max-age=0, stale-while-revalidate=60"},
		{"fallback", "max-age=0, stale-if-error=60"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &httpxtest.Upstream{Respond: func(n int, req *http.Request) *http.Response {
					body, err := io.ReadAll(req.Body)
					_ = req.Body.Close()
					media := req.Header.Get("Content-Type")
					encoding := req.Header.Get("Content-Encoding")
					if err != nil || req.Method != semantics.MethodQuery || string(body) != "{}" || media != "application/json" || encoding != "identity" {
						t.Errorf("request %d: %s %q %v, %v", n, req.Method, body, req.Header, err)
					}
					if n == 1 {
						resp := httpxtest.Reply(200, "result", "Cache-Control", tt.policy, "ETag", `"v1"`)
						return resp
					}
					tag := req.Header.Get("If-None-Match")
					if tag != `"v1"` {
						t.Errorf("If-None-Match = %q", tag)
					}
					if tt.name == "fallback" {
						resp := httpxtest.Reply(503, "busy")
						return resp
					}
					resp := httpxtest.Reply(304, "", "Cache-Control", "max-age=60", "ETag", `"v1"`)
					return resp
				}}
				cache := httpxtest.Must(New(o, nil, WithQuery(2)))
				defer func() { _ = cache.Close() }()
				for range 2 {
					got := cacheQuery(t, cache, "{}", "", 200)
					if got != "result" {
						t.Fatalf("response = %q", got)
					}
				}
				synctest.Wait()
				if tt.name == "fallback" {
					cacheQuery(t, cache, "{}", "only-if-cached", 504)
					cacheQuery(t, cache, "{}", "no-cache", 503)
				} else {
					got := cacheQuery(t, cache, "{}", "only-if-cached", 200)
					if got != "result" {
						t.Fatalf("after 304 got %q", got)
					}
				}
				cacheQuery(t, cache, "[]", "only-if-cached", 504)
			})
		})
	}
}

func TestQueryCacheDoesNotPublishAcrossWrite(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	o := &httpxtest.Upstream{Respond: func(_ int, req *http.Request) *http.Response {
		httpbody.CloseRequestBody(req)
		if req.Method == http.MethodPost {
			resp := httpxtest.Reply(204, "")
			return resp
		}
		close(started)
		<-release
		resp := httpxtest.Reply(200, "before", "Cache-Control", "max-age=60")
		return resp
	}}
	cache := newCache(t, o, WithQuery(2))
	done := make(chan struct{})
	go func() {
		defer close(done)
		cacheQuery(t, cache, "{}", "", 200)
	}()
	<-started
	sendUnsafe(t, cache, http.MethodPost, httpxtest.ItemsURL)
	close(release)
	<-done
	cacheQuery(t, cache, "{}", "only-if-cached", 504)
}

func TestQueryCacheUnkeyableContent(t *testing.T) {
	for _, tt := range []struct {
		name    string
		length  int64
		stream  bool
		media   string
		data    string
		readErr error
	}{
		{"known oversize", 3, false, "application/json", "123", nil},
		{"unknown oversize", -1, false, "application/json", "123456", nil},
		{"short", 2, false, "application/json", "1", nil},
		{"read failure", 2, false, "application/json", "1", io.ErrUnexpectedEOF},
		{"failure with over-limit byte", -1, false, "application/json", "123", io.ErrUnexpectedEOF},
		{"invalid type", 2, false, "invalid", "12", nil},
		{"stream", -1, true, "application/json", "12", nil},
		{"no type", 2, false, "", "12", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := &httpxtest.Upstream{Respond: func(_ int, req *http.Request) *http.Response {
				got, err := io.ReadAll(req.Body)
				_ = req.Body.Close()
				if string(got) != tt.data || !errors.Is(err, tt.readErr) {
					t.Errorf("forwarded %q, %v", got, err)
				}
				resp := httpxtest.Reply(200, "result", "Cache-Control", "max-age=60")
				return resp
			}}
			cache := newCache(t, o, WithQuery(2))
			for range 2 {
				req := httpxtest.Must(http.NewRequestWithContext(t.Context(), semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader(tt.data)))
				if tt.media != "" {
					req.Header.Set("Content-Type", tt.media)
				}
				req.ContentLength = tt.length
				if tt.stream {
					req.GetBody = nil
				}
				body := &httpxtest.TrackedBody{Reader: req.Body}
				if tt.readErr != nil {
					body.Reader = iotest.DataErrReader(io.MultiReader(req.Body, httpbody.ErrReader{Err: tt.readErr}))
				}
				req.Body = body
				resp, err := cache.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if !body.WasClosed() {
					t.Error("request body left open")
				}
			}
			n := o.Count()
			if n != 2 {
				t.Fatalf("unkeyable requests sent = %d", n)
			}
		})
	}
}

func TestQueryCacheCancellationDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close() }()
		req := httpxtest.Must(http.NewRequestWithContext(ctx, semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader("12")))
		req.Body = reader
		req.Header.Set("Content-Type", "application/json")
		o := &httpxtest.Upstream{Respond: func(_ int, _ *http.Request) *http.Response {
			t.Error("forwarded canceled request")
			resp := httpxtest.Reply(200, "")
			return resp
		}}
		cache := httpxtest.Must(New(o, nil, WithQuery(2)))
		defer func() { _ = cache.Close() }()
		done := make(chan error, 1)
		go func() {
			resp, err := cache.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			done <- err
		}()
		_, err := writer.Write([]byte("1"))
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		err = <-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation returned %v", err)
		}
	})
}

func TestNewRefusesAStoreThatIsANilPointer(t *testing.T) {
	_, err := New(http.DefaultTransport, (*Memory)(nil))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

func TestQueryCacheBoundsAndStore(t *testing.T) {
	store := httpxtest.Must(NewMemory(WithMaxEntries(2)))
	_, err := New(http.DefaultTransport, store, WithQuery(-1))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("negative bound: %v", err)
	}
	_, err = New(http.DefaultTransport, &controlledCacheStore{Store: store}, WithQuery(2))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("store without target invalidation: %v", err)
	}

	o := &httpxtest.Upstream{Respond: func(_ int, req *http.Request) *http.Response {
		httpbody.CloseRequestBody(req)
		resp := httpxtest.Reply(200, "result", "Cache-Control", "max-age=60")
		return resp
	}}
	cache := httpxtest.Must(New(o, store, WithQuery(2)))
	defer func() { _ = cache.Close() }()
	for _, body := range []string{"1", "2", "3"} {
		cacheQuery(t, cache, body, "", 200)
	}
	cacheQuery(t, cache, "1", "only-if-cached", 504)
	cacheQuery(t, cache, "2", "only-if-cached", 200)
	cacheQuery(t, cache, "3", "only-if-cached", 200)
	cacheQuery(t, cache, "4", "no-store", 200)
	cacheQuery(t, cache, "4", "only-if-cached", 504)
	sendUnsafe(t, cache, http.MethodPut, httpxtest.ItemsURL)
	n, size := store.Len(), store.Bytes()
	if n != 0 || size != 0 {
		t.Fatalf("after write: %d entries, %d bytes", n, size)
	}
}

func TestQueryCacheKeysTheSentBody(t *testing.T) {
	o := &httpxtest.Upstream{Respond: func(_ int, req *http.Request) *http.Response {
		body, err := io.ReadAll(req.Body)
		httpbody.CloseRequestBody(req)
		if err != nil {
			t.Error(err)
		}
		resp := httpxtest.Reply(200, string(body), "Cache-Control", "max-age=60")
		return resp
	}}
	cache := newCache(t, o, WithQuery(2))
	for _, data := range []string{"{}", "[]", "{}"} {
		req := httpxtest.Must(http.NewRequestWithContext(t.Context(), semantics.MethodQuery, httpxtest.ItemsURL, strings.NewReader("{}")))
		req.Header.Set("Content-Type", "application/json")
		// A caller replaced Body but left GetBody pointing to the original.
		body := &httpxtest.TrackedBody{Reader: strings.NewReader(data)}
		req.Body = body
		resp, err := cache.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(got) != data || !body.WasClosed() {
			t.Fatalf("sent %s, received %s, closed=%t, %v", data, got, body.WasClosed(), err)
		}
	}
	n := o.Count()
	if n != 2 {
		t.Fatalf("got %d origin calls, want one per body", n)
	}
}
