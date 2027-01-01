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
	"net/http"
	"sync"

	"github.com/andybalholm/brotli"
	"github.com/ashtonian/pkg/httpx/compress"
)

// DefaultLevel is the default brotli compression level (0-11).
// Level 4 provides a good balance between speed and compression ratio.
const DefaultLevel = 4

// Compressor implements compress.Compressor for brotli. Its methods may be
// called concurrently.
type Compressor struct {
	level    int
	pool     sync.Pool
	decoders sync.Pool
}

// New creates a new brotli compressor with the default compression level.
func New() *Compressor {
	compressor := NewWithLevel(DefaultLevel)
	return compressor
}

// NewWithLevel creates a new brotli compressor with the specified level (0-11).
// Higher levels provide better compression but are slower. The encoder clamps
// a level outside that range.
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

// Decompress wraps a reader with brotli decompression. The reader it returns is
// also an io.Closer: Close gives its buffers to a later call and leaves r open.
// A reader that is never closed is collected as any other value.
func (c *Compressor) Decompress(r io.Reader) (io.Reader, error) {
	decoder := c.getDecoder(r)
	decompress := &pooledReader{pool: &c.decoders, decoder: decoder}
	return decompress, nil
}

func (c *Compressor) getDecoder(r io.Reader) *brotli.Reader {
	pooled := c.decoders.Get()
	if pooled != nil {
		decoder := pooled.(*brotli.Reader)
		_ = decoder.Reset(r) // documented to return nil
		return decoder
	}
	decoder := brotli.NewReader(r)
	return decoder
}

// pooledReader reads one stream. Close returns the decoder, after which a Read
// fails here instead of reaching the stream that borrows it next.
type pooledReader struct {
	pool    *sync.Pool
	decoder *brotli.Reader // nil once closed
	err     error          // what the last Read returned
}

func (r *pooledReader) Read(p []byte) (int, error) {
	if r.decoder == nil {
		return 0, r.err
	}
	n, err := r.decoder.Read(p)
	r.err = err
	return n, err
}

func (r *pooledReader) Close() error {
	if r.decoder == nil {
		return nil
	}
	if r.err == nil {
		r.err = http.ErrBodyReadAfterClose
	}
	_ = r.decoder.Reset(nil) // an idle decoder holds no stream
	r.pool.Put(r.decoder)
	r.decoder = nil
	return nil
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
