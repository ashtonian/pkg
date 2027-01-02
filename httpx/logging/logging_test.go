//go:build unit

package logging

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/credname"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/origin"
)

// Every name on the exact lists stays redacted, whatever its case and
// whatever the caller asks to see.
func TestLoggingAlwaysRedactsCredentialLists(t *testing.T) {
	hook := &httpxtest.LogRecorder{}
	lt := httpxtest.Must(New(httpxtest.RoundTripFunc(okResponse), hook,
		WithLoggedHeaders(credname.Headers[:]...),
		WithLoggedQueryParams(credname.QueryParams[:]...),
	))
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/", nil))
	query := url.Values{}
	for _, name := range credname.Headers {
		req.Header[strings.ToLower(name)] = []string{"clear"}
	}
	for _, name := range credname.QueryParams {
		query.Set(strings.ToUpper(name), "clear")
	}
	req.URL.RawQuery = query.Encode()

	resp, err := lt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range credname.Headers {
		got := hook.Req.Header.Get(name)
		if got != Redacted {
			t.Errorf("header %s = %q, want %q", name, got, Redacted)
		}
	}
	logged := hook.Req.URL.Query()
	for _, name := range credname.QueryParams {
		got := logged.Get(strings.ToUpper(name))
		if got != Redacted {
			t.Errorf("query parameter %s = %q, want %q", name, got, Redacted)
		}
	}
}

func TestLoggingShowsNamedNonCredentials(t *testing.T) {
	// The options apply in either order: a sensitive name is never shown.
	options := []Option{
		WithLoggedHeaders("x-cache-key", "X-Partition-Key", "Idempotency-Key"),
		WithLoggedQueryParams("PageToken", "sort_key"),
		WithSensitiveHeaders("X-Partition-Key", "X-Account"),
		WithSensitiveQueryParams("sort_key", "Account"),
	}
	reversed := slices.Clone(options)
	slices.Reverse(reversed)
	for name, opts := range map[string][]Option{"logged first": options, "sensitive first": reversed} {
		t.Run(name, func(t *testing.T) {
			hook := &httpxtest.LogRecorder{}
			lt := httpxtest.Must(New(httpxtest.RoundTripFunc(okResponse), hook, opts...))
			target := "https://api.example.com/?pageToken=clear&next_page_token=clear&sort_key=clear&account=clear&page=clear"
			req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
			headers := map[string]string{
				"X-Cache-Key":                      "clear",
				"X-Routing-Key":                    Redacted,
				"X-Partition-Key":                  Redacted,
				"X-Account":                        Redacted,
				"Idempotency-Key":                  "clear",
				"Access-Control-Allow-Credentials": "clear",
			}
			for header := range headers {
				req.Header.Set(header, "clear")
			}

			resp, err := lt.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			err = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}

			for header, want := range headers {
				got := hook.Req.Header.Get(header)
				if got != want {
					t.Errorf("header %s = %q, want %q", header, got, want)
				}
			}
			logged := hook.Req.URL.Query()
			for param, want := range map[string]string{
				"pageToken":       "clear",
				"next_page_token": Redacted,
				"sort_key":        Redacted,
				"account":         Redacted,
				"page":            "clear",
			} {
				got := logged.Get(param)
				if got != want {
					t.Errorf("query parameter %s = %q, want %q", param, got, want)
				}
			}
		})
	}
}

func okResponse(r *http.Request) (*http.Response, error) {
	response := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}
	return response, nil
}

func privateRoute(u url.URL) (url.URL, error) {
	u.Path = "/download/{account}/{blob}"
	return u, nil
}

