package compress_test

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/compress"
)

// The transport advertises its encodings and decodes the response lazily;
// the caller reads plain bytes and Uncompressed reports the decoding.
func ExampleNew() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accepted := r.Header.Get("Accept-Encoding")
		if !strings.Contains(accepted, "gzip") {
			http.Error(w, "gzip not offered", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		_, err := io.WriteString(compressed, "hello, gzip")
		if err != nil {
			return
		}
		err = compressed.Close()
		if err != nil {
			return
		}
	}))
	defer server.Close()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		transport, err := compress.New(http.DefaultTransport,
			compress.WithEncodings("gzip", "deflate"),
		)
		if err != nil {
			return err
		}
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		defer client.CloseIdleConnections()
		// Read the decoded bytes from the response returned by client.Do(req).

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := httpx.ReadAtMost(resp.Body, 1<<20)
		err = errors.Join(readErr, resp.Body.Close())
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
	// Output: hello, gzip (decoded: true)
}
