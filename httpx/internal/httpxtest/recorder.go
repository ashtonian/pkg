package httpxtest

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// CountingGzip delegates to gzip and counts Decompress calls.
type CountingGzip struct{ Decompressed *atomic.Int32 }

func (CountingGzip) Compress(data []byte, buf *bytes.Buffer) ([]byte, error) {
	w := gzip.NewWriter(buf)
	_, err := w.Write(data)
	if err != nil {
		return nil, err
	}
	err = w.Close()
	if err != nil {
		return nil, err
	}
	compressed := buf.Bytes()
	return compressed, nil
}

func (c CountingGzip) Decompress(r io.Reader) (io.Reader, error) {
	c.Decompressed.Add(1)
	decompress, err := gzip.NewReader(r)
	return decompress, err
}

// LogRecorder captures exactly what a logging.Hook receives.
type LogRecorder struct {
	Req  *http.Request
	Resp *http.Response
	Err  error
}

func (h *LogRecorder) LogRequest(req *http.Request) { h.Req = req }

func (h *LogRecorder) LogResponse(_ *http.Request, resp *http.Response, _ time.Duration, err error) {
	h.Resp, h.Err = resp, err
}
