//go:build unit

package compress

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// encodedResponse returns a transport answering with body under the given
// Content-Encoding.
func encodedResponse(status int, encoding string, body io.ReadCloser) http.RoundTripper {
	response := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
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
	req, _ := http.NewRequestWithContext(t.Context(), method, "https://api.example.com/x", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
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
	_, _ = zw.Write([]byte(payload))
	httpxtest.Close(t, zw)
	ct := httpxtest.Must(New(encodedResponse(200, EncodingDeflate, io.NopCloser(&zlibbed))))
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
	_, _ = fw.Write([]byte(payload))
	httpxtest.Close(t, fw)
	ct := httpxtest.Must(New(encodedResponse(200, EncodingDeflate, io.NopCloser(&raw))))
	got := roundTripBody(t, ct, http.MethodGet)
	if got.text != payload {
		t.Fatalf("raw deflate body decoded to %q", got.text)
	}
}

func TestCompressionMatchesEncodingCaseInsensitively(t *testing.T) {
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write([]byte(payload))
	httpxtest.Close(t, gw)
	ct := httpxtest.Must(New(encodedResponse(200, " GZIP ", io.NopCloser(&gz))))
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
			ct := httpxtest.Must(New(encodedResponse(tt.status, EncodingGzip, io.NopCloser(strings.NewReader("")))))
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
	ct := httpxtest.Must(New(encodedResponse(200, EncodingGzip, body)))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.example.com/x", nil)
	resp, err := ct.RoundTrip(req)
	if err != nil {
		t.Fatalf("headers must return before the body is decoded, got %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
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

func TestWithoutDecodingHandsOverTheEncodedBody(t *testing.T) {
	var accept string
	ct := httpxtest.Must(New(encodedOrigin(t, EncodingGzip, "plain", &accept)))
	ctx := WithoutDecoding(t.Context())
	req := httpxtest.Must(http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/x", nil))
	resp, err := ct.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	coding := resp.Header.Get("Content-Encoding")
	if accept != "gzip, deflate" || coding != EncodingGzip || resp.Uncompressed {
		t.Fatalf("Accept-Encoding %q, Content-Encoding %q, Uncompressed %v", accept, coding, resp.Uncompressed)
	}
	encoded, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("the body is not the gzip the origin sent: %v", err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil || string(plain) != "plain" {
		t.Errorf("the body holds %q, %v", plain, err)
	}
}

// encodedOrigin answers every request with body encoded as coding, and
// records the Accept-Encoding it received.
func encodedOrigin(t *testing.T, coding, body string, acceptEncoding *string) http.RoundTripper {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err := w.Write([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	err = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	encoded := buf.Bytes()
	roundTripper := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		*acceptEncoding = r.Header.Get("Accept-Encoding")
		h := http.Header{"Content-Encoding": {coding}}
		response := &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(bytes.NewReader(encoded)), Request: r}
		return response, nil
	})
	return roundTripper
}

func TestCompressionOptionsComposeInAnyOrder(t *testing.T) {
	supplied := WithCompressor("x-supplied", newGzipCompressor(gzip.DefaultCompression))
	custom := func(n *atomic.Int32) Option {
		custom := WithCompressor("gzip", httpxtest.CountingGzip{Decompressed: n})
		return custom
	}
	for _, tt := range []struct {
		name       string
		options    func(n *atomic.Int32) [][]Option // each ordering of the same options
		coding     string
		wantAccept string
		wantCustom bool
	}{
		{
			name: "an overridden built-in",
			options: func(n *atomic.Int32) [][]Option {
				options := [][]Option{
					{custom(n), WithEncodings("gzip")},
					{WithEncodings("gzip"), custom(n)},
				}
				return options
			},
			coding: "gzip", wantAccept: "gzip", wantCustom: true,
		},
		{
			name: "an override in another case",
			options: func(n *atomic.Int32) [][]Option {
				options := [][]Option{
					{WithCompressor("GZIP", httpxtest.CountingGzip{Decompressed: n}), WithEncodings("deflate", "Gzip")},
					{WithEncodings("deflate", "Gzip"), WithCompressor("GZIP", httpxtest.CountingGzip{Decompressed: n})},
				}
				return options
			},
			coding: "GZip", wantAccept: "deflate, gzip", wantCustom: true,
		},
		{
			name: "a supplied coding beside an override",
			options: func(n *atomic.Int32) [][]Option {
				options := [][]Option{
					{supplied, custom(n), WithEncodings("x-supplied", "gzip")},
					{WithEncodings("x-supplied", "gzip"), custom(n), supplied},
				}
				return options
			},
			coding: "x-supplied", wantAccept: "x-supplied, gzip", wantCustom: false,
		},
		{
			name: "an override without WithEncodings",
			options: func(n *atomic.Int32) [][]Option {
				options := [][]Option{{WithCompressor("x-custom", httpxtest.CountingGzip{Decompressed: n})}}
				return options
			},
			coding: "x-custom", wantAccept: "x-custom, gzip, deflate", wantCustom: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var n atomic.Int32
			for i, opts := range tt.options(&n) {
				n.Store(0)
				var accept string
				transport, err := New(encodedOrigin(t, tt.coding, "payload", &accept), opts...)
				if err != nil {
					t.Fatalf("ordering %d: %v", i, err)
				}
				resp, err := (&http.Client{Transport: transport}).Do(httpxtest.NewGet(t, httpxtest.ItemsURL))
				if err != nil {
					t.Fatalf("ordering %d: %v", i, err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || string(body) != "payload" {
					t.Fatalf("ordering %d: body %q, %v", i, body, err)
				}
				if accept != tt.wantAccept {
					t.Fatalf("ordering %d: Accept-Encoding %q, want %q", i, accept, tt.wantAccept)
				}
				got := n.Load() == 1
				if got != tt.wantCustom {
					t.Fatalf("ordering %d: custom decoder used = %v, want %v", i, got, tt.wantCustom)
				}
			}
		})
	}
}

func TestCompressionLevelsSurviveWithEncodings(t *testing.T) {
	for _, opts := range [][]Option{
		{WithGzipLevel(gzip.BestSpeed), WithDeflateLevel(2), WithEncodings("deflate", "gzip")},
		{WithEncodings("deflate", "gzip"), WithGzipLevel(gzip.BestSpeed), WithDeflateLevel(2)},
	} {
		transport, err := New(http.DefaultTransport, opts...)
		if err != nil {
			t.Fatal(err)
		}
		gz, _ := transport.compressors[EncodingGzip].(*gzipCompressor)
		df, _ := transport.compressors[EncodingDeflate].(*deflateCompressor)
		if gz == nil || gz.level != gzip.BestSpeed || df == nil || df.level != 2 {
			t.Fatalf("compressors %v", transport.compressors)
		}
	}

	var n atomic.Int32
	for _, tt := range []struct {
		opts []Option
		want Compressor
	}{
		{[]Option{WithGzipLevel(gzip.BestSpeed), WithCompressor("gzip", httpxtest.CountingGzip{Decompressed: &n})}, httpxtest.CountingGzip{Decompressed: &n}},
		{[]Option{WithCompressor("gzip", httpxtest.CountingGzip{Decompressed: &n}), WithGzipLevel(gzip.BestSpeed)}, nil},
	} {
		transport, err := New(http.DefaultTransport, tt.opts...)
		if err != nil {
			t.Fatal(err)
		}
		got := transport.compressors[EncodingGzip]
		if tt.want != nil && got != tt.want {
			t.Fatalf("the later WithCompressor lost: %T", got)
		}
		gz, gotOK := got.(*gzipCompressor)
		if tt.want == nil && (!gotOK || gz.level != gzip.BestSpeed) {
			t.Fatalf("the later WithGzipLevel lost: %T", got)
		}
	}
}

// Run with -race.
func TestOneOptionConfiguresTransportsBuiltAtOnce(t *testing.T) {
	option := WithCompressor("X-Custom", httpxtest.CountingGzip{Decompressed: new(atomic.Int32)})
	var builds sync.WaitGroup
	for range 4 {
		builds.Go(func() {
			transport, err := New(http.DefaultTransport, option)
			if err != nil || !slices.Contains(transport.encodings, "x-custom") {
				t.Errorf("New = %v, %v; want it to advertise x-custom", transport, err)
			}
		})
	}
	builds.Wait()
}

func TestCompressionRejectsUnavailableEncodings(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts []Option
	}{
		{"neither built in nor supplied", []Option{WithEncodings("gzip", "x-missing")}},
		{"brotli without its compressor", []Option{WithEncodings(EncodingBrotli)}},
		{"empty", []Option{WithEncodings("gzip", " ")}},
		{"listed twice", []Option{WithEncodings("gzip", "GZIP")}},
		{"a nil compressor", []Option{WithCompressor("x-custom", nil)}},
		{"a compressor that is a nil pointer", []Option{WithCompressor("x-custom", (*gzipCompressor)(nil))}},
		{"a supplied coding replaced by another list", []Option{WithEncodings("x-custom"), WithEncodings("x-missing"), WithCompressor("x-custom", httpxtest.CountingGzip{Decompressed: new(atomic.Int32)})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(http.DefaultTransport, tt.opts...)
			if !errors.Is(err, cfgerr.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
	transport, err := New(http.DefaultTransport, WithEncodings())
	if err != nil || len(transport.encodings) != 0 {
		t.Fatalf("an empty list advertises nothing: %v, %v", transport, err)
	}
	_, err = transport.Compress([]byte("x"), "GZIP")
	if err == nil {
		t.Fatal("Compress used gzip, which this transport was neither given nor advertises")
	}
	transport, err = New(http.DefaultTransport, WithEncodings("gzip"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.Compress([]byte("x"), "GZIP")
	if err != nil {
		t.Fatalf("Compress compares encodings case-insensitively: %v", err)
	}
	got := strings.Join(transport.encodings, ",")
	if got != "gzip" {
		t.Fatalf("Encodings %q", got)
	}
}
