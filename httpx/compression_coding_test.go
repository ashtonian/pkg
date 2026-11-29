//go:build unit

package httpx

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// encodedResponse returns a transport answering with body under the given
// Content-Encoding.
func encodedResponse(status int, encoding string, body io.ReadCloser) http.RoundTripper {
	response := stubRoundTripper(func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		if encoding != "" {
			h.Set("Content-Encoding", encoding)
		}
		response := &http.Response{StatusCode: status, Header: h, Body: body, Request: r}
		return response, nil
	})
	return response
}

type decodedBody struct {
	text         string
	encoding     string
	uncompressed bool
}

func roundTripBody(t *testing.T, rt http.RoundTripper, method string) decodedBody {
	t.Helper()
	req, _ := http.NewRequest(method, "https://api.example.com/x", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	result := decodedBody{text: string(b), encoding: resp.Header.Get("Content-Encoding"), uncompressed: resp.Uncompressed}
	return result
}

const payload = "the quick brown fox jumps over the lazy dog"

func TestDeflateCodingIsZlib(t *testing.T) {
	var zlibbed bytes.Buffer
	zw := zlib.NewWriter(&zlibbed)
	zw.Write([]byte(payload))
	zw.Close()
	ct := must(NewCompressionTransport(encodedResponse(200, EncodingDeflate, io.NopCloser(&zlibbed))))
	got := roundTripBody(t, ct, http.MethodGet)
	if got.text != payload {
		t.Fatalf("zlib deflate body decoded to %q", got.text)
	}

	out, err := ct.Compress([]byte(payload), EncodingDeflate)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zlib.NewReader(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("deflate output must be zlib: %v", err)
	}
	data, _ := io.ReadAll(zr)
	if string(data) != payload {
		t.Fatalf("stdlib zlib read %q", data)
	}
}

func TestDeflateAcceptsRawDeflate(t *testing.T) {
	var raw bytes.Buffer
	fw, _ := flate.NewWriter(&raw, flate.DefaultCompression)
	fw.Write([]byte(payload))
	fw.Close()
	ct := must(NewCompressionTransport(encodedResponse(200, EncodingDeflate, io.NopCloser(&raw))))
	got := roundTripBody(t, ct, http.MethodGet)
	if got.text != payload {
		t.Fatalf("raw deflate body decoded to %q", got.text)
	}
}

func TestCompressionMatchesEncodingCaseInsensitively(t *testing.T) {
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	gw.Write([]byte(payload))
	gw.Close()
	ct := must(NewCompressionTransport(encodedResponse(200, " GZIP ", io.NopCloser(&gz))))
	got := roundTripBody(t, ct, http.MethodGet)
	unexpected := got.text != payload || got.encoding != "" || !got.uncompressed
	if unexpected {
		t.Fatalf("body %q, Content-Encoding %q, Uncompressed %v", got.text, got.encoding, got.uncompressed)
	}
}

func TestCompressionPassesBodilessResponses(t *testing.T) {
	tests := []struct {
		name   string
		method string
		status int
	}{
		{"HEAD", http.MethodHead, 200},
		{"204", http.MethodGet, http.StatusNoContent},
		{"205", http.MethodGet, http.StatusResetContent},
		{"304", http.MethodGet, http.StatusNotModified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct := must(NewCompressionTransport(encodedResponse(tt.status, EncodingGzip, io.NopCloser(strings.NewReader("")))))
			got := roundTripBody(t, ct, tt.method)
			unexpected := got.text != "" || got.encoding != EncodingGzip
			if unexpected {
				t.Fatalf("a bodiless response must pass through untouched: body %q, Content-Encoding %q", got.text, got.encoding)
			}
		})
	}
}

// watchedBody counts reads.
type watchedBody struct {
	io.Reader
	reads atomic.Int32
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.reads.Add(1)
	reader, err := b.Reader.Read(p)
	return reader, err
}
func (b *watchedBody) Close() error { return nil }

func TestCompressionDecodesOnFirstRead(t *testing.T) {
	body := &watchedBody{Reader: strings.NewReader("not gzip at all")}
	ct := must(NewCompressionTransport(encodedResponse(200, EncodingGzip, body)))
	req, _ := http.NewRequest(http.MethodGet, "https://api.example.com/x", nil)
	resp, err := ct.RoundTrip(req)
	if err != nil {
		t.Fatalf("headers must return before the body is decoded, got %v", err)
	}
	defer resp.Body.Close()
	reads := body.reads.Load()
	if reads != 0 {
		t.Fatal("RoundTrip read the body")
	}
	_, err = io.ReadAll(resp.Body)
	unexpected := err == nil || !strings.Contains(err.Error(), "decompress gzip")
	if unexpected {
		t.Fatalf("a malformed stream fails the read, got %v", err)
	}
}
