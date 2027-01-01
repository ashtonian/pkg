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
	"strings"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// encodeWith returns text as the writer that open makes encodes it.
func encodeWith(t *testing.T, text string, open func(io.Writer) io.WriteCloser) []byte {
	t.Helper()
	var encoded bytes.Buffer
	w := open(&encoded)
	_, err := io.WriteString(w, text)
	if err != nil {
		t.Fatal(err)
	}
	httpxtest.Close(t, w)
	stream := encoded.Bytes()
	return stream
}

func asGzip(w io.Writer) io.WriteCloser {
	writer := gzip.NewWriter(w)
	return writer
}

func asZlib(w io.Writer) io.WriteCloser {
	writer := zlib.NewWriter(w)
	return writer
}

func asRawDeflate(w io.Writer) io.WriteCloser {
	writer, err := flate.NewWriter(w, flate.DefaultCompression)
	if err != nil {
		panic(err)
	}
	return writer
}

// decoded is the body of a response whose encoded bytes are encoded.
func decoded(t *testing.T, c Compressor, encoded []byte) *decompressReader {
	t.Helper()
	body := &decompressReader{body: io.NopCloser(bytes.NewReader(encoded)), compressor: c, encoding: "test"}
	return body
}

// A decoder serves one response after another, whatever the last one was:
// read to its end, abandoned half way, malformed or in the other format.
func TestDecoderIsReusedAcrossResponses(t *testing.T) {
	long := strings.Repeat("a window of earlier text ", 4000)
	malformed := []byte("not an encoded stream")
	tests := []struct {
		name       string
		compressor Compressor
		encoded    [][]byte
	}{
		{"gzip", newGzipCompressor(gzip.DefaultCompression), [][]byte{encodeWith(t, long, asGzip)}},
		{"deflate", newDeflateCompressor(flate.DefaultCompression), [][]byte{encodeWith(t, long, asZlib), encodeWith(t, long, asRawDeflate)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for range 3 {
				for _, encoded := range tt.encoded {
					abandoned := decoded(t, tt.compressor, encoded)
					_, err := io.ReadFull(abandoned, make([]byte, 100))
					if err != nil {
						t.Fatal(err)
					}
					httpxtest.Close(t, abandoned)

					broken := decoded(t, tt.compressor, malformed)
					_, err = io.ReadAll(broken)
					if err == nil {
						t.Fatal("a malformed stream decoded")
					}
					httpxtest.Close(t, broken)

					truncated := decoded(t, tt.compressor, encoded[:len(encoded)/2])
					_, err = io.ReadAll(truncated)
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatalf("a truncated stream ended with %v", err)
					}
					httpxtest.Close(t, truncated)

					whole := decoded(t, tt.compressor, encoded)
					text, err := io.ReadAll(whole)
					if err != nil {
						t.Fatal(err)
					}
					if string(text) != long {
						t.Fatalf("decoded %d bytes that differ from the %d sent", len(text), len(long))
					}
					httpxtest.Close(t, whole)
				}
			}
		})
	}
}

// Closing a body gives its decoder to the next response, so a caller that
// reads on, or closes twice, must not reach it.
func TestReadAfterCloseLeavesTheNextResponseAlone(t *testing.T) {
	compressor := newGzipCompressor(gzip.DefaultCompression)
	first := decoded(t, compressor, encodeWith(t, strings.Repeat("first ", 2000), asGzip))
	_, err := io.ReadFull(first, make([]byte, 10))
	if err != nil {
		t.Fatal(err)
	}
	httpxtest.Close(t, first)

	want := strings.Repeat("second ", 2000)
	second := decoded(t, compressor, encodeWith(t, want, asGzip))
	head := make([]byte, 10)
	_, err = io.ReadFull(second, head)
	if err != nil {
		t.Fatal(err)
	}
	n, err := first.Read(make([]byte, 10))
	if n != 0 || !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Fatalf("a read after Close returned %d bytes and %v", n, err)
	}
	httpxtest.Close(t, first)

	rest, err := io.ReadAll(second)
	if err != nil {
		t.Fatal(err)
	}
	got := string(head) + string(rest)
	if got != want {
		t.Fatal("the closed body disturbed the next one")
	}
	httpxtest.Close(t, second)
	_, err = second.Read(make([]byte, 10))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("a body read to its end and closed returns %v, want EOF", err)
	}
}

func TestDecodersServeConcurrentResponses(t *testing.T) {
	compressor := newGzipCompressor(gzip.DefaultCompression)
	var group sync.WaitGroup
	for i := range 8 {
		want := strings.Repeat(string(rune('a'+i)), 50_000)
		encoded := encodeWith(t, want, asGzip)
		group.Go(func() {
			for range 50 {
				body := decoded(t, compressor, encoded)
				text, err := io.ReadAll(body)
				_ = body.Close()
				if err != nil || string(text) != want {
					t.Errorf("response %d decoded to %d bytes, %v", i, len(text), err)
					return
				}
			}
		})
	}
	group.Wait()
}
