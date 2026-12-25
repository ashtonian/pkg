// Package brotli provides brotli compression support for httpx.
//
// Importing the package changes no transport. Give a compression transport
// the compressor, and it advertises "br" in Accept-Encoding ahead of gzip
// and deflate and decompresses brotli-encoded responses:
//
//	httpx.NewClient(httpx.WithCompression(
//		compress.WithCompressor(compress.EncodingBrotli, brotli.New())))
package brotli

import (
	"bytes"
	"io"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/ashtonian/pkg/httpx/compress"
)

// DefaultLevel is the default brotli compression level (0-11).
// Level 4 provides a good balance between speed and compression ratio.
const DefaultLevel = 4

// Compressor implements compress.Compressor for brotli.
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
	compressed := buf.Bytes()
	return compressed, nil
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
var _ compress.Compressor = (*Compressor)(nil)
