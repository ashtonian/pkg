//go:build unit

package brotli

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestBrotliCompressor(t *testing.T) {
	c := New()

	data := []byte("test data for brotli compression - repeated content for better compression ratio")
	var buf bytes.Buffer

	compressed, err := c.Compress(data, &buf)
	if err != nil {
		t.Fatalf("compress failed: %v", err)
	}

	if len(compressed) == 0 {
		t.Error("expected non-empty compressed data")
	}

	// Verify decompression
	dr, err := c.Decompress(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("decompress failed: %v", err)
	}

	decompressed, err := io.ReadAll(dr)
	if err != nil {
		t.Fatalf("read decompressed failed: %v", err)
	}

	if !bytes.Equal(data, decompressed) {
		t.Errorf("decompressed data doesn't match original")
	}
}

func TestBrotliWithLevel(t *testing.T) {
	c := NewWithLevel(11) // Maximum compression

	data := []byte("test data for high compression")
	var buf bytes.Buffer

	compressed, err := c.Compress(data, &buf)
	if err != nil {
		t.Fatalf("compress failed: %v", err)
	}

	if len(compressed) == 0 {
		t.Error("expected non-empty compressed data")
	}
}

// A decoder serves one stream after another, whatever the last one was, and a
// closed reader does not reach the stream that borrowed its decoder.
func TestDecoderIsReused(t *testing.T) {
	c := New()
	want := strings.Repeat("a window of earlier text ", 4000)
	encoded, err := c.Compress([]byte(want), new(bytes.Buffer))
	if err != nil {
		t.Fatal(err)
	}
	open := func(stream []byte) io.ReadCloser {
		r, openErr := c.Decompress(bytes.NewReader(stream))
		if openErr != nil {
			t.Fatal(openErr)
		}
		reader := r.(io.ReadCloser)
		return reader
	}
	for range 3 {
		abandoned := open(encoded)
		_, err = io.ReadFull(abandoned, make([]byte, 100))
		if err != nil {
			t.Fatal(err)
		}
		_ = abandoned.Close()

		broken := open([]byte("not a brotli stream"))
		_, err = io.ReadAll(broken)
		if err == nil {
			t.Fatal("a malformed stream decoded")
		}
		_ = broken.Close()

		truncated := open(encoded[:len(encoded)/2])
		_, err = io.ReadAll(truncated)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("a truncated stream ended with %v", err)
		}
		_ = truncated.Close()

		whole := open(encoded)
		head := make([]byte, 100)
		_, err = io.ReadFull(whole, head)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		n, err = abandoned.Read(make([]byte, 100))
		if n != 0 || !errors.Is(err, http.ErrBodyReadAfterClose) {
			t.Fatalf("a read after Close returned %d bytes and %v", n, err)
		}
		_ = abandoned.Close()
		var rest []byte
		rest, err = io.ReadAll(whole)
		if err != nil {
			t.Fatal(err)
		}
		got := string(head) + string(rest)
		if got != want {
			t.Fatal("the decoded text differs from what was sent")
		}
		_ = whole.Close()
	}
}
