//go:build integration

package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/retry"
)

var ctx = context.Background()

type reqTestUser struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func TestGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Alice"})
	}))
	defer srv.Close()

	user, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if user.ID != 1 || user.Name != "Alice" {
		t.Errorf("expected {1, Alice}, got %+v", user)
	}

	// Body should still be readable.
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if len(body) == 0 {
		t.Error("expected body to be re-readable")
	}
}

func TestPost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		ct := r.Header.Get("Content-Type")
		if ct != "application/json" {
			t.Errorf("expected Content-Type application/json, got %s", ct)
		}

		var input reqTestUser
		json.NewDecoder(r.Body).Decode(&input)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 42, Name: input.Name})
	}))
	defer srv.Close()

	created, resp, err := httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, reqTestUser{Name: "Bob"})
	if err != nil {
		t.Fatalf("Post failed: %v", err)
	}
	resp.Body.Close()
	if created.ID != 42 || created.Name != "Bob" {
		t.Errorf("expected {42, Bob}, got %+v", created)
	}
}

func TestPut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Updated"})
	}))
	defer srv.Close()

	user, resp, err := httpx.Put[reqTestUser](ctx, srv.Client(), srv.URL, reqTestUser{Name: "Updated"})
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "Updated" {
		t.Errorf("expected Updated, got %s", user.Name)
	}
}

func TestPatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("expected PATCH, got %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Patched"})
	}))
	defer srv.Close()

	user, resp, err := httpx.Patch[reqTestUser](ctx, srv.Client(), srv.URL, reqTestUser{Name: "Patched"})
	if err != nil {
		t.Fatalf("Patch failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "Patched" {
		t.Errorf("expected Patched, got %s", user.Name)
	}
}

func TestDelete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	resp, err := httpx.Delete(ctx, srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Errorf("expected 204, got %d", resp.StatusCode)
	}
}

// upperCodec decodes a media type of its own, upper-casing the name, so a
// test can tell its decoding from the JSON codec's.
type upperCodec struct{ contentType string }

func (c upperCodec) ContentType() string      { return c.contentType }
func (upperCodec) Encode(any) ([]byte, error) { return nil, errors.ErrUnsupported }
func (upperCodec) Decode(data []byte, v any) error {
	err := json.Unmarshal(data, v)
	if err != nil {
		return err
	}
	user, ok := v.(*reqTestUser)
	if !ok {
		return errors.ErrUnsupported
	}
	user.Name = strings.ToUpper(user.Name)
	return nil
}

func TestGet_DecodesByMediaType(t *testing.T) {
	const (
		jsonUser = `{"id":1,"name":"Alice"}`
		xmlUser  = `<user><ID>1</ID><Name>Alice</Name></user>`
		vendor   = "application/vnd.acme+json"
	)
	tests := []struct {
		name        string
		contentType string
		body        string
		codecs      []httpx.Codec // nil: the built-in JSON and XML
		wantName    string        // empty: ErrNoCodec
	}{
		{name: "JSON", contentType: "application/json", body: jsonUser, wantName: "Alice"},
		{name: "a +json type", contentType: "application/vnd.api+json", body: jsonUser, wantName: "Alice"},
		{name: "another +json type", contentType: "application/hal+json", body: jsonUser, wantName: "Alice"},
		{name: "a +json type in another case with a parameter", contentType: "Application/HAL+JSON; charset=utf-8", body: jsonUser, wantName: "Alice"},
		{name: "text/json", contentType: "text/json", body: jsonUser, wantName: "Alice"},
		{name: "XML", contentType: "application/xml", body: xmlUser, wantName: "Alice"},
		{name: "a +xml type", contentType: "application/atom+xml", body: xmlUser, wantName: "Alice"},
		{name: "text/xml", contentType: "text/xml", body: xmlUser, wantName: "Alice"},

		{name: "an unrelated type", contentType: "text/plain", body: jsonUser},
		{name: "another suffix", contentType: "application/problem+cbor", body: jsonUser},
		{name: "json without the suffix's plus", contentType: "application/notjson", body: jsonUser},
		{name: "a malformed +json type", contentType: "application/hal+json; charset", body: jsonUser},
		{name: "no Content-Type", body: jsonUser},

		{name: "JSON selected, a +json type", contentType: vendor, body: jsonUser, codecs: []httpx.Codec{httpx.JSON}, wantName: "Alice"},
		{name: "XML selected, a +json type", contentType: vendor, body: jsonUser, codecs: []httpx.Codec{httpx.XML}},
		{name: "JSON selected, text/xml", contentType: "text/xml", body: xmlUser, codecs: []httpx.Codec{httpx.JSON}},
		{name: "the type's own codec selected after JSON", contentType: vendor, body: jsonUser, codecs: []httpx.Codec{httpx.JSON, upperCodec{vendor}}, wantName: "ALICE"},
		{name: "a +json type's codec does not decode another", contentType: "application/hal+json", body: jsonUser, codecs: []httpx.Codec{upperCodec{vendor}}},
		{name: "a +json type's codec does not decode JSON", contentType: "application/json", body: jsonUser, codecs: []httpx.Codec{upperCodec{vendor}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = nil // Keep net/http from guessing one.
				if tt.contentType != "" {
					w.Header().Set("Content-Type", tt.contentType)
				}
				_, err := io.WriteString(w, tt.body)
				if err != nil {
					t.Errorf("writing the response: %v", err)
				}
			}))
			defer srv.Close()
			var opts []httpx.DecodeOption
			if tt.codecs != nil {
				opts = append(opts, httpx.WithResponseCodecs(tt.codecs...))
			}

			user, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL, opts...)
			if resp == nil {
				t.Fatalf("no response: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if tt.wantName == "" {
				if !errors.Is(err, httpx.ErrNoCodec) {
					t.Fatalf("decoded %+v, err = %v, want ErrNoCodec", user, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			want := reqTestUser{ID: 1, Name: tt.wantName}
			if user != want {
				t.Fatalf("decoded %+v, want %+v", user, want)
			}
		})
	}
}

