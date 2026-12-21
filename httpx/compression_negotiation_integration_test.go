//go:build integration

package httpx

import (
	"compress/gzip"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const negotiationPayload = "negotiated payload"

// negotiationOrigin answers in gzip when the request accepts it and in
// identity otherwise, and reports each Accept-Encoding it receives.
func negotiationOrigin(t *testing.T) (*httptest.Server, <-chan string) {
	t.Helper()
	seen := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept := r.Header.Get("Accept-Encoding")
		seen <- accept
		if !strings.Contains(accept, "gzip") {
			_, _ = io.WriteString(w, negotiationPayload)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = io.WriteString(gz, negotiationPayload)
		_ = gz.Close()
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// A client without httpx's compression layer keeps net/http's transparent
// gzip, whichever builder made its base transport.
func TestTransparentGzipWithoutCompressionLayer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func() (*http.Client, error)
	}{
		{"NewClient", func() (*http.Client, error) {
			client, err := NewClient(WithRetry())
			return client, err
		}},
		{"Chain.Client(nil)", func() (*http.Client, error) {
			client, err := NewChain(WithRetryT()).Client(nil, 5*time.Second)
			return client, err
		}},
		{"NewBaseTransport", func() (*http.Client, error) {
			base, err := NewBaseTransport()
			if err != nil {
				return nil, err
			}
			client := &http.Client{Transport: base, Timeout: 5 * time.Second}
			return client, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := negotiationOrigin(t)
			client := must(tc.build())
			defer client.CloseIdleConnections()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			accept := <-seen
			unexpected := accept != "gzip" || string(body) != negotiationPayload || !resp.Uncompressed
			if unexpected {
				t.Fatalf("Accept-Encoding %q, body %q, uncompressed %t", accept, body, resp.Uncompressed)
			}
		})
	}
}

// With the compression layer present, the origin sees only that layer's
// decision, even over a base that negotiates gzip on its own.
func TestCompressionLayerOwnsNegotiation(t *testing.T) {
	bases := []struct {
		name string
		opts func() []Option
	}{
		{"NewClient base", func() []Option { return nil }},
		{"net/http default transport", func() []Option {
			base := http.DefaultTransport.(*http.Transport).Clone()
			opts := []Option{WithTransport(base)}
			return opts
		}},
	}
	cases := []struct {
		name   string
		opts   []CompressionOption
		method string
		header http.Header
		want   string
	}{
		{"advertised list", []CompressionOption{WithEncodings("gzip", "deflate")}, http.MethodGet, nil, "gzip, deflate"},
		{"empty list asks for identity", []CompressionOption{WithEncodings()}, http.MethodGet, nil, "identity"},
		{"caller's own value", nil, http.MethodGet, http.Header{"Accept-Encoding": {"deflate"}}, "deflate"},
		{"caller's own value under a non-canonical key", nil, http.MethodGet, http.Header{"accept-encoding": {"deflate"}}, "deflate"},
		{"HEAD", nil, http.MethodHead, nil, ""},
		{"Range", nil, http.MethodGet, http.Header{"Range": {"bytes=0-3"}}, ""},
		{"Range under a non-canonical key", nil, http.MethodGet, http.Header{"range": {"bytes=0-3"}}, ""},
	}
	for _, base := range bases {
		for _, tc := range cases {
			t.Run(base.name+"/"+tc.name, func(t *testing.T) {
				srv, seen := negotiationOrigin(t)
				opts := append(base.opts(), WithCompression(tc.opts...))
				client := must(NewClient(opts...))
				defer client.CloseIdleConnections()
				req, _ := http.NewRequestWithContext(t.Context(), tc.method, srv.URL, nil)
				maps.Copy(req.Header, tc.header)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				closeErr := resp.Body.Close()
				if closeErr != nil {
					t.Fatal(closeErr)
				}
				accept := <-seen
				if accept != tc.want {
					t.Fatalf("origin saw Accept-Encoding %q, want %q", accept, tc.want)
				}
			})
		}
	}
}
