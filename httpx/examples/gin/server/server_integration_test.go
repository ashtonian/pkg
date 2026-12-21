//go:build integration

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"

	"github.com/ashtonian/pkg/httpx/examples/gin/internal/logging"
)

var discardLogger = slog.New(slog.DiscardHandler)

func TestGinCompressionAndConditionalResponses(t *testing.T) {
	srv := httptest.NewServer(newRouter(demoToken, discardLogger))
	defer srv.Close()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	var collectionETag string
	for _, tc := range []struct{ accept, encoding string }{
		{"gzip", "gzip"}, {"gzip;q=0", ""}, {"notgzip", ""}, {"br, gzip;q=0.5", "gzip"}, {"*;q=1, gzip;q=0", ""},
	} {
		t.Run(tc.accept, func(t *testing.T) {
			resp, body := request(t, client, http.MethodGet, srv.URL+"/api/users", nil, map[string]string{"Accept-Encoding": tc.accept})
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != tc.encoding {
				t.Fatalf("status/encoding = %d/%q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
			}
			if !strings.Contains(resp.Header.Get("Cache-Control"), "private") {
				t.Fatalf("authenticated collection is not private: %s", resp.Header.Get("Cache-Control"))
			}
			if tc.encoding == "gzip" {
				reader, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				body, err = io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				err = reader.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			var users []User
			err := json.Unmarshal(body, &users)
			if err != nil {
				t.Fatal(err)
			}
			if len(users) != 3 || users[0].ID != 1 {
				t.Fatalf("unexpected collection: %+v", users)
			}
			etag := resp.Header.Get("ETag")
			if !strings.HasPrefix(etag, "W/") {
				t.Fatalf("expected weak ETag, got %q", etag)
			}
			if collectionETag != "" && collectionETag != etag {
				t.Fatal("ETag changed across encodings")
			}
			collectionETag = etag
		})
	}

	resp, body := request(t, client, http.MethodGet, srv.URL+"/api/users", nil, map[string]string{
		"Accept-Encoding": "gzip", "If-None-Match": collectionETag,
	})
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("304 must be bodyless: status=%d length=%d encoding=%q", resp.StatusCode, len(body), resp.Header.Get("Content-Encoding"))
	}
	if resp.Header.Get("ETag") != collectionETag || resp.Header.Get("Cache-Control") == "" {
		t.Fatal("304 omitted validator/freshness metadata")
	}

	// If-None-Match compares weakly and may list several tags.
	strongForm := strings.TrimPrefix(collectionETag, "W/")
	resp, body = request(t, client, http.MethodGet, srv.URL+"/api/users", nil, map[string]string{
		"If-None-Match": `"stale-tag", ` + strongForm,
	})
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("listed strong form of the weak ETag: status=%d length=%d", resp.StatusCode, len(body))
	}

	resp, body = request(t, client, http.MethodDelete, srv.URL+"/api/users/3", nil, map[string]string{"Accept-Encoding": "gzip"})
	if resp.StatusCode != http.StatusNoContent || len(body) != 0 || resp.Header.Get("Content-Encoding") != "" {
		t.Fatalf("204 must be bodyless: status=%d length=%d encoding=%q", resp.StatusCode, len(body), resp.Header.Get("Content-Encoding"))
	}
}

func TestGinHTTPXCacheRetryAndConcurrentCRUD(t *testing.T) {
	srv := httptest.NewServer(newRouter(demoToken, discardLogger))
	defer srv.Close()
	client, err := httpx.NewClient(
		httpx.WithAuth(srv.URL, httpx.NewBearerTokenProvider(demoToken)),
		httpx.WithCompression(), httpx.WithCache(nil),
		httpx.WithRetry(httpx.WithMaxAttempts(3), httpx.WithBackoff(time.Millisecond, time.Millisecond, 1)),
		httpx.WithTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	user, resp, err := httpx.Get[User](ctx, client, srv.URL+"/api/users/1")
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil || resp.StatusCode != http.StatusOK || user.Name != "Alice" {
		t.Fatalf("initial get: %+v %v", user, err)
	}
	_, resp, err = httpx.Get[User](ctx, client, srv.URL+"/api/users/1")
	if resp != nil {
		defer resp.Body.Close()
	}
	if err != nil || !strings.Contains(resp.Header.Get("Cache-Status"), "; hit") {
		t.Fatalf("cache hit: %v %v", resp, err)
	}
	resp, _ = request(t, client, http.MethodGet, srv.URL+"/api/users/1", nil, map[string]string{"Cache-Control": "no-cache"})
	if !strings.Contains(resp.Header.Get("Cache-Status"), "fwd-status=304") {
		t.Fatal("conditional revalidation did not return the stored body")
	}
	for _, attempt := range []int{1, 2, 4, 5} {
		flakyResp, flakyBody := request(t, client, http.MethodGet, srv.URL+"/api/flaky", nil, nil)
		want := fmt.Sprintf(`{"attempt":%d}`, attempt)
		if flakyResp.StatusCode != http.StatusOK || string(flakyBody) != want {
			t.Fatalf("retry: status=%d body=%s", flakyResp.StatusCode, flakyBody)
		}
	}
	// Real requests exercise JSON rendering outside the store lock. The race
	// detector guards the old mutable-pointer leak from Get/List/Update.
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			putResp, _ := request(t, client, http.MethodPut, srv.URL+"/api/users/1", strings.NewReader(`{"name":"Updated","email":"updated@example.com"}`), map[string]string{"Content-Type": "application/json"})
			if putResp.StatusCode != http.StatusOK {
				t.Errorf("PUT status %d", putResp.StatusCode)
			}
		})
		wg.Go(func() {
			listResp, _ := request(t, client, http.MethodGet, srv.URL+"/api/users", nil, map[string]string{"Cache-Control": "no-store"})
			if listResp.StatusCode != http.StatusOK {
				t.Errorf("GET status %d", listResp.StatusCode)
			}
		})
	}
	wg.Wait()
}

func request(t *testing.T, client *http.Client, method, url string, body io.Reader, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+demoToken)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := httpx.ReadAtMost(resp.Body, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestRequestLoggingWritesOneJSONEntryPerRequest(t *testing.T) {
	var out bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	srv := httptest.NewServer(newRouter(demoToken, logging.New(&out, level)))
	defer srv.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	healthResp, _ := request(t, client, http.MethodGet, srv.URL+"/health", nil, nil)
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("health status %d", healthResp.StatusCode)
	}
	userResp, _ := request(t, client, http.MethodGet, srv.URL+"/api/users/1", nil, nil)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one entry at Info (health logs at Trace), got %d:\n%s", len(lines), out.String())
	}
	var entry map[string]any
	err := json.Unmarshal([]byte(lines[0]), &entry)
	if err != nil {
		t.Fatalf("entry is not JSON: %v\n%s", err, lines[0])
	}
	requestID := userResp.Header.Get("X-Request-ID")
	if entry["msg"] != "request" || entry["route"] != "/api/users/:id" || entry["status"] != float64(http.StatusOK) || requestID == "" || entry["request_id"] != requestID {
		t.Fatalf("unexpected entry %v for X-Request-ID %q", entry, requestID)
	}
}