func TestLoggingURLPolicy(t *testing.T) {
	const secret = "private-marker"
	for _, raw := range []string{
		"https://user:private-marker@provider.test/download/private-marker/blob?token=private-marker&page=2#private-marker",
		"https://provider.test/download/%70rivate-marker%2Fblob",
	} {
		t.Run(raw, func(t *testing.T) {
			var entries []Entry
			var sent *http.Request
			original := &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{
				"Location":         {"/download/" + secret + "/new?token=" + secret},
				"Content-Location": {"https://provider.test/download/" + secret + "/new"},
				"Link":             {"</download/" + secret + `/next>; rel="next"; anchor="/download/` + secret + `"`},
				"Refresh":          {"5; url=/download/" + secret + "/status"},
				"Set-Cookie":       {"token=" + secret},
			}}
			transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				sent = r
				return original, nil
			}), &StructuredHook{LogFunc: func(e Entry) { entries = append(entries, e) }}, WithURLRedactor(privateRoute)))
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
			req.Header.Set("Referer", "/download/"+secret+"?token="+secret)
			req.Header.Set("Authorization", "Bearer "+secret)
			resp, err := transport.RoundTrip(req)
			unexpected := err != nil || resp != original || sent != req || sent.Context() != req.Context() || req.URL.String() != raw || !strings.Contains(req.Header.Get("Referer"), secret)
			if unexpected {
				t.Fatalf("wire changed: err=%v", err)
			}
			_ = resp.Body.Close()
			if len(entries) != 2 {
				t.Fatalf("entries=%d", len(entries))
			}
			for _, entry := range entries {
				entryText := fmt.Sprint(entry)
				if strings.Contains(entryText, secret) || !strings.Contains(entry.URL, "/download/") || entry.Method != "GET" {
					t.Fatalf("entry=%+v", entry)
				}
			}
			if entries[1].StatusCode != 200 || entries[1].Duration < 0 {
				t.Fatalf("response=%+v", entries[1])
			}
			location := resp.Header.Get("Location")
			if !strings.Contains(location, secret) {
				t.Fatal("response mutated")
			}
		})
	}
}

func TestLoggingURLPolicyErrorTraversal(t *testing.T) {
	const secret = "private-marker"
	for _, raw := range []string{
		"/download/private-marker?token=private-marker",
		"https://provider.test/download/%70rivate-marker",
		"/download/private-marker/\"private-marker\"",
	} {
		t.Run(raw, func(t *testing.T) {
			hook := &httpxtest.LogRecorder{}
			original := errors.Join(fmt.Errorf("wrapped: %w", &url.Error{Op: "Get", URL: raw, Err: io.EOF}),
				fmt.Errorf("second: %w", &url.Error{Op: "Get", URL: "/download/private-marker/other", Err: io.ErrUnexpectedEOF}),
				errors.New("proxy https://proxy.test/download/private-marker?token=private-marker"))
			transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, original }), hook, WithURLRedactor(privateRoute)))
			req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://provider.test/download/private-marker", nil)
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Error(closeErr)
				}
			}
			returned := reflect.ValueOf(err)
			expected := reflect.ValueOf(original)
			unexpected := !returned.Equal(expected) || !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), secret)
			if unexpected {
				t.Fatal("caller error changed")
			}
			unexpected = hook.Err == nil || strings.Contains(hook.Err.Error(), secret) || errors.Unwrap(hook.Err) != nil || errors.Is(hook.Err, io.EOF)
			if unexpected {
				t.Fatalf("hook error=%v", hook.Err)
			}
		})
	}
}