// An empty 200 carries nothing to decode, so it needs no media type.
func TestGet_EmptyBodyWithoutContentType(t *testing.T) {
	srv := respondWith(t, http.StatusOK, "", "")

	user, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	if err != nil || resp.StatusCode != http.StatusOK || user != (reqTestUser{}) {
		t.Fatalf("Get = %+v, %v; want the zero value and no error", user, err)
	}
}

func TestGet_MultipleTypes(t *testing.T) {
	type Widget struct {
		Serial string `json:"serial"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Alice"})
		case "/widget":
			json.NewEncoder(w).Encode(Widget{Serial: "ABC123"})
		}
	}))
	defer srv.Close()

	user, _, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL+"/user")
	if err != nil {
		t.Fatalf("Get user failed: %v", err)
	}
	if user.Name != "Alice" {
		t.Errorf("expected Alice, got %s", user.Name)
	}

	widget, _, err := httpx.Get[Widget](ctx, srv.Client(), srv.URL+"/widget")
	if err != nil {
		t.Fatalf("Get widget failed: %v", err)
	}
	if widget.Serial != "ABC123" {
		t.Errorf("expected ABC123, got %s", widget.Serial)
	}
}

func TestGet_WithFullStack(t *testing.T) {
	var requestCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requestCount.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		authorization := r.Header.Get("Authorization")
		if authorization != "Bearer test-token" {
			t.Error("expected auth header")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=3600")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Alice"})
	}))
	defer srv.Close()

	client := httpxtest.Must(httpx.NewClient(
		httpx.WithRetry(
			retry.WithMaxAttempts(3),
			retry.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 1.0),
		),
		httpx.WithCache(nil),
		httpx.WithAuth(srv.URL, auth.NewBearer("test-token")),
		httpx.WithCompression(),
	))

	// First request: 503 -> retry -> 200.
	user, resp, err := httpx.Get[reqTestUser](ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "Alice" {
		t.Errorf("expected Alice, got %s", user.Name)
	}
	n := requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 requests (503 + retry), got %d", requestCount.Load())
	}

	// Second request: cache hit.
	user2, resp2, err := httpx.Get[reqTestUser](ctx, client, srv.URL)
	if err != nil {
		t.Fatalf("Get cached failed: %v", err)
	}
	resp2.Body.Close()
	if user2.Name != "Alice" {
		t.Errorf("expected Alice, got %s", user2.Name)
	}
	n = requestCount.Load()
	if n != 2 {
		t.Errorf("expected 2 total requests (cache hit), got %d", requestCount.Load())
	}
}

func TestDo_CustomRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xCustom := r.Header.Get("X-Custom")
		if xCustom != "value" {
			t.Error("expected custom header")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "Custom"})
	}))
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header.Set("X-Custom", "value")

	user, resp, err := httpx.Do[reqTestUser](srv.Client(), req)
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "Custom" {
		t.Errorf("expected Custom, got %s", user.Name)
	}
}

func TestPost_NilBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: "NoBody"})
	}))
	defer srv.Close()

	user, resp, err := httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, nil)
	if err != nil {
		t.Fatalf("Post nil body failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "NoBody" {
		t.Errorf("expected NoBody, got %s", user.Name)
	}
}

func TestPost_ReaderBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: string(body)})
	}))
	defer srv.Close()

	user, resp, err := httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, strings.NewReader("raw-data"))
	if err != nil {
		t.Fatalf("Post reader body failed: %v", err)
	}
	resp.Body.Close()
	if user.Name != "raw-data" {
		t.Errorf("expected raw-data, got %s", user.Name)
	}
}

// received is one request as an origin saw it.
type received struct {
	method, contentType, body string
}

// recordRequests answers the first failures requests with a 503 and the rest
// with a 204. The function it returns lists what it received.
func recordRequests(t *testing.T, failures int) (*httptest.Server, func() []received) {
	t.Helper()
	var mu sync.Mutex
	var requests []received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading the request body: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, received{method: r.Method, contentType: r.Header.Get("Content-Type"), body: string(body)})
		if len(requests) <= failures {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	all := func() []received {
		mu.Lock()
		defer mu.Unlock()
		seen := slices.Clone(requests)
		return seen
	}
	return srv, all
}

func TestRequestBodiesByType(t *testing.T) {
	const (
		jsonType = "application/json"
		formType = "application/x-www-form-urlencoded"
		refused  = "refused" // ErrInvalidConfig, before a request is sent
	)
	form := url.Values{"scope": {"read", "write"}, "client": {"a b"}}
	type send func(context.Context, *http.Client, string, any, ...httpx.DecodeOption) (struct{}, *http.Response, error)
	for method, call := range map[string]send{
		http.MethodPost:   httpx.Post[struct{}],
		http.MethodPut:    httpx.Put[struct{}],
		http.MethodPatch:  httpx.Patch[struct{}],
		httpx.MethodQuery: httpx.Query[struct{}],
	} {
		// Built for each method: sending a reader spends it.
		tests := []struct {
			name      string
			body      any
			wantType  string
			wantBody  string
			queryType string // the Content-Type Query sends, where it differs
		}{
			{name: "struct", body: reqTestUser{ID: 1, Name: "Bob"}, wantType: jsonType, wantBody: `{"id":1,"name":"Bob"}`},
			{name: "pointer to a struct", body: &reqTestUser{ID: 1, Name: "Bob"}, wantType: jsonType, wantBody: `{"id":1,"name":"Bob"}`},
			{name: "map", body: map[string]int{"n": 1}, wantType: jsonType, wantBody: `{"n":1}`},
			{name: "string", body: "str", wantType: jsonType, wantBody: `"str"`},
			{name: "json.RawMessage", body: json.RawMessage(`{"raw":true}`), wantType: jsonType, wantBody: `{"raw":true}`},
			{name: "url.Values", body: form, wantType: formType, wantBody: "client=a+b&scope=read&scope=write"},
			{name: "NewFormBody", body: httpx.NewFormBody(form), wantType: formType, wantBody: "client=a+b&scope=read&scope=write"},
			{name: "an empty form", body: httpx.NewFormBody(nil), wantType: formType},
			{name: "[]byte", body: []byte(`{"n":1}`), wantType: refused},
			{name: "a nil []byte", body: []byte(nil), wantType: refused},
			{name: "io.Reader", body: strings.NewReader(`{"n":1}`), wantBody: `{"n":1}`, queryType: jsonType},
			{name: "NewBody", body: httpx.NewBody("text/csv", strings.NewReader("a,b")), wantType: "text/csv", wantBody: "a,b"},
			{name: "nil", queryType: refused},
			{name: "a nil pointer", body: (*reqTestUser)(nil), queryType: refused},
			{name: "a nil *Body", body: (*httpx.Body)(nil), queryType: refused},
			{name: "a nil pointer that is a reader", body: (*bytes.Buffer)(nil), queryType: refused},
		}
		for _, tt := range tests {
			t.Run(method+" "+tt.name, func(t *testing.T) {
				srv, requests := recordRequests(t, 0)
				want := received{method: method, contentType: tt.wantType, body: tt.wantBody}
				if method == httpx.MethodQuery && tt.queryType != "" {
					want.contentType = tt.queryType
				}

				_, resp, err := call(ctx, srv.Client(), srv.URL, tt.body)
				if resp != nil {
					closeErr := resp.Body.Close()
					if closeErr != nil {
						t.Fatal(closeErr)
					}
				}
				got := requests()
				if want.contentType == refused {
					if !errors.Is(err, httpx.ErrInvalidConfig) || len(got) != 0 {
						t.Fatalf("err = %v after %d requests, want ErrInvalidConfig before any", err, len(got))
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != 1 || got[0] != want {
					t.Fatalf("sent %+v, want %+v", got, want)
				}
			})
		}
	}
}

// The bodies the helpers encode replay on a retry, and a form can be sent
// again in a later request.
func TestEncodedBodiesReplay(t *testing.T) {
	client := httpxtest.Must(httpx.NewClient(httpx.WithRetry(
		retry.WithMaxAttempts(2),
		retry.WithBackoff(time.Millisecond, time.Millisecond, 1.0),
	)))
	defer client.CloseIdleConnections()
	for _, tt := range []struct {
		name string
		body any
		want received
	}{
		{"form", httpx.NewFormBody(url.Values{"k": {"v"}}), received{http.MethodPut, "application/x-www-form-urlencoded", "k=v"}},
		{"url.Values", url.Values{"k": {"v"}}, received{http.MethodPut, "application/x-www-form-urlencoded", "k=v"}},
		{"encoded JSON", json.RawMessage(`{"n":1}`), received{http.MethodPut, "application/json", `{"n":1}`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, requests := recordRequests(t, 1)
			for range 2 {
				_, _, err := httpx.Put[struct{}](ctx, client, srv.URL, tt.body)
				if err != nil {
					t.Fatal(err)
				}
			}
			got := requests()
			want := []received{tt.want, tt.want, tt.want} // The 503, its retry and the second call.
			if !slices.Equal(got, want) {
				t.Fatalf("sent %+v, want %+v", got, want)
			}
		})
	}
}

func TestGet_SetsAcceptHeader(t *testing.T) {
	var receivedAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":1}`)
	}))
	defer srv.Close()

	httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	if receivedAccept == "" {
		t.Error("expected Accept header to be set")
	}
}

