//go:build integration

package httpx_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/limit"
)

// respondWith serves one fixed response to every request.
func respondWith(t *testing.T, status int, contentType, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil // Keep net/http from guessing one.
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.Header().Set("X-Request-Id", "example-42")
		w.Header().Set("Location", "/elsewhere") // Read only for a redirect.
		w.WriteHeader(status)
		_, err := io.WriteString(w, body)
		if err != nil && !errors.Is(err, http.ErrBodyNotAllowed) {
			t.Errorf("writing the response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTypedHelpersReportAFailedStatus(t *testing.T) {
	const (
		refused = `{"title":"Item is locked","code":"locked"}`
		secret  = "s3cret"
	)
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		opts        []httpx.DecodeOption
		wantText    string // empty: no error
		wantProblem string // title of the *Problem the error wraps
		wantCause   error  // another error it wraps
	}{
		{name: "4xx", status: 404, contentType: "application/json", body: `{"error":"missing"}`, wantText: "httpx: GET: HTTP 404 Not Found"},
		{name: "5xx", status: 502, contentType: "text/plain", body: "upstream down", wantText: "httpx: GET: HTTP 502 Bad Gateway"},
		{name: "3xx", status: 302, body: "elsewhere", wantText: "httpx: GET: HTTP 302 Found"},
		{name: "a status with no name", status: 599, wantText: "httpx: GET: HTTP 599"},
		{name: "a problem without the option", status: 409, contentType: "application/problem+json", body: refused, wantText: "httpx: GET: HTTP 409 Conflict"},
		{
			name: "a problem", status: 409, contentType: "application/problem+json", body: refused,
			opts:     []httpx.DecodeOption{httpx.WithProblemErrors()},
			wantText: "httpx: GET: HTTP 409 Conflict", wantProblem: "Item is locked",
		},
		{
			name: "no problem where one was asked for", status: 502, contentType: "text/plain", body: "upstream down",
			opts:     []httpx.DecodeOption{httpx.WithProblemErrors()},
			wantText: "httpx: GET: HTTP 502 Bad Gateway",
		},
		{
			name: "a body over the limit", status: 500, contentType: "text/plain", body: "far too long",
			opts:     []httpx.DecodeOption{httpx.WithMaxResponseBytes(4)},
			wantText: "httpx: GET: HTTP 500 Internal Server Error", wantCause: httpx.ErrResponseTooLarge,
		},
		{
			name: "an accepted status", status: 404, contentType: "application/json", body: `{"id":7,"name":"not a user"}`,
			opts: []httpx.DecodeOption{httpx.WithAcceptedStatus(http.StatusNotFound, http.StatusGone)},
		},
		{
			name: "accepted in a second option", status: 304,
			opts: []httpx.DecodeOption{httpx.WithAcceptedStatus(http.StatusNotFound), httpx.WithAcceptedStatus(http.StatusNotModified)},
		},
		{
			name: "an accepted problem", status: 409, contentType: "application/problem+json", body: refused,
			opts: []httpx.DecodeOption{httpx.WithProblemErrors(), httpx.WithAcceptedStatus(http.StatusConflict)},
		},
		{
			name: "another status than the accepted one", status: 500,
			opts:     []httpx.DecodeOption{httpx.WithAcceptedStatus(http.StatusNotFound)},
			wantText: "httpx: GET: HTTP 500 Internal Server Error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := respondWith(t, tt.status, tt.contentType, tt.body)
			client := srv.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

			user, resp, err := httpx.Get[reqTestUser](ctx, client, srv.URL+"/?token="+secret, tt.opts...)
			if resp == nil {
				t.Fatalf("no response: %v", err)
			}
			if resp.StatusCode != tt.status || user != (reqTestUser{}) {
				t.Fatalf("status %d, value %+v", resp.StatusCode, user)
			}
			if tt.wantText == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				got, readErr := io.ReadAll(resp.Body)
				if readErr != nil || string(got) != tt.body {
					t.Fatalf("resp.Body reads %q, %v; want %q", got, readErr, tt.body)
				}
				return
			}

			statusErr, ok := errors.AsType[*httpx.StatusError](err)
			if !ok {
				t.Fatalf("err = %v, want a *StatusError", err)
			}
			requestID := statusErr.Header.Get("X-Request-Id")
			if statusErr.StatusCode != tt.status || statusErr.Method != http.MethodGet || requestID != "example-42" {
				t.Fatalf("StatusError %+v", statusErr)
			}
			text := err.Error()
			if text != tt.wantText {
				t.Fatalf("text %q, want %q", text, tt.wantText)
			}
			problem, isProblem := errors.AsType[*httpx.Problem](err)
			if isProblem != (tt.wantProblem != "") || (isProblem && problem.Title != tt.wantProblem) {
				t.Fatalf("problem %+v, want title %q", problem, tt.wantProblem)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Fatalf("err = %v, want it to wrap %v", errors.Unwrap(err), tt.wantCause)
			}
			statusErr.Header.Set("X-Request-Id", "changed")
			requestID = resp.Header.Get("X-Request-Id")
			if requestID != "example-42" {
				t.Fatal("the error shares the response's header")
			}
		})
	}
}

