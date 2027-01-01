//go:build unit

package brotli

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/ashtonian/pkg/httpx/compress"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := f(r)
	return resp, err
}

// BenchmarkResponse reads one brotli response through a compression transport.
func BenchmarkResponse(b *testing.B) {
	for _, size := range []struct {
		name string
		rows int
	}{{"small", 4}, {"large", 4000}} {
		document := bytes.Repeat([]byte(`{"id":42,"name":"Ada Lovelace","email":"ada@example.com"},`), size.rows)
		encoded, err := New().Compress(document, new(bytes.Buffer))
		if err != nil {
			b.Fatal(err)
		}
		origin := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Encoding": {"br"}}, Body: io.NopCloser(bytes.NewReader(encoded)), Request: req}
			return resp, nil
		})
		transport, err := compress.New(origin, compress.WithCompressor(compress.EncodingBrotli, New()))
		if err != nil {
			b.Fatal(err)
		}
		req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, "https://api.example.com/v1/users", nil)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(size.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				resp, sendErr := transport.RoundTrip(req)
				if sendErr != nil {
					b.Fatal(sendErr)
				}
				n, readErr := io.Copy(io.Discard, resp.Body)
				if readErr != nil || n != int64(len(document)) {
					b.Fatalf("read %d of %d bytes: %v", n, len(document), readErr)
				}
				closeErr := resp.Body.Close()
				if closeErr != nil {
					b.Fatal(closeErr)
				}
			}
		})
	}
}
