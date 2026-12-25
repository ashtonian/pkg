//go:build integration

package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/retry"
)

func queryRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body)))
	if body != "" {
		req.Header.Set("Content-Type", ContentTypeJSON)
	}
	return req
}

func queryResult(t *testing.T, client *http.Client, req *http.Request, status int) string {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s %s: got %d %q, %v, want %d", req.Method, req.URL, resp.StatusCode, data, err, status)
	}
	body := string(data)
	return body
}

func TestQueryRedirects(t *testing.T) {
	const filter = `{"id":42}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/result" {
			_, _ = fmt.Fprintf(w, "%s|%s|%s|%s", r.Method, r.Header.Get("Content-Type"), r.Header.Get("Content-Language"), data)
			return
		}
		code, _ := strconv.Atoi(r.URL.Path[1:])
		location := "/result"
		if code == http.StatusFound {
			location = "/307"
		}
		w.Header().Set("Location", location)
		w.WriteHeader(code)
	}))
	defer server.Close()
	client := httpxtest.Must(NewClient())
	defer client.CloseIdleConnections()
	for _, code := range []string{"301", "302", "303", "307", "308"} {
		t.Run(code, func(t *testing.T) {
			req := queryRequest(t, "QUERY", server.URL+"/"+code, filter)
			req.Header.Set("Content-Language", "en")
			got := queryResult(t, client, req, 200)
			want := "QUERY|application/json|en|" + filter
			if code == "303" {
				want = "GET|||"
			}
			if got != want {
				t.Fatalf("redirected request = %q, want %q", got, want)
			}
		})
	}
}

func TestQueryRetryAndSafeCacheBypass(t *testing.T) {
	var gets, queries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			gets.Add(1)
			w.Header().Set("Cache-Control", "max-age=60")
			_, _ = fmt.Fprint(w, "list")
		case "QUERY":
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != "{}" {
				t.Errorf("QUERY body = %q, %v", data, err)
			}
			n := queries.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Cache-Control", "max-age=60")
			_, _ = fmt.Fprint(w, "matches")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	var life Lifecycle
	defer func() { _ = life.Close() }()
	client := httpxtest.Must(NewStandard(WithLifecycle(&life), WithCache(nil), WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1))))
	get := func() {
		queryResult(t, client, queryRequest(t, http.MethodGet, server.URL, ""), http.StatusOK)
	}
	get()
	for range 2 {
		req := queryRequest(t, "QUERY", server.URL, "{}")
		queryResult(t, client, req, http.StatusOK)
		get()
	}
	g, q := gets.Load(), queries.Load()
	if g != 1 || q != 3 {
		t.Errorf("origin got GET=%d QUERY=%d, want 1 and 3", g, q)
	}
	queryResult(t, client, queryRequest(t, "query", server.URL, "{}"), http.StatusNoContent)
	get()
	g = gets.Load()
	if g != 2 {
		t.Errorf("GETs after lowercase method = %d, want 2", g)
	}
}

func TestQueryHelperAndTokenReplay(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		media := r.Header.Get("Content-Type")
		if err != nil || r.Method != MethodQuery || string(body) != `{"id":42}` || media != ContentTypeJSON {
			t.Errorf("request %s %q %q: %v", r.Method, r.Header, body, err)
		}
		bearer := r.Header.Get("Authorization")
		if bearer != "Bearer fresh" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", ContentTypeJSON)
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, `[42]`)
	}))
	defer server.Close()
	source := httpxtest.Must(auth.NewTokenSource("stale", time.Time{}, func(context.Context) (string, time.Time, error) {
		return "fresh", time.Time{}, nil
	}))
	defer func() { _ = source.Close() }()
	var life Lifecycle
	defer func() { _ = life.Close() }()
	client := httpxtest.Must(NewStandard(WithLifecycle(&life), WithTokenAuth(server.URL, source), WithCache(nil, cache.WithQuery(64))))
	for _, in := range []any{map[string]int{"id": 42}, strings.NewReader(`{"id":42}`)} {
		got, resp, err := Query[[]int](t.Context(), client, server.URL, in)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || string(body) != "[42]" || len(got) != 1 || got[0] != 42 {
			t.Fatalf("got %v, response %q, %v", got, body, readErr)
		}
	}
	n := calls.Load()
	if n != 2 {
		t.Fatalf("got %d calls, want a 401 and one authorized request", n)
	}
	_, resp, err := Query[[]int](t.Context(), client, server.URL, nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrInvalidConfig) || resp != nil {
		t.Fatalf("missing body: response %v, error %v", resp, err)
	}
}

func TestQueryRedirectRefusals(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("query left its origin")
	}))
	defer foreign.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		location := "/result"
		switch r.URL.Path {
		case "/foreign":
			location = foreign.URL
		case "/result":
			t.Error("followed refused redirect")
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusMovedPermanently)
		_, _ = fmt.Fprint(w, "redirect")
	}))
	defer server.Close()

	client := httpxtest.Must(NewClient())
	defer client.CloseIdleConnections()
	req := queryRequest(t, MethodQuery, server.URL, "{}")
	req.GetBody = nil
	queryResult(t, client, req, http.StatusMovedPermanently)
	queryResult(t, client, queryRequest(t, MethodQuery, server.URL+"/foreign", "{}"), http.StatusMovedPermanently)

	var checked bool
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		checked = true
		return http.ErrUseLastResponse
	}
	_, resp, err := Query[int](t.Context(), client, server.URL, struct{}{})
	statusErr, ok := errors.AsType[*StatusError](err)
	if !ok || statusErr.StatusCode != http.StatusMovedPermanently || statusErr.Method != MethodQuery {
		t.Fatalf("err = %v, want the refused redirect's *StatusError", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || !checked || resp.StatusCode != http.StatusMovedPermanently || string(body) != "redirect" {
		t.Fatalf("policy called=%t, response=%d %q, %v", checked, resp.StatusCode, body, err)
	}
}

func TestQueryCachePartitionsAndInvalidation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Location", "/items")
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Header().Set("Cache-Control", "max-age=60")
		w.Header().Set("Vary", "Accept-Language, X-Variant")
		calls.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		_, _ = fmt.Fprintf(w, "%s %s", r.Method, data)
	}))
	defer server.Close()
	store := httpxtest.Must(cache.NewMemory())
	newClient := func() *http.Client {
		var life Lifecycle
		t.Cleanup(func() { _ = life.Close() })
		client := httpxtest.Must(NewClient(WithLifecycle(&life), WithCache(store, cache.WithQuery(64), cache.WithIdentityHeaders("X-Tenant", "X-Policy"))))
		return client
	}
	client := newClient()
	target := server.URL + "/items"
	const a = `{"id":1}`
	const b = `{"id":2}`
	const hit, miss = true, false
	check := func(method, body, header, value, suffix string, wantHit bool) {
		t.Helper()
		req := queryRequest(t, method, target+suffix, body)
		if header != "" {
			req.Header.Set(header, value)
		}
		before := calls.Load()
		got := queryResult(t, client, req, 200)
		after := calls.Load()
		want := method + " " + body
		gotHit := before == after
		if got != want || gotHit != wantHit {
			t.Fatalf("%s %q %s=%q: got %q hit=%t, want %q hit=%t", method, body, header, value, got, gotHit, want, wantHit)
		}
	}
	check("GET", "", "", "", "", miss)
	check("QUERY", a, "", "", "", miss)
	check("QUERY", b, "", "", "", miss)
	check("QUERY", a, "", "", "#part", hit)
	for _, variant := range []struct{ name, value, suffix string }{
		{"Content-Type", "application/vnd.test+json", ""},
		{"Content-Encoding", "identity", ""},
		{"Content-Language", "en", ""},
		{"Content-Location", "/input", ""},
		{"Authorization", "Bearer A", ""},
		{"Cookie", "session=abc", ""},
		{"X-Tenant", "two", ""},
		{"X-Policy", "admin", ""},
		{"", "", "?q=2"},
		{"X-Variant", "value", ""},
		{"X-Variant", "\u00a0value", ""},
		{"Accept-Language", "fr", ""},
	} {
		check("QUERY", a, variant.name, variant.value, variant.suffix, miss)
		check("QUERY", a, variant.name, variant.value, variant.suffix, hit)
	}
	client = newClient()
	check("GET", "", "", "", "", hit)
	check("GET", "", "Cache-Control", "no-cache", "", miss)
	check("QUERY", a, "", "", "", hit)
	check("QUERY", a, "Accept-Language", "fr", "", hit)
	check("QUERY", b, "", "", "", hit)
	queryResult(t, client, queryRequest(t, http.MethodPost, server.URL, "{}"), http.StatusCreated)
	check("GET", "", "", "", "", miss)
	check("QUERY", a, "", "", "", miss)
	check("QUERY", b, "", "", "", miss)
	check("QUERY", a, "X-Tenant", "two", "", hit)
	check("QUERY", a, "", "", "?q=2", hit)

	// GET-only writers share the same invalidation contract.
	var life Lifecycle
	defer func() { _ = life.Close() }()
	writer := httpxtest.Must(NewClient(WithLifecycle(&life), WithCache(store)))
	queryResult(t, writer, queryRequest(t, http.MethodPost, target, "{}"), http.StatusCreated)
	check("GET", "", "", "", "", miss)
	check("QUERY", a, "", "", "", miss)
	check("QUERY", b, "", "", "", miss)
}

func TestQueryConcurrentRevalidation(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int
		policy     string
		wantStatus int
		wantBody   string
	}{
		{"replace", 200, "max-age=3600", 200, "new"},
		{"withdraw", 200, "no-store", 504, ""},
		{"withdraw on 304", 304, "no-store", 504, ""},
		{"require validation", 304, "no-cache", 504, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started := make(chan struct{})
			resume := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Cache-Control", "max-age=3600")
				w.Header().Set("ETag", `"old"`)
				tag := r.Header.Get("If-None-Match")
				if tag == "" {
					_, _ = io.WriteString(w, "old")
					return
				}
				if string(data) == "1" {
					close(started)
					select {
					case <-resume:
					case <-r.Context().Done():
						return
					}
					w.Header().Set("Cache-Control", tt.policy)
					if tt.status == http.StatusNotModified {
						w.WriteHeader(tt.status)
						return
					}
				}
				w.Header().Set("ETag", `"new"`)
				_, _ = io.WriteString(w, "new")
			}))
			defer server.Close()
			var life Lifecycle
			defer func() { _ = life.Close() }()
			client := httpxtest.Must(NewClient(WithLifecycle(&life), WithCache(nil, cache.WithQuery(8))))
			request := func(body, directive string) *http.Request {
				req := queryRequest(t, MethodQuery, server.URL, body)
				req.Header.Set("Cache-Control", directive)
				return req
			}
			for _, body := range []string{"1", "2"} {
				queryResult(t, client, request(body, "max-age=3600"), 200)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := request("1", "no-cache").WithContext(ctx)
			done := make(chan error, 1)
			go func() {
				resp, err := client.Do(first)
				if resp != nil {
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("first revalidation returned %s", resp.Status)
					}
				}
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("first revalidation did not reach origin: %v", err)
			}
			queryResult(t, client, request("2", "no-cache"), 200)
			close(resume)
			err := <-done
			if err != nil {
				t.Fatal(err)
			}
			got := queryResult(t, client, request("1", "only-if-cached"), tt.wantStatus)
			if got != tt.wantBody {
				t.Fatalf("first query returned %q, want %q", got, tt.wantBody)
			}
			got = queryResult(t, client, request("2", "only-if-cached"), 200)
			if got != "new" {
				t.Fatalf("second query returned %q, want new", got)
			}
		})
	}
}

func TestQueryIncompleteStreamIsNotReplayed(t *testing.T) {
	var completed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		completed.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := httpxtest.Must(NewClient(WithRetry(retry.WithMaxAttempts(2), retry.WithBackoff(time.Millisecond, time.Millisecond, 1))))
	defer client.CloseIdleConnections()

	readErr := fmt.Errorf("reading remaining filter: %w", io.EOF)
	body := io.MultiReader(strings.NewReader("1"), httpbody.ErrReader{Err: readErr})
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), MethodQuery, server.URL, body))
	req.Header.Set("Content-Type", ContentTypeJSON)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	n := completed.Load()
	if err == nil || n != 0 {
		t.Fatalf("incomplete QUERY returned %v, completed %d requests", err, n)
	}
}

// Embedding promotes new methods even for GET-only adapters.
type namespacedCache struct{ *cache.Memory }

func (c namespacedCache) Get(ctx context.Context, key string) (*cache.Response, bool, error) {
	value, ok, err := c.Memory.Get(ctx, "prefix:"+key)
	return value, ok, err
}

func (c namespacedCache) Set(ctx context.Context, key string, value *cache.Response, ttl time.Duration) error {
	err := c.Memory.Set(ctx, "prefix:"+key, value, ttl)
	return err
}

func (c namespacedCache) Delete(ctx context.Context, key string) error {
	err := c.Memory.Delete(ctx, "prefix:"+key)
	return err
}

func TestQueryDisabledPreservesCacheAdapter(t *testing.T) {
	var value atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			value.Store(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = fmt.Fprint(w, value.Load())
	}))
	defer server.Close()
	var life Lifecycle
	defer func() { _ = life.Close() }()
	store := namespacedCache{httpxtest.Must(cache.NewMemory())}
	client := httpxtest.Must(NewClient(WithLifecycle(&life), WithCache(store)))
	queryResult(t, client, queryRequest(t, http.MethodGet, server.URL, ""), 200)
	queryResult(t, client, queryRequest(t, http.MethodPost, server.URL, ""), 204)
	got := queryResult(t, client, queryRequest(t, http.MethodGet, server.URL, ""), 200)
	if got != "1" {
		t.Fatalf("GET after POST returned %q, want 1", got)
	}
}

func TestQueryRevalidationValidators(t *testing.T) {
	const modified = "Sun, 31 Aug 2025 08:44:00 GMT"
	const later = "Mon, 01 Sep 2025 08:44:00 GMT"
	for _, tt := range []struct {
		name, header       string
		stored, returned   string
		wantStatus, cached int
	}{
		{"matching", "ETag", `"a"`, `"a"`, 200, 200},
		{"weaker", "ETag", `"a"`, `W/"a"`, 200, 200},
		{"stronger", "ETag", `W/"a"`, `"a"`, 200, 504},
		{"omitted", "ETag", `"a"`, "", 200, 504},
		{"conflicting", "ETag", `"a"`, `"b"`, 304, 504},
		{"unsolicited", "ETag", "", `"b"`, 304, 504},
		{"modified date", "Last-Modified", modified, modified, 200, 200},
		{"changed date", "Last-Modified", modified, later, 304, 504},
	} {
		t.Run(tt.name, func(t *testing.T) {
			condition := "If-None-Match"
			if tt.header == "Last-Modified" {
				condition = "If-Modified-Since"
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "max-age=3600")
				n := calls.Add(1)
				if n == 1 {
					if tt.stored != "" {
						w.Header().Set(tt.header, tt.stored)
					}
					_, _ = io.WriteString(w, "first")
					return
				}
				got := r.Header.Get(condition)
				if got != tt.stored {
					t.Errorf("sent %s %q, want %q", condition, got, tt.stored)
				}
				if tt.returned != "" {
					w.Header().Set(tt.header, tt.returned)
				}
				w.WriteHeader(http.StatusNotModified)
			}))
			defer server.Close()
			var life Lifecycle
			defer func() { _ = life.Close() }()
			client := httpxtest.Must(NewClient(WithLifecycle(&life), WithCache(nil, cache.WithQuery(8))))
			request := func(directive string, status int) {
				t.Helper()
				req := queryRequest(t, MethodQuery, server.URL, "1")
				req.Header.Set("Cache-Control", directive)
				got := queryResult(t, client, req, status)
				if status == 200 && got != "first" {
					t.Fatalf("revalidated body = %q", got)
				}
			}
			request("max-age=3600", 200)
			request("no-cache", tt.wantStatus)
			request("only-if-cached", tt.cached)
		})
	}
}

type queryStream struct {
	io.ReadCloser
	trailer http.Header
}

func (s queryStream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		s.trailer.Set("X-Record-Count", "1")
	}
	return n, err
}

func TestQueryTrailers(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
	}{
		{"stream", http.StatusNoContent},
		{"retry", http.StatusServiceUnavailable},
		{"token", http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				count := r.Trailer.Get("X-Record-Count")
				if err != nil || string(body) != "{}" || count != "1" {
					t.Errorf("body %q, record count %q, error %v", body, count, err)
				}
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			req := queryRequest(t, MethodQuery, server.URL, "{}")
			req.ContentLength = -1
			req.Trailer = http.Header{"X-Record-Count": nil}
			req.Body = queryStream{ReadCloser: req.Body, trailer: req.Trailer}
			var client *http.Client
			if tt.status == http.StatusNoContent {
				req.GetBody = nil
				client = httpxtest.Must(NewClient(WithRetry(retry.WithMaxAttempts(2))))
			} else {
				source := httpxtest.Must(auth.NewTokenSource("token", time.Time{}, func(context.Context) (string, time.Time, error) {
					t.Error("refreshed a request with trailers")
					return "fresh", time.Time{}, nil
				}))
				defer func() { _ = source.Close() }()
				client = httpxtest.Must(NewStandard(WithTokenAuth(server.URL, source),
					WithHedging(time.Second, retry.WithHedgeIf(func(*http.Request) bool { return true }))))
			}
			defer client.CloseIdleConnections()
			queryResult(t, client, req, tt.status)
			n := calls.Load()
			if n != 1 {
				t.Fatalf("got %d attempts, want one", n)
			}
		})
	}
}
