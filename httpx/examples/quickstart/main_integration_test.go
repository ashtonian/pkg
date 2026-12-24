//go:build integration

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/httpx"
)

func TestRunRetriesDecompressesAndRevalidates(t *testing.T) {
	var attempts atomic.Int32
	const payload = `{"url":"over standard HTTP"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		matched := r.Method != http.MethodGet || r.URL.RequestURI() != "/resource?demo=1"
		if matched {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		acceptEncoding := r.Header.Get("Accept-Encoding")
		if !strings.Contains(acceptEncoding, "gzip") {
			t.Error("the client did not offer gzip")
		}
		attemptCount := attempts.Add(1)
		switch attemptCount {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("ETag", `"revision-1"`)
			w.Header().Set("Cache-Control", "max-age=0, must-revalidate")
			writer := gzip.NewWriter(w)
			_, err := io.WriteString(writer, payload)
			if err != nil {
				t.Error(err)
			}
			err = writer.Close()
			if err != nil {
				t.Error(err)
			}
		case 3:
			got := r.Header.Get("If-None-Match")
			if got != `"revision-1"` {
				t.Errorf("conditional request has If-None-Match=%q", got)
			}
			w.Header().Set("ETag", `"revision-1"`)
			w.Header().Set("Cache-Control", "max-age=60")
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Error("unexpected extra network request")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := run(t.Context(), srv.URL+"/resource?demo=1", &out)
	if err != nil {
		t.Fatal(err)
	}
	printed := out.String()
	unexpected := attempts.Load() != 3 || strings.Count(printed, "HTTP 200;") != 2 || strings.Count(printed, "over standard HTTP") != 2
	if unexpected {
		t.Fatalf("output=%q attempts=%d", printed, attempts.Load())
	}
	if !strings.Contains(printed, "fwd-status=304") {
		t.Fatalf("output did not report conditional revalidation: %q", printed)
	}
}

func TestRunServesTheSecondGetFromTheCache(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = io.WriteString(w, `{"url":"kept for a minute"}`) // fixture; the client observes write failures
	}))
	defer srv.Close()
	var out bytes.Buffer
	err := run(t.Context(), srv.URL, &out)
	if err != nil {
		t.Fatal(err)
	}
	printed := out.String()
	unexpected := requests.Load() != 1 || !strings.Contains(printed, "httpx; hit") || strings.Count(printed, "kept for a minute") != 2
	if unexpected {
		t.Fatalf("output=%q requests=%d", printed, requests.Load())
	}
}

func TestRunRejectsFailureResponses(t *testing.T) {
	const jsonType = "application/json"
	oversized := `{"url":"` + strings.Repeat("x", int(httpx.DefaultMaxResponseBytes)) + `"}`
	for _, tc := range []struct {
		name        string
		status      int
		contentType string
		body        string
		wantStatus  int
		wantErr     error
	}{
		{"http failure", http.StatusUnauthorized, jsonType, `{"url":"no access"}`, http.StatusUnauthorized, nil},
		{"oversized body", http.StatusOK, jsonType, oversized, 0, httpx.ErrResponseTooLarge},
		{"not JSON", http.StatusOK, "application/octet-stream", "raw bytes", 0, httpx.ErrNoCodec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body) // fixture; the client observes write failures
			}))
			defer srv.Close()
			var out bytes.Buffer
			err := run(t.Context(), srv.URL, &out)
			if err == nil {
				t.Fatal("run succeeded")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error=%v, want %v", err, tc.wantErr)
			}
			var statusErr *httpx.StatusError
			isStatus := errors.As(err, &statusErr)
			if tc.wantStatus != 0 && (!isStatus || statusErr.StatusCode != tc.wantStatus) {
				t.Fatalf("error=%v, want a StatusError for HTTP %d", err, tc.wantStatus)
			}
			outLen := out.Len()
			if outLen != 0 {
				t.Fatalf("failure printed a successful response: %q", out.String())
			}
		})
	}
}

func TestRunHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := run(ctx, "https://api.example.com/resource", io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v, want context.Canceled", err)
	}
}