func TestLoggingURLPolicyFailure(t *testing.T) {
	for _, tt := range []struct {
		name   string
		policy func(url.URL) (url.URL, error)
	}{
		{"error", func(u url.URL) (url.URL, error) {
			err := errors.New("private-marker")
			return u, err
		}},
		{"panic", func(url.URL) (url.URL, error) { panic("private-marker") }},
		{"invalid host", func(u url.URL) (url.URL, error) { u.Host = "[private-marker"; return u, nil }},
		{"missing host", func(u url.URL) (url.URL, error) { u.Scheme, u.Host = "https", ""; return u, nil }},
		{"opaque", func(u url.URL) (url.URL, error) { u.Opaque = "private-marker"; return u, nil }},
		{"empty", func(url.URL) (url.URL, error) { return url.URL{}, nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var entries []Entry
			original := &http.Response{StatusCode: 503, Body: http.NoBody, Header: http.Header{"Location": {"/private-marker"}}}
			cause := &url.Error{Op: "Get", URL: "https://provider.test/private-marker", Err: io.EOF}
			transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) { return original, cause }), &StructuredHook{LogFunc: func(e Entry) { entries = append(entries, e) }}, WithURLRedactor(tt.policy)))
			req, _ := http.NewRequestWithContext(t.Context(), "GET", cause.URL, nil)
			req.Header.Set("Referer", "/private-marker")
			resp, err := transport.RoundTrip(req)
			if resp != original || err != cause { //nolint:errorlint // identity: the same error, not one that wraps it
				t.Fatal("policy failure changed wire outcome")
			}
			_ = resp.Body.Close()
			if len(entries) != 2 || entries[1].StatusCode != 503 {
				t.Fatalf("entries=%+v", entries)
			}
			for _, entry := range entries {
				entryText := fmt.Sprint(entry)
				if strings.Contains(entryText, "private-marker") || entry.URL != Redacted || entry.Method != "GET" {
					t.Fatalf("entry=%+v", entry)
				}
			}
		})
	}
	_, err := New(http.DefaultTransport, nil, WithURLRedactor(nil))
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Fatalf("nil policy: %v", err)
	}
}

func TestLoggingURLPolicyDetachment(t *testing.T) {
	hook := &httpxtest.LogRecorder{}
	var retained url.URL
	policy := func(u url.URL) (url.URL, error) {
		unexpected := u.RawPath != "" || u.User != nil || u.Fragment != "" || u.Query().Get("token") != Redacted
		if unexpected {
			t.Fatalf("policy input not sanitized: %+v", u)
		}
		retained = u
		u.Path = "/route"
		u.RawPath = "/private-marker"
		u.User = url.UserPassword("user", "private-marker")
		u.RawQuery = "token=private-marker"
		u.Fragment = "private-marker"
		return u, nil
	}
	response := &http.Response{StatusCode: 200, Header: http.Header{"X-Test": {"wire"}}, Body: http.NoBody}
	transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) { return response, nil }), hook, WithURLRedactor(policy)))
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://user:private-marker@provider.test/%70rivate-marker?token=private-marker#private-marker", nil)
	req.Header.Set("X-Test", "wire")
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	unexpected := hook.Req.URL.RawPath != "" || hook.Req.URL.Path != "/route" || strings.Contains(hook.Req.URL.String(), "private-marker")
	if unexpected {
		t.Fatalf("snapshot URL=%+v", hook.Req.URL)
	}
	retained.Path, retained.Host = "mutated", "mutated"
	if hook.Req.URL.Host != "provider.test" {
		t.Fatal("policy retained snapshot alias")
	}
	hook.Req.URL.Path = "/hook"
	hook.Req.Header.Set("X-Test", "hook")
	hook.Resp.Header.Set("X-Test", "hook")
	unexpected = req.URL.Path != "/private-marker" || req.Header.Get("X-Test") != "wire" || response.Header.Get("X-Test") != "wire"
	if unexpected {
		t.Fatal("hook can mutate live request/response")
	}
}

func TestLoggingURLPolicyConcurrent(t *testing.T) {
	var mu sync.Mutex
	var entries []Entry
	transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 200, Body: http.NoBody}
		return response, nil
	}), &StructuredHook{LogFunc: func(e Entry) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, e)
	}}, WithURLRedactor(privateRoute)))
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://provider.test/private-marker", nil)
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Error(closeErr)
				}
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if len(entries) != 40 {
		t.Fatalf("entries=%d", len(entries))
	}
	for _, entry := range entries {
		entryText := fmt.Sprint(entry)
		if strings.Contains(entryText, "private-marker") {
			t.Fatalf("entry=%+v", entry)
		}
	}
}

