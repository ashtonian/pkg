//go:build unit

package httpbody

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReleaseWhenBodyDone(t *testing.T) {
	t.Run("EOF releases once", func(t *testing.T) {
		var n atomic.Int32
		resp := ReleaseWhenDone(&http.Response{Body: io.NopCloser(strings.NewReader("abc"))}, func() { n.Add(1) })
		_, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		count := n.Load()
		if count != 1 {
			t.Fatalf("released %d times", n.Load())
		}
	})
	t.Run("close releases", func(t *testing.T) {
		var n atomic.Int32
		resp := ReleaseWhenDone(&http.Response{Body: io.NopCloser(strings.NewReader("abc"))}, func() { n.Add(1) })
		count := n.Load()
		if count != 0 {
			t.Fatal("released before the body was used")
		}
		_ = resp.Body.Close()
		count = n.Load()
		if count != 1 {
			t.Fatalf("released %d times", n.Load())
		}
	})
	t.Run("no body releases immediately", func(t *testing.T) {
		var n atomic.Int32
		resp := ReleaseWhenDone(&http.Response{Body: http.NoBody}, func() { n.Add(1) })
		count := n.Load()
		_ = resp.Body.Close()
		if count != 1 {
			t.Fatalf("released %d times", count)
		}
	})
	t.Run("upgrade body keeps its writer", func(t *testing.T) {
		rw := &readWriteBody{Reader: strings.NewReader("")}
		resp := ReleaseWhenDone(&http.Response{StatusCode: http.StatusSwitchingProtocols, Body: rw}, func() {})
		defer func() { _ = resp.Body.Close() }()
		w, ok := resp.Body.(io.Writer)
		if !ok {
			t.Fatal("upgrade body lost its writer")
		}
		_, err := w.Write([]byte("x"))
		if err != nil || rw.written != "x" {
			t.Fatalf("write did not reach the connection: %v %q", err, rw.written)
		}
	})
}

type readWriteBody struct {
	io.Reader
	written string
}

func (b *readWriteBody) Write(p []byte) (int, error) {
	b.written += string(p)
	n := len(p)
	return n, nil
}

func (b *readWriteBody) Close() error { return nil }

func TestCloneRequest(t *testing.T) {
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://example.com", nil)
	req.Header.Set("X-Custom", "value")

	clone := CloneRequest(req)

	if clone.Method != req.Method {
		t.Errorf("expected method %s, got %s", req.Method, clone.Method)
	}
	url := clone.URL.String()
	urlString := req.URL.String()
	if url != urlString {
		t.Errorf("expected URL %s, got %s", req.URL.String(), clone.URL.String())
	}
	xCustom := clone.Header.Get("X-Custom")
	if xCustom != "value" {
		t.Errorf("expected header X-Custom=value")
	}

	// Modifying clone should not affect original
	clone.Header.Set("X-Custom", "modified")
	header := req.Header.Get("X-Custom")
	if header != "value" {
		t.Error("modifying clone affected original request")
	}
}
