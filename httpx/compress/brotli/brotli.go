// Package brotli provides brotli compression support for httpx.
//
// Import this package to enable brotli compression:
//
//	import _ "github.com/ashtonian/pkg/httpx/compress/brotli"
//
// This will automatically register brotli as a compression option with httpx.
// Once imported, the CompressionTransport will include "br" in Accept-Encoding
// headers and can decompress brotli-encoded responses.
package brotli

import (
	"bytes"
	"io"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/ashtonian/pkg/httpx"
)

func init() {
	httpx.RegisterCompressor(httpx.EncodingBrotli, func() httpx.Compressor {
		factory := New()
		return factory
	})
}

// DefaultLevel is the default brotli compression level (0-11).
// Level 4 provides a good balance between speed and compression ratio.
const DefaultLevel = 4

// Compressor implements httpx.Compressor for brotli.
type Compressor struct {
	level int
	pool  sync.Pool
}

// New creates a new brotli compressor with the default compression level.
func New() *Compressor {
	compressor := NewWithLevel(DefaultLevel)
	return compressor
}

// NewWithLevel creates a new brotli compressor with the specified level (0-11).
// Higher levels provide better compression but are slower.
func NewWithLevel(level int) *Compressor {
	compressor := &Compressor{level: level}
	return compressor
}

// WithLevel returns a new compressor with the specified compression level.
// This implements the interface expected by httpx.WithBrotliLevel.
func (c *Compressor) WithLevel(level int) httpx.Compressor {
	compressor := NewWithLevel(level)
	return compressor
}

// Compress compresses data using brotli.
func (c *Compressor) Compress(data []byte, buf *bytes.Buffer) ([]byte, error) {
	w := c.getWriter(buf)
	defer c.putWriter(w)

	_, err := w.Write(data)
	if err != nil {
		return nil, err
	}
	err = w.Close()
	if err != nil {
		return nil, err
	}
	compress := buf.Bytes()
	return compress, nil
}

// Decompress wraps a reader with brotli decompression.
func (c *Compressor) Decompress(r io.Reader) (io.Reader, error) {
	decompress := brotli.NewReader(r)
	return decompress, nil
}

func (c *Compressor) getWriter(buf *bytes.Buffer) *brotli.Writer {
	w := c.pool.Get()
	if w != nil {
		bw := w.(*brotli.Writer)
		bw.Reset(buf)
		return bw
	}
	writer := brotli.NewWriterLevel(buf, c.level)
	return writer
}

func (c *Compressor) putWriter(w *brotli.Writer) {
	c.pool.Put(w)
}

// Ensure Compressor implements the interface.
var _ httpx.Compressor = (*Compressor)(nil)