// The origin declares more body than it sends. The status and headers
// arrived, so the read error comes back with the response.
func TestGet_ShortBodyKeepsTheResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-ID", "example-42")
		w.Header().Set("Content-Length", "64")
		fmt.Fprint(w, `{"id":1,`)
	}))
	defer srv.Close()

	_, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
	unexpected := resp == nil || resp.StatusCode != http.StatusOK || resp.Header.Get("X-Request-ID") != "example-42"
	if unexpected {
		t.Fatalf("response %+v", resp)
	}
	received, readErr := io.ReadAll(resp.Body)
	if string(received) != `{"id":1,` || !errors.Is(readErr, io.ErrUnexpectedEOF) {
		t.Fatalf("resp.Body reads %q, %v", received, readErr)
	}
	err = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPut_TypedBodySetsContentTypeAndReplays(t *testing.T) {
	var requestCount atomic.Int32
	var contentType, received atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading the request body: %v", err)
		}
		contentType.Store(r.Header.Get("Content-Type"))
		received.Store(string(body))
		n := requestCount.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reqTestUser{ID: 1, Name: string(body)})
	}))
	defer srv.Close()
	client := httpxtest.Must(httpx.NewClient(httpx.WithRetry(
		retry.WithMaxAttempts(2),
		retry.WithBackoff(time.Millisecond, time.Millisecond, 1.0),
	)))

	body := httpx.NewBody("text/csv", strings.NewReader("id,name\n1,Alice\n"))
	user, resp, err := httpx.Put[reqTestUser](ctx, client, srv.URL, body)
	if err != nil {
		t.Fatalf("Put with a typed body: %v", err)
	}
	closeErr := resp.Body.Close()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	requests := requestCount.Load()
	if requests != 2 {
		t.Fatalf("expected the 503 and a replayed retry, got %d requests", requests)
	}
	sentType := contentType.Load()
	if sentType != "text/csv" {
		t.Errorf("Content-Type = %q, want text/csv", sentType)
	}
	sent := received.Load()
	if sent != "id,name\n1,Alice\n" || user.Name != "id,name\n1,Alice\n" {
		t.Errorf("the retry sent %q, want the whole CSV", sent)
	}

	pointer := httpx.NewBody("application/x-www-form-urlencoded", strings.NewReader("a=1"))
	_, resp, err = httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, &pointer)
	if err != nil {
		t.Fatalf("Post with a *Body: %v", err)
	}
	closeErr = resp.Body.Close()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	sentType = contentType.Load()
	sent = received.Load()
	if sentType != "application/x-www-form-urlencoded" || sent != "a=1" {
		t.Errorf("a *Body was sent as %q with Content-Type %q", sent, sentType)
	}

	var absent *httpx.Body
	_, resp, err = httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, absent)
	if err != nil {
		t.Fatalf("Post with a nil *Body: %v", err)
	}
	closeErr = resp.Body.Close()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	sentType = contentType.Load()
	sent = received.Load()
	if sentType != "" || sent != "" {
		t.Errorf("a nil *Body was sent as %q with Content-Type %q", sent, sentType)
	}
}