func TestLoggingRedactsHookSnapshots(t *testing.T) {
	var sent *http.Request
	base := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = r
		h := http.Header{}
		h.Set("Set-Cookie", "session=abc")
		h.Set("X-Request-Id", "r-1")
		response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader("payload")), Request: r}
		return response, nil
	})
	hook := &httpxtest.LogRecorder{}
	lt := httpxtest.Must(New(base, hook, WithSensitiveHeaders("x-tenant"), WithSensitiveQueryParams("Account")))

	target := "https://user:pass@api.example.com/v1?access_token=t0k&account=a1&page=2"
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("body")))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header["x-api-key"] = []string{"k"} // non-canonical write
	req.Header.Set("X-Tenant", "t1")
	req.Header.Set("Accept", "application/json")

	resp, err := lt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	// The wire request and the caller's response are untouched.
	authorization := sent.Header.Get("Authorization")
	if authorization != "Bearer secret" || sent.URL.User == nil {
		t.Fatal("redaction must not modify the request sent upstream")
	}
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "payload" {
		t.Fatalf("caller body consumed or replaced: %q", b)
	}

	for name, want := range map[string]string{
		"Authorization": Redacted,
		"X-Api-Key":     Redacted,
		"X-Tenant":      Redacted,
		"Accept":        "application/json",
	} {
		got := hook.Req.Header.Get(name)
		if got != want {
			t.Errorf("request header %s = %q, want %q", name, got, want)
		}
	}
	if hook.Req.URL.User != nil {
		t.Error("URL userinfo reached the hook")
	}
	q := hook.Req.URL.Query()
	unexpected := q.Get("access_token") != Redacted || q.Get("account") != Redacted || q.Get("page") != "2"
	if unexpected {
		t.Errorf("query redaction wrong: %v", q)
	}
	if hook.Req.Body != http.NoBody {
		t.Error("request snapshot must not carry a body")
	}
	got := hook.Resp.Header.Get("Set-Cookie")
	if got != Redacted {
		t.Errorf("Set-Cookie = %q", got)
	}
	got = hook.Resp.Header.Get("X-Request-Id")
	if got != "r-1" {
		t.Errorf("X-Request-Id = %q", got)
	}
	if hook.Resp.Body != http.NoBody {
		t.Error("response snapshot must not carry a body")
	}
}

func TestLoggingReportsTransportErrors(t *testing.T) {
	boom := errors.New("dial failed")
	hook := &httpxtest.LogRecorder{}
	lt := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, boom }), hook))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/", nil)
	resp, err := lt.RoundTrip(req)
	if resp != nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	unexpected := hook.Err == nil || hook.Err.Error() != boom.Error() || hook.Resp != nil
	if unexpected {
		t.Fatalf("hook should receive detached error text and no response, got resp=%v err=%v", hook.Resp, hook.Err)
	}
	unexpected = errors.Is(hook.Err, boom) || errors.Unwrap(hook.Err) != nil
	if unexpected {
		t.Fatal("hook can recover the original transport error")
	}
}

func TestLoggingRedactsUnparseableQuery(t *testing.T) {
	hook := &httpxtest.LogRecorder{}
	lt := httpxtest.Must(New(httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}
		return response, nil
	}), hook))

	req := &http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "https", Host: "h", RawQuery: "token=%zz"}, Header: http.Header{}}
	resp, err := lt.RoundTrip(req)
	if resp != nil {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			t.Error(closeErr)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if hook.Req.URL.RawQuery != Redacted {
		t.Errorf("unparseable query must be redacted whole, got %q", hook.Req.URL.RawQuery)
	}
}