// The method in the error is the one that drew the response: a 303 answers a
// POST that succeeded, and it is the GET after it that failed.
func TestStatusErrorNamesTheRedirectedMethod(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			http.Redirect(w, r, "/result", http.StatusSeeOther)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	_, _, err := httpx.Post[reqTestUser](ctx, srv.Client(), srv.URL, reqTestUser{Name: "Bob"})
	statusErr, ok := errors.AsType[*httpx.StatusError](err)
	if !ok || statusErr.Method != http.MethodGet {
		t.Fatalf("err = %v, want the GET's *StatusError", err)
	}
}

// A 101's body is the connection, which the server here keeps open and no
// context ends, so a helper that read it would never return.
func TestTypedHelpersRefuseAProtocolSwitch(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijacking: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, err = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: example\r\n\r\n")
		if err != nil {
			t.Errorf("writing the response: %v", err)
		}
		<-release
	}))
	defer srv.Close()
	defer close(release)

	_, resp, err := httpx.Get[reqTestUser](ctx, srv.Client(), srv.URL)
	statusErr, ok := errors.AsType[*httpx.StatusError](err)
	if !ok || statusErr.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("err = %v, want a *StatusError for the 101", err)
	}
	cause := errors.Unwrap(statusErr)
	if cause != nil {
		t.Fatalf("the helper read the connection: %v", cause)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || len(body) != 0 {
		t.Fatalf("replayed %q, %v; want nothing", body, err)
	}
}

func TestDeleteReportsAFailedStatus(t *testing.T) {
	const missing = `{"title":"No such item"}`
	srv := respondWith(t, http.StatusNotFound, "application/problem+json", missing)

	resp, err := httpx.Delete(ctx, srv.Client(), srv.URL)
	statusErr, ok := errors.AsType[*httpx.StatusError](err)
	if !ok || statusErr.StatusCode != http.StatusNotFound || statusErr.Method != http.MethodDelete {
		t.Fatalf("err = %v, want a *StatusError for the 404", err)
	}
	accept := resp.Request.Header.Get("Accept")
	if accept != "" {
		t.Fatalf("Delete sent Accept %q", accept)
	}

	resp, err = httpx.Delete(ctx, srv.Client(), srv.URL, httpx.WithProblemErrors())
	problem, ok := errors.AsType[*httpx.Problem](err)
	if !ok || problem.Title != "No such item" {
		t.Fatalf("err = %v, want the *Problem", err)
	}
	accept = resp.Request.Header.Get("Accept")
	if !strings.Contains(accept, "application/problem+json") {
		t.Fatalf("Delete with problem errors sent Accept %q", accept)
	}

	resp, err = httpx.Delete(ctx, srv.Client(), srv.URL, httpx.WithAcceptedStatus(http.StatusNotFound))
	if err != nil {
		t.Fatalf("an accepted 404: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != missing {
		t.Fatalf("resp.Body reads %q, %v", got, err)
	}

	_, err = httpx.Delete(ctx, srv.Client(), srv.URL, httpx.WithMaxResponseBytes(0))
	if !errors.Is(err, httpx.ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

// Whatever the outcome, a caller that drops the response keeps neither its
// connection nor its limiter slot.
func TestDroppedResponsesReleaseTheLimiter(t *testing.T) {
	large := strings.Repeat("x", 1<<20) // More than a connection buffers.
	call := func(client *http.Client, url string, opts ...httpx.DecodeOption) error {
		_, _, err := httpx.Get[reqTestUser](ctx, client, url, opts...)
		return err
	}
	remove := func(client *http.Client, url string, opts ...httpx.DecodeOption) error {
		_, err := httpx.Delete(ctx, client, url, opts...)
		return err
	}
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		opts        []httpx.DecodeOption
		do          func(*http.Client, string, ...httpx.DecodeOption) error
	}{
		{name: "failed status", status: 500, contentType: "application/json", body: large, do: call},
		{name: "accepted status", status: 404, contentType: "application/json", body: large, opts: []httpx.DecodeOption{httpx.WithAcceptedStatus(404)}, do: call},
		{name: "bodyless success", status: 205, body: large, do: call},
		{name: "no codec", status: 200, contentType: "text/plain", body: large, do: call},
		{name: "over the limit", status: 200, contentType: "application/json", body: large, opts: []httpx.DecodeOption{httpx.WithMaxResponseBytes(16)}, do: call},
		{name: "undecodable", status: 200, contentType: "application/json", body: large, do: call},
		{name: "decoded", status: 200, contentType: "application/json", body: `{"id":1}`, do: call},
		{name: "deleted", status: 200, contentType: "application/json", body: large, do: remove},
		{name: "delete that failed", status: 500, contentType: "text/plain", body: large, do: remove},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				w.WriteHeader(tt.status)
				// The client closes an oversized body early, which fails this write.
				_, _ = io.WriteString(w, tt.body)
			}))
			defer srv.Close()
			client := httpxtest.Must(httpx.NewClient(httpx.WithConcurrencyLimit(1, limit.WithAcquireTimeout(5*time.Second))))
			defer client.CloseIdleConnections()

			for i := range 3 {
				err := tt.do(client, srv.URL, tt.opts...)
				if errors.Is(err, limit.ErrAcquireTimeout) {
					t.Fatalf("call %d: the response before it still holds the limiter's slot", i)
				}
			}
		})
	}
}
