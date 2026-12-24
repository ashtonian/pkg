//go:build integration

package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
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

func TestGet_NonSuccessStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"not found"}`)
	}))
	defer srv.Close()

	user, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("expected nil error for 404, got %v", err)
	}
	if resp.StatusCode != 404 {
		t.Errorf("expected 404, got %d", resp.StatusCode)
	}
	// T should be zero.
	if user.ID != 0 || user.Name != "" {
		t.Errorf("expected zero value, got %+v", user)
	}
	// Body should be intact for error inspection.
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "not found") {
		t.Errorf("expected error body, got %s", string(body))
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
		codecs      []httpx.Codec // nil: every registered codec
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
				w.Header().Set("Content-Type", tt.contentType)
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

	client := must(httpx.NewClient(
		httpx.WithRetry(
			httpx.WithMaxAttempts(3),
			httpx.WithBackoff(1*time.Millisecond, 10*time.Millisecond, 1.0),
		),
		httpx.WithCache(nil),
		httpx.WithAuth(srv.URL, httpx.NewBearerTokenProvider("test-token")),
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
	client := must(httpx.NewClient(httpx.WithRetry(
		httpx.WithMaxAttempts(2),
		httpx.WithBackoff(time.Millisecond, time.Millisecond, 1.0),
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