// A query the transport shows without parsing it is one that parsing would
// have left as written.
func TestLoggingShowsOnlyQueriesItWouldNotRedact(t *testing.T) {
	many := strings.Repeat("a=1&", maxScannedParams) + "b=2"
	tests := []struct {
		name  string
		opts  []Option
		query string
		shown bool   // without parsing
		want  string // what the entry shows
	}{
		{"ordinary", nil, "expand=team&fields=name", true, "expand=team&fields=name"},
		{"no value", nil, "flag", true, "flag"},
		{"an empty parameter", nil, "a=1&&b=2", true, "a=1&&b=2"},
		{"escapes", nil, "q=a%20b&x=1+2&n%61me=v", true, "q=a%20b&x=1+2&n%61me=v"},
		{"a listed credential", nil, "page=1&access_token=s3cret", false, "access_token=%5BREDACTED%5D&page=1"},
		{"a credential by a word", nil, "page=1&sessionToken=s3cret", false, "page=1&sessionToken=%5BREDACTED%5D"},
		{"an escaped credential name", nil, "%74oken=s3cret", false, "token=%5BREDACTED%5D"},
		{"a semicolon", nil, "a=1;token=s3cret", false, Redacted},
		{"a malformed name", nil, "%zz=s3cret", false, Redacted},
		{"a malformed value", nil, "a=%zz", false, Redacted},
		{"a word the caller shows", []Option{WithLoggedQueryParams("pageToken")}, "pageToken=next", true, "pageToken=next"},
		{"a name the caller hides", []Option{WithSensitiveQueryParams("Ticket")}, "ticket=s3cret", false, "ticket=%5BREDACTED%5D"},
		{"more than it reads", nil, many, false, many},
		{"a credential past what it reads", nil, many + "&token=s3cret", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lt := httpxtest.Must(New(httpxtest.RoundTripFunc(okResponse), nil, tt.opts...))
			shown := lt.showsQuery(tt.query)
			if shown != tt.shown {
				t.Errorf("showsQuery = %v, want %v", shown, tt.shown)
			}
			parsed := lt.redactQuery(tt.query)
			if shown && parsed != tt.query {
				t.Errorf("shows a query that parsing redacts as %q", parsed)
			}
			got := lt.redactURLCredentials(url.URL{Scheme: "https", Host: "h", RawQuery: tt.query}).RawQuery
			if strings.Contains(got, "s3cret") {
				t.Errorf("the entry shows the secret: %q", got)
			}
			if tt.want != "" && got != tt.want {
				t.Errorf("the entry shows %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStructuredLoggingHook(t *testing.T) {
	var entries []Entry
	hook := &StructuredHook{LogFunc: func(e Entry) { entries = append(entries, e) }}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com/path", nil)
	req.Header.Set("Content-Type", "application/json")
	hook.LogRequest(req)
	hook.LogResponse(req, &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}, 100*time.Millisecond, nil)
	hook.LogResponse(req, nil, time.Millisecond, errors.New("connection refused"))

	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}
	e := entries[0]
	if e.Type != "request" || e.Method != "GET" || e.URL != "http://example.com/path" || e.ContentType != "application/json" {
		t.Errorf("request entry: %+v", e)
	}
	e = entries[1]
	if e.Type != "response" || e.StatusCode != 200 || e.Duration != 100*time.Millisecond || e.Error != "" {
		t.Errorf("response entry: %+v", e)
	}
	e = entries[2]
	if e.StatusCode != 0 || e.Error != "connection refused" {
		t.Errorf("error entry: %+v", e)
	}
}

func TestStructuredLoggingHookWithoutLogFunc(t *testing.T) {
	hook := &StructuredHook{}
	hook.LogRequest(nil)
	hook.LogResponse(nil, nil, 0, nil)
}

// Credentials outside the request URL's query and the sensitive headers —
// fragments, URL-valued headers, a redirect response, error text, a rejected
// origin — never reach a logging hook.
func TestLoggingRedactsResidualCredentialSurfaces(t *testing.T) {
	const secret = "credential-marker"
	t.Run("URL-valued headers and fragments", func(t *testing.T) {
		var entries []Entry
		lt := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 302, Header: http.Header{
				"Location":         {"https://example.test/callback?code=" + secret},
				"Content-Location": {"https://user:" + secret + "@example.test/x"},
			}, Body: http.NoBody}
			return response, nil
		}), &StructuredHook{LogFunc: func(e Entry) { entries = append(entries, e) }}))
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/#access_token="+secret, nil)
		r.Header.Set("Referer", "https://example.test/?access_token="+secret)
		resp, err := lt.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		for _, e := range entries {
			s := fmt.Sprint(e)
			if strings.Contains(s, secret) {
				t.Errorf("%s entry logged the credential: %+v", e.Type, e)
			}
		}
	})
	t.Run("redirect response", func(t *testing.T) {
		h := &httpxtest.LogRecorder{}
		lt := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 200, Body: http.NoBody}
			return response, nil
		}), h))
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/landing", nil)
		r.Response = &http.Response{Header: http.Header{"Set-Cookie": {secret}}, Body: io.NopCloser(strings.NewReader(secret))}
		resp, err := lt.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if h.Req.Response != nil {
			t.Error("the request snapshot carries the redirect response and its body")
		}
	})
	t.Run("error text", func(t *testing.T) {
		h := &httpxtest.LogRecorder{}
		original := &url.Error{Op: "Get", URL: "https://example.test/?token=" + secret, Err: io.EOF}
		lt := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, original
		}), h))
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://user:"+secret+"@example.test/", nil)
		err := httpxtest.SendRequest(lt, r)
		if err != original || !errors.Is(err, io.EOF) { //nolint:errorlint // identity: the same error, not one that wraps it
			t.Fatalf("the caller received %v, want the original error", err)
		}
		var hookURL *url.Error
		unexpected := strings.Contains(h.Err.Error(), secret) || errors.Unwrap(h.Err) != nil || errors.As(h.Err, &hookURL)
		if unexpected {
			t.Errorf("hook error %q: want detached redacted text with no original cause", h.Err)
		}
	})
	t.Run("rejected origin", func(t *testing.T) {
		for _, raw := range []string{"https://user:" + secret + "@example.test/", "https://user:" + secret + "@example.test:bad/"} {
			_, err := origin.Parse(raw)
			unexpected := err == nil || strings.Contains(err.Error(), secret)
			if unexpected {
				t.Errorf("origin.Parse error %v repeats the credential", err)
			}
		}
	})
	t.Run("nil provider", func(t *testing.T) {
		_, err := auth.New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, io.EOF
		}), auth.Binding{URL: "https://user:" + secret + "@example.test/"})
		unexpected := err == nil || strings.Contains(err.Error(), secret)
		if unexpected {
			t.Fatalf("nil-provider error repeats the credential: %v", err)
		}
	})
}

