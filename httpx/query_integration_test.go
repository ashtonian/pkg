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
)

func queryRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	req := must(http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body)))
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
	client := must(NewClient())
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
	client := must(NewStandard(WithLifecycle(&life), WithCache(nil), WithRetry(WithMaxAttempts(2), WithBackoff(time.Millisecond, time.Millisecond, 1))))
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
	source := must(NewTokenSource("stale", time.Time{}, func(context.Context) (string, time.Time, error) {
		return "fresh", time.Time{}, nil
	}))
	defer func() { _ = source.Close() }()
	var life Lifecycle
	defer func() { _ = life.Close() }()
	client := must(NewStandard(WithLifecycle(&life), WithTokenAuth(server.URL, source), WithCache(nil, WithQueryCache(64))))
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

	client := must(NewClient())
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
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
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
		w.Header().Set("Vary", "Accept-Language")
		calls.Add(1)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		_, _ = fmt.Fprintf(w, "%s %s", r.Method, data)
	}))
	defer server.Close()
	store := must(NewMemoryCache())
	newClient := func() *http.Client {
		var life Lifecycle
		t.Cleanup(func() { _ = life.Close() })
		client := must(NewClient(WithLifecycle(&life), WithCache(store, WithQueryCache(64), WithCacheIdentityHeaders("X-Tenant", "X-Policy"))))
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
		{"Accept-Language", "fr", ""},
	} {
		check("QUERY", a, variant.name, variant.value, variant.suffix, miss)
		check("QUERY", a, variant.name, variant.value, variant.suffix, hit)
	}
	client = newClient()
	check("GET", "", "", "", "", hit)
	check("QUERY", a, "", "", "", miss) // Vary replaced this entry with French.
	check("QUERY", b, "", "", "", hit)
	queryResult(t, client, queryRequest(t, http.MethodPost, server.URL, "{}"), http.StatusCreated)
	check("GET", "", "", "", "", miss)
	check("QUERY", a, "", "", "", miss)
	check("QUERY", b, "", "", "", miss)
	check("QUERY", a, "X-Tenant", "two", "", hit)
	check("QUERY", a, "", "", "?q=2", hit)
}
