//go:build integration

package httpx_test

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/cache"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
	"github.com/ashtonian/pkg/httpx/retry"
)

func TestNewStandard_RoundTripsGET(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client := httpxtest.Must(httpx.NewStandard())
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestNewStandard_HasDefaultTimeout(t *testing.T) {
	client := httpxtest.Must(httpx.NewStandard())
	if client.Timeout == 0 {
		t.Errorf("standard client must default to a non-zero Timeout")
	}
	if client.Timeout < 5*time.Second {
		t.Errorf("Timeout = %v, want a sensible default (≥5s)", client.Timeout)
	}
}

func TestNewStandard_OptOverridesTimeout(t *testing.T) {
	client := httpxtest.Must(httpx.NewStandard(httpx.WithTimeout(2 * time.Second)))
	if client.Timeout != 2*time.Second {
		t.Errorf("Timeout = %v, want 2s", client.Timeout)
	}
}

func TestNewStandard_StackIsLayered(t *testing.T) {
	// retry -> compression -> base; no cache layer by default.
	client := httpxtest.Must(httpx.NewStandard())
	stack := httpx.TransportStack(client)
	if len(stack) != 3 {
		t.Fatalf("expected retry, compression and base transports, got %d layers", len(stack))
	}
	_, ok := stack[0].(*retry.Transport)
	if !ok {
		t.Errorf("outermost layer = %T, want *retry.Transport", stack[0])
	}
	_, ok = stack[1].(*compress.Transport)
	if !ok {
		t.Errorf("middle layer = %T, want *compress.Transport", stack[1])
	}
	_, ok = stack[2].(*http.Transport)
	if !ok {
		t.Errorf("base = %T, want *http.Transport", stack[2])
	}
}

func TestNewStandard_AcceptsGzipResponseTransparently(t *testing.T) {
	body := strings.Repeat("hello", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The compression transport adds Accept-Encoding: gzip
		// automatically; verify the request carried it.
		acceptEncoding := r.Header.Get("Accept-Encoding")
		if !strings.Contains(acceptEncoding, "gzip") {
			t.Errorf("Accept-Encoding header missing gzip: %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	client := httpxtest.Must(httpx.NewStandard())
	resp, err := client.Do(httpxtest.NewGet(t, srv.URL))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_ = resp.Body.Close()
}

// Adding transport middleware must preserve http.Client policy and the caller's
// custom transport (including its TLS configuration), without mutating the client.
func TestComposeExistingStandardClient(t *testing.T) {
	var resourceAttempts, redirectCalls atomic.Int32
	const body = "standard client response"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xCustomTransport := r.Header.Get("X-Custom-Transport")
		if xCustomTransport != "present" {
			t.Error("request bypassed the supplied transport")
		}
		switch r.URL.Path {
		case "/start":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "demo", Path: "/", Secure: true})
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/resource", http.StatusFound)
		case "/resource":
			cookie, err := r.Cookie("session")
			if err != nil || cookie.Value != "demo" {
				t.Error("standard cookie jar did not supply the session cookie")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			attempt := resourceAttempts.Add(1)
			unexpected := attempt <= 2 && r.Header.Get("X-Redirect-Policy") != "checked"
			if unexpected {
				t.Error("redirect policy was not applied before retry")
			}
			if attempt == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("ETag", `"revision-1"`)
			if attempt == 3 {
				ifNoneMatch := r.Header.Get("If-None-Match")
				if ifNoneMatch != `"revision-1"` {
					t.Error("cache did not issue a conditional request")
				}
				w.Header().Set("Cache-Control", "max-age=60")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Cache-Control", "max-age=0, must-revalidate")
			writer := gzip.NewWriter(w)
			_, err = io.WriteString(writer, body)
			if err != nil {
				t.Error(err)
			}
			err = writer.Close()
			if err != nil {
				t.Error(err)
			}
		case "/stop":
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/blocked", http.StatusFound)
		case "/blocked":
			t.Error("middleware bypassed the client's redirect refusal")
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	custom := &compositionTransport{base: srv.Client().Transport}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	existing := &http.Client{
		Transport: custom,
		Jar:       jar,
		Timeout:   5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			redirectCalls.Add(1)
			if req.URL.Path == "/blocked" {
				return http.ErrUseLastResponse
			}
			req.Header.Set("X-Redirect-Policy", "checked")
			return nil
		},
	}
	compressed, err := compress.New(existing.Transport)
	if err != nil {
		t.Fatal(err)
	}
	transport, err := retry.New(compressed,
		retry.WithMaxAttempts(3), retry.WithBackoff(time.Millisecond, time.Millisecond, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	caching, err := cache.New(transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := *existing // Retain Timeout, CheckRedirect and Jar.
	client.Transport = caching
	defer client.CloseIdleConnections()
	defer httpxtest.Close(t, caching)

	for i, path := range []string{"/start", "/resource", "/resource"} {
		req, requestErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		data, readErr := io.ReadAll(resp.Body)
		responseErr := errors.Join(readErr, resp.Body.Close())
		if responseErr != nil {
			t.Fatal(responseErr)
		}
		unexpected := resp.StatusCode != http.StatusOK || string(data) != body || resp.Header.Get("Content-Encoding") != ""
		if unexpected {
			t.Fatalf("request %d: status=%d body=%q encoding=%q", i, resp.StatusCode, data, resp.Header.Get("Content-Encoding"))
		}
		unexpected = i == 1 && !strings.Contains(resp.Header.Get("Cache-Status"), "fwd-status=304")
		if unexpected {
			t.Fatalf("second request did not merge the 304: %s", resp.Header.Get("Cache-Status"))
		}
		unexpected = i == 2 && !strings.Contains(resp.Header.Get("Cache-Status"), "; hit")
		if unexpected {
			t.Fatalf("third request did not use the refreshed cache entry: %s", resp.Header.Get("Cache-Status"))
		}
	}
	unexpected := custom.calls.Load() != 4 || resourceAttempts.Load() != 3 || redirectCalls.Load() != 1
	if unexpected {
		t.Fatalf("transport calls=%d resource attempts=%d redirects=%d", custom.calls.Load(), resourceAttempts.Load(), redirectCalls.Load())
	}
	if existing.Transport != custom || client.Jar != jar || client.Timeout != existing.Timeout {
		t.Fatal("composition replaced client policy or mutated the original client")
	}
	resp, err := client.Get(srv.URL + "/stop")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	unexpected = resp.StatusCode != http.StatusFound || redirectCalls.Load() != 2
	if unexpected {
		t.Fatalf("redirect refusal lost: status=%d redirects=%d", resp.StatusCode, redirectCalls.Load())
	}
}

func TestComposePreservesClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	existing := &http.Client{Transport: srv.Client().Transport, Timeout: 50 * time.Millisecond}
	client := *existing
	compressed, err := compress.New(existing.Transport)
	if err != nil {
		t.Fatal(err)
	}
	transport, err := retry.New(compressed, retry.WithMaxAttempts(3))
	if err != nil {
		t.Fatal(err)
	}
	client.Transport = transport
	defer client.CloseIdleConnections()
	_, err = client.Get(srv.URL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("client timeout was lost: %v", err)
	}
}

type compositionTransport struct {
	base  http.RoundTripper
	calls atomic.Int32
}

func (t *compositionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls.Add(1)
	clone := req.Clone(req.Context())
	clone.Header.Set("X-Custom-Transport", "present")
	roundTrip, err := t.base.RoundTrip(clone)
	return roundTrip, err
}

func (t *compositionTransport) CloseIdleConnections() {
	transport, ok := t.base.(interface{ CloseIdleConnections() })
	if ok {
		transport.CloseIdleConnections()
	}
}