// loggedResponseHeader returns what a hook records of one response header, and
// fails the test if the caller's response changed.
func loggedResponseHeader(t *testing.T, name, value string, opts ...Option) string {
	t.Helper()
	var logged string
	hook := &StructuredHook{LogFunc: func(e Entry) {
		if e.Type == "response" {
			logged = e.Headers[name]
		}
	}}
	transport := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{name: {value}}, Body: http.NoBody}
		return response, nil
	}), hook, opts...))
	req := httpxtest.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/items", nil))
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	received := resp.Header.Get(name)
	if received != value {
		t.Errorf("the caller received %s: %s, want %s", name, received, value)
	}
	return logged
}

func TestURLsInResponseHeadersAreRedacted(t *testing.T) {
	const secret = "credential-marker"
	for name, value := range map[string]string{
		"Content-Location": "https://api.example.com/items?access_token=" + secret,
		"Link":             "<https://api.example.com/items?page=2&access_token=" + secret + `>; rel="next"`,
		"Refresh":          "5; url=https://api.example.com/status?token=" + secret,
	} {
		t.Run(name, func(t *testing.T) {
			// Naming the header shows its text, never its URLs' credentials.
			for _, opts := range [][]Option{nil, {WithLoggedHeaders(name)}} {
				logged := loggedResponseHeader(t, name, value, opts...)
				if logged == "" || strings.Contains(logged, secret) {
					t.Errorf("the response entry logs %s: %s", name, logged)
				}
			}
			logged := loggedResponseHeader(t, name, value, WithSensitiveHeaders(name))
			if logged != Redacted {
				t.Errorf("a sensitive %s is logged as %s, want %s", name, logged, Redacted)
			}
		})
	}
}

