//go:build integration

package compress

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestCompressionPreservesPartialRepresentations(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte(strings.Repeat("payload", 100)))
	if err != nil {
		t.Fatal(err)
	}
	err = writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	wire := compressed.Bytes()[:10]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Accept-Encoding")
		if got != "" {
			t.Errorf("range request advertised compression: %q", got)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-9/%d", compressed.Len()))
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(wire)
	}))
	defer srv.Close()
	base := http.DefaultTransport.(*http.Transport).Clone()
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: httpxtest.Must(New(base))}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	req.Header.Set("Range", "bytes=0-9")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	unexpected := err != nil || !bytes.Equal(body, wire) || resp.Header.Get("Content-Encoding") != "gzip" || resp.Uncompressed || resp.ContentLength != 10
	if unexpected {
		t.Fatalf("partial representation changed: bytes=%d encoding=%q length=%d uncompressed=%t error=%v", len(body), resp.Header.Get("Content-Encoding"), resp.ContentLength, resp.Uncompressed, err)
	}
}

func TestCompressionTransport_AcceptEncoding(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Accept-Encoding")
		w.Write([]byte("test"))
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	// Without brotli imported, should only have gzip, deflate
	if receivedHeader != "gzip, deflate" {
		t.Errorf("expected Accept-Encoding 'gzip, deflate', got '%s'", receivedHeader)
	}
}

func TestCompressionTransport_CustomEncodings(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Accept-Encoding")
		w.Write([]byte("test"))
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport, WithEncodings("gzip", "deflate")))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if receivedHeader != "gzip, deflate" {
		t.Errorf("expected Accept-Encoding 'gzip, deflate', got '%s'", receivedHeader)
	}
}

func TestCompressionTransport_GzipDecompression(t *testing.T) {
	body := "test response body"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		gw.Write([]byte(body))
		gw.Close()

		w.Header().Set("Content-Encoding", "gzip")
		w.Write(buf.Bytes())
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	result, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}

	if string(result) != body {
		t.Errorf("expected body '%s', got '%s'", body, string(result))
	}

	// Content-Encoding should be removed after decompression
	contentEncoding := resp.Header.Get("Content-Encoding")
	if contentEncoding != "" {
		t.Error("Content-Encoding header should be removed after decompression")
	}
}

func TestCompressionTransport_NoCompression(t *testing.T) {
	body := "uncompressed body"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport))
	client := &http.Client{Transport: transport}

	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	result, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}

	if string(result) != body {
		t.Errorf("expected body '%s', got '%s'", body, string(result))
	}
}

func TestCompressionTransport_PreserveExistingHeader(t *testing.T) {
	var receivedHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeader = r.Header.Get("Accept-Encoding")
		w.Write([]byte("test"))
	}))
	defer server.Close()

	transport := httpxtest.Must(New(http.DefaultTransport))
	client := &http.Client{Transport: transport}

	req, _ := http.NewRequest("GET", server.URL, nil)
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	// Should preserve the existing header
	if receivedHeader != "gzip" {
		t.Errorf("expected Accept-Encoding 'gzip', got '%s'", receivedHeader)
	}
}

func TestCompressionTransport_Compress(t *testing.T) {
	transport := httpxtest.Must(New(http.DefaultTransport))
	data := []byte("test data to compress")

	tests := []struct {
		encoding string
	}{
		{"gzip"},
		{"deflate"},
	}

	for _, tt := range tests {
		t.Run(tt.encoding, func(t *testing.T) {
			compressed, err := transport.Compress(data, tt.encoding)
			if err != nil {
				t.Fatalf("compress failed: %v", err)
			}

			if len(compressed) == 0 {
				t.Error("expected non-empty compressed data")
			}
		})
	}
}

func TestCompressionTransport_Compress_UnsupportedEncoding(t *testing.T) {
	transport := httpxtest.Must(New(http.DefaultTransport))

	_, err := transport.Compress([]byte("data"), "unknown")
	if err == nil {
		t.Error("expected error for unsupported encoding")
	}
}

func TestWithGzipLevel(t *testing.T) {
	transport := httpxtest.Must(New(http.DefaultTransport, WithGzipLevel(9)))
	data := []byte("test data for gzip compression")

	// Verify compression works with custom level
	compressed, err := transport.Compress(data, EncodingGzip)
	if err != nil {
		t.Fatalf("compression failed: %v", err)
	}
	if len(compressed) == 0 {
		t.Error("expected non-empty compressed data")
	}
}

func TestWithCompressionPool(t *testing.T) {
	pool := httpxtest.Must(NewBufferPool(1024))
	transport := httpxtest.Must(New(http.DefaultTransport, WithPool(pool)))
	if transport.pool != pool {
		t.Error("expected custom pool to be set")
	}
}
