package brotli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/compress/brotli"
)

// Importing the package registers brotli, so the compression layer offers br
// in Accept-Encoding and decodes brotli responses.
func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acceptEncoding := r.Header.Get("Accept-Encoding")
		if !strings.Contains(acceptEncoding, compress.EncodingBrotli) {
			http.Error(w, "brotli not offered", http.StatusNotAcceptable)
			return
		}
		var buf bytes.Buffer
		body, err := brotli.New().Compress([]byte("hello over brotli"), &buf)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Encoding", compress.EncodingBrotli)
		_, err = w.Write(body)
		if err != nil {
			return
		}
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		client, err := httpx.NewClient(
			httpx.WithCompression(compress.WithCompressor(compress.EncodingBrotli, brotli.New())),
			httpx.WithTimeout(10*time.Second))
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("GET %s: HTTP %d", endpoint, resp.StatusCode)
			return err
		}
		body, err := httpx.ReadAtMost(resp.Body, 1<<20)
		if err != nil {
			return err
		}
		fmt.Printf("%s (decoded: %t)\n", body, resp.Uncompressed)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: hello over brotli (decoded: true)
}

// NewWithLevel sets the level this transport's Compress uses for request
// bodies; decoding responses does not depend on it.
func Example_compressRequestBody() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoding := r.Header.Get("Content-Encoding")
		if encoding != compress.EncodingBrotli {
			http.Error(w, "want a brotli body", http.StatusUnsupportedMediaType)
			return
		}
		decoded, err := brotli.New().Decompress(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := httpx.ReadAtMost(decoded, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		_, _ = fmt.Fprintf(w, "received %d bytes", len(body))
	}))
	defer server.Close()
	endpoint := server.URL
	payload := []byte(strings.Repeat(`{"event":"page_view"}`, 100))

	run := func(ctx context.Context) error {
		transport, err := compress.New(http.DefaultTransport,
			compress.WithCompressor(compress.EncodingBrotli, brotli.NewWithLevel(11)),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()

		compressed, err := transport.Compress(payload, compress.EncodingBrotli)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(compressed))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", compress.EncodingBrotli)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
		if err != nil {
			return err
		}
		fmt.Printf("compressed: %t; HTTP %d, %s\n", len(compressed) < len(payload), resp.StatusCode, body)
		return nil
	}
	err := run(context.Background())
	if err != nil {
		fmt.Println(err)
	}
	// Output: compressed: true; HTTP 200, received 2100 bytes
}

// A Compressor also works on its own, outside any transport.
func ExampleNewWithLevel() {
	original := []byte(strings.Repeat("brotli round trip ", 64))

	run := func() error {
		var buf bytes.Buffer
		compressed, err := brotli.NewWithLevel(6).Compress(original, &buf)
		if err != nil {
			return err
		}
		reader, err := brotli.New().Decompress(bytes.NewReader(compressed))
		if err != nil {
			return err
		}
		restored, err := httpx.ReadAtMost(reader, 1<<20)
		if err != nil {
			return err
		}
		fmt.Println("restored:", bytes.Equal(restored, original), "smaller:", len(compressed) < len(original))
		return nil
	}
	err := run()
	if err != nil {
		fmt.Println(err)
	}
	// Output: restored: true smaller: true
}