func TestLoggingRedactsURLsInsideLinkAndRefresh(t *testing.T) {
	tests := []struct {
		name   string
		header string
		value  string
		want   string
	}{
		{
			"two targets", "Link",
			`<https://api.example.com/items?page=2&token=s3cret>; rel="next", <https://api.example.com/items?token=s3cret>; rel="last"`,
			`<https://api.example.com/items?page=2&token=%5BREDACTED%5D>; rel="next", <https://api.example.com/items?token=%5BREDACTED%5D>; rel="last"`,
		},
		{"relative target", "Link", `</items?token=s3cret>; rel=next`, `</items?token=%5BREDACTED%5D>; rel=next`},
		{"userinfo and fragment", "Link", `<https://user:s3cret@example.com/a#s3cret>`, `<https://example.com/a>`},
		{"a comma and a semicolon in the target", "Link", `</items?ids=1,2;3&token=s3cret>; rel="next"`, `</items?[REDACTED]>; rel="next"`},
		{"no credential", "Link", `</items?page=2>;rel="next" ; title="a, <b>; c" ,</items?page=9>; rel="last"; crossorigin`, `</items?page=2>;rel="next" ; title="a, <b>; c" ,</items?page=9>; rel="last"; crossorigin`},
		{"anchor", "Link", `</items>; rel="next"; anchor="https://example.com/a?token=s3cret"; title="A"`, `</items>; rel="next"; anchor="https://example.com/a?token=%5BREDACTED%5D"; title="A"`},
		{"anchor in another case, spaced", "Link", `</items>; ANCHOR = "/a?token=s3cret"`, `</items>; ANCHOR = "/a?token=%5BREDACTED%5D"`},
		{"anchor with a quoted pair", "Link", `</items>; anchor="/a?q=\"&\token=s3cret"`, `</items>; anchor="/a?q=%22&token=%5BREDACTED%5D"`},
		{"unquoted anchor", "Link", `</items>; anchor=#s3cret; rel=next`, `</items>; anchor=; rel=next`},
		{"anchor after a value that quotes one", "Link", `</items>; title="; anchor="; anchor="/a?token=s3cret"`, `</items>; title="; anchor="; anchor="/a?token=%5BREDACTED%5D"`},
		{"unparseable target", "Link", `<https://example.com:port/?token=s3cret>; rel="next", </b>; rel="last"`, `<[REDACTED]>; rel="next", </b>; rel="last"`},
		{"bare URL", "Link", `https://example.com/?token=s3cret`, Redacted},
		{"unclosed target", "Link", `</a>; rel="prev", <https://example.com/?token=s3cret`, Redacted},
		{"unclosed quoted value", "Link", `</a>; anchor="/a?token=s3cret`, Redacted},
		{"anchor URL without quotes", "Link", `</a>; anchor=https://example.com/?a;token=s3cret`, Redacted},
		{"text after a link", "Link", `</a> https://example.com/?token=s3cret`, Redacted},

		{"bare seconds", "Refresh", `5`, `5`},
		{"seconds and a separator", "Refresh", `5;`, `5;`},
		{"url=", "Refresh", `5; url=https://example.com/a?token=s3cret`, `5; url=https://example.com/a?token=%5BREDACTED%5D`},
		{"url= in another case, spaced", "Refresh", `0.5 ;URL = /a?token=s3cret`, `0.5 ;URL = /a?token=%5BREDACTED%5D`},
		{"comma", "Refresh", `5, https://example.com/a?token=s3cret`, `5, https://example.com/a?token=%5BREDACTED%5D`},
		{"space", "Refresh", `5 /a?token=s3cret`, `5 /a?token=%5BREDACTED%5D`},
		{"double quotes", "Refresh", `5; url="/a?token=s3cret"`, `5; url="/a?token=%5BREDACTED%5D"`},
		{"single quotes without url=", "Refresh", `5; '/a?token=s3cret'`, `5; '/a?token=%5BREDACTED%5D'`},
		{"unclosed quote", "Refresh", `5; url="/a?token=s3cret`, `5; url="/a?token=%5BREDACTED%5D`},
		{"unparseable URL", "Refresh", `5; url=https://example.com:port/?token=s3cret`, `5; url=[REDACTED]`},
		{"text after the closing quote", "Refresh", `5; url="/a"?token=s3cret`, Redacted},
		{"no seconds", "Refresh", `url=https://example.com/?token=s3cret`, Redacted},
		{"no separator", "Refresh", `5https://example.com/?token=s3cret`, Redacted},
	}
	for _, tt := range tests {
		t.Run(tt.header+" "+tt.name, func(t *testing.T) {
			got := loggedResponseHeader(t, tt.header, tt.value)
			if got != tt.want {
				t.Errorf("logged %s: %s\nwant %s", tt.header, got, tt.want)
			}
		})
	}
}

func TestLoggingRedactsEveryErrorURL(t *testing.T) {
	for _, cause := range []error{
		errors.Join(
			&url.Error{Op: "Get", URL: "https://first.example/?token=first-secret", Err: io.EOF},
			&url.Error{Op: "Get", URL: "https://second.example/?code=second-secret", Err: io.ErrUnexpectedEOF},
		),
		errors.Join(
			&url.Error{Op: "Get", URL: "/first?token=first-secret", Err: io.EOF},
			&url.Error{Op: "Get", URL: "/second?code=second-secret", Err: io.ErrUnexpectedEOF},
		),
		errors.Join(
			&url.Error{Op: "Get", URL: "/callback?token=first-secret-remaining-secret", Err: io.EOF},
			&url.Error{Op: "Get", URL: "/callback?token=first-secret", Err: io.ErrUnexpectedEOF},
		),
		fmt.Errorf("redirect target https://other.example/callback?code=test-secret rejected: %w", io.EOF),
		fmt.Errorf("proxy HTTPS://user:test-secret@other.example/request failed: %w", io.EOF),
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			hook := &httpxtest.LogRecorder{}
			tr := httpxtest.Must(New(httpxtest.RoundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, cause
			}), hook))
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example/items", nil)
			got := httpxtest.SendRequest(tr, req)
			if got != cause || !errors.Is(got, io.EOF) { //nolint:errorlint // identity: the same error, not one that wraps it
				t.Fatal("redaction changed the caller's error or lost its cause")
			}
			var hookURL *url.Error
			err := errors.Unwrap(hook.Err)
			if err != nil || errors.Is(hook.Err, cause) || errors.As(hook.Err, &hookURL) {
				t.Fatal("hook can recover an original credential-bearing cause")
			}
			msg := hook.Err.Error()
			if strings.Contains(msg, "secret") {
				t.Fatalf("hook error contains credentials: %s", hook.Err)
			}
		})
	}
}

func TestLoggingHookOrNoop(t *testing.T) {
	// Passing nil should return a usable noop hook internally
	hook := hookOrNoop(nil)

	// Should not panic
	hook.LogRequest(nil)
	hook.LogResponse(nil, nil, 0, nil)
}
