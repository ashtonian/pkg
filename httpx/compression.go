package httpx

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
)

func init() {
	// Register stdlib compressors by default
	RegisterCompressor(EncodingGzip, func() Compressor {
		factory := newGzipCompressor(gzip.DefaultCompression)
		return factory
	})
	RegisterCompressor(EncodingDeflate, func() Compressor {
		factory := newDeflateCompressor(flate.DefaultCompression)
		return factory
	})
}

// Compressor handles compression and decompression for a specific encoding.
// Implement this interface to add custom compression algorithms.
type Compressor interface {
	// Compress compresses data, using the provided buffer for output.
	// Returns the compressed bytes (may be a slice of buf's backing array).
	Compress(data []byte, buf *bytes.Buffer) ([]byte, error)

	// Decompress wraps a reader with decompression.
	Decompress(r io.Reader) (io.Reader, error)
}

// CompressionTransport negotiates response content encodings and lazily
// decompresses supported complete responses. It does not compress outgoing
// request bodies; callers can use Compress explicitly for that purpose.
type CompressionTransport struct {
	base        http.RoundTripper
	pool        *BufferPool
	encodings   []string              // Priority order for Accept-Encoding
	compressors map[string]Compressor // By lowercase content coding
	options     compressionOptions
}

// compressionOptions is what the options asked for. NewCompressionTransport
// resolves it once every option has applied, so no option's effect depends
// on where it appears relative to another.
type compressionOptions struct {
	// encodings is WithEncodings' advertisement, used when selected.
	encodings []string
	selected  bool
	// overrides are this transport's own implementations, by coding: the
	// last WithCompressor or level option for a coding wins.
	overrides map[string]Compressor
	// added are WithCompressor's codings in option order, advertised ahead
	// of the defaults when no WithEncodings selects the list.
	added []string
	errs  []error
}

func (o *compressionOptions) override(encoding string, c Compressor) {
	if o.overrides == nil {
		o.overrides = make(map[string]Compressor)
	}
	o.overrides[encoding] = c
}

// defaultEncodings are advertised, in this order, when registered.
var defaultEncodings = []string{EncodingBrotli, EncodingGzip, EncodingDeflate}

// CompressionOption configures a CompressionTransport.
type CompressionOption func(*CompressionTransport)

// NewCompressionTransport creates a new compression transport.
//
// By default, it advertises the encodings added with WithCompressor and then
// the registered brotli, gzip and deflate encodings, in that order without
// quality weights. The server chooses the encoding. WithEncodings replaces
// that list. Each advertised encoding uses this transport's own
// implementation when WithCompressor or a level option supplied one, and
// the registered compressor otherwise; the order of the options never
// changes which implementation is used.
// The transport automatically decompresses complete response bodies. Partial
// representations retain their encoding and byte offsets; Range and HEAD
// requests do not receive an automatic Accept-Encoding header.
//
// The transport alone decides what the origin sees, over any base: a base
// that negotiates on its own, as net/http's transparent gzip does, sees an
// Accept-Encoding it must keep, or a Range or HEAD request it leaves alone.
//
// To enable brotli support, import the compress/brotli submodule:
//
//	import _ "github.com/ashtonian/pkg/httpx/compress/brotli"
func NewCompressionTransport(base http.RoundTripper, opts ...CompressionOption) (*CompressionTransport, error) {
	if isNil(base) {
		err := invalidConfig("compression: base transport is nil")
		return nil, err
	}

	t := &CompressionTransport{base: base, pool: defaultPool}
	for _, opt := range opts {
		opt(t)
	}
	o := &t.options
	if t.pool == nil {
		o.errs = append(o.errs, invalidConfig("compression: WithCompressionPool requires a non-nil pool"))
	}

	encodings := o.encodings
	if !o.selected {
		encodings = slices.Clone(o.added)
		for _, enc := range defaultEncodings {
			if HasCompressor(enc) && !slices.Contains(encodings, enc) {
				encodings = append(encodings, enc)
			}
		}
	}
	t.compressors = maps.Clone(o.overrides)
	if t.compressors == nil {
		t.compressors = make(map[string]Compressor, len(encodings))
	}
	for _, enc := range encodings {
		_, ok := t.compressors[enc]
		if ok {
			continue
		}
		c, ok := GetCompressor(enc)
		if !ok {
			o.errs = append(o.errs, invalidConfig("compression: WithEncodings: no compressor registered or supplied for %q", enc))
			continue
		}
		t.compressors[enc] = c
	}
	t.encodings = encodings
	err := errors.Join(o.errs...)
	if err != nil {
		return nil, err
	}
	t.options = compressionOptions{}
	return t, nil
}

// contentCoding returns encoding as the transport compares it: content
// codings are case-insensitive (RFC 9110 §8.4.1).
func contentCoding(encoding string) string {
	coding := strings.ToLower(strings.TrimSpace(encoding))
	return coding
}

// WithEncodings sets the advertised encoding list, in this order and
// without quality weights; the last WithEncodings wins. An empty list
// advertises "identity", so the origin sends no coding. It selects which
// encodings are advertised, never their implementation: each needs a
// registered compressor or one this transport was given with WithCompressor
// or a level option, wherever that option appears, or construction fails.
// Encodings compare case-insensitively; naming one twice is an error.
func WithEncodings(encodings ...string) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		o := &t.options
		o.selected = true
		o.encodings = o.encodings[:0:0]
		for _, enc := range encodings {
			enc = contentCoding(enc)
			switch {
			case enc == "":
				o.errs = append(o.errs, invalidConfig("compression: WithEncodings: empty encoding"))
			case slices.Contains(o.encodings, enc):
				o.errs = append(o.errs, invalidConfig("compression: WithEncodings: %q listed twice", enc))
			default:
				o.encodings = append(o.encodings, enc)
			}
		}
	}
	return compressionOption
}

// WithCompressor gives this transport its own implementation of an
// encoding, used instead of the registered one wherever the option appears.
// It can override a built-in compressor. Without WithEncodings, the encoding
// is advertised ahead of the registered defaults; with it, list the encoding
// there to advertise it. Either way the transport decodes responses in it.
func WithCompressor(encoding string, c Compressor) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		o := &t.options
		encoding = contentCoding(encoding)
		if encoding == "" || c == nil {
			o.errs = append(o.errs, invalidConfig("compression: WithCompressor requires an encoding and a non-nil compressor"))
			return
		}
		o.override(encoding, c)
		if !slices.Contains(o.added, encoding) {
			o.added = append(o.added, encoding)
		}
	}
	return compressionOption
}

// WithBrotliLevel sets the brotli compression level (0-11). It is this
// transport's brotli implementation, like WithCompressor for br: the last of
// the two wins. Requires brotli to be registered via
// import _ "github.com/ashtonian/pkg/httpx/compress/brotli".
func WithBrotliLevel(level int) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		o := &t.options
		if level < 0 || level > 11 {
			o.errs = append(o.errs, invalidConfig("compression: WithBrotliLevel must be within [0, 11], got %d", level))
			return
		}
		c, ok := GetCompressor(EncodingBrotli)
		if !ok {
			o.errs = append(o.errs, invalidConfig("compression: WithBrotliLevel: brotli is not registered (import github.com/ashtonian/pkg/httpx/compress/brotli)"))
			return
		}
		lc, ok := c.(interface{ WithLevel(int) Compressor })
		if !ok {
			o.errs = append(o.errs, invalidConfig("compression: WithBrotliLevel: registered brotli compressor does not support levels"))
			return
		}
		o.override(EncodingBrotli, lc.WithLevel(level))
	}
	return compressionOption
}

// WithGzipLevel sets the gzip compression level: gzip.HuffmanOnly (-2),
// gzip.DefaultCompression (-1), or 0 through 9. It is this transport's gzip
// implementation, like WithCompressor for gzip: the last of the two wins.
func WithGzipLevel(level int) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		if !validDeflateLevel(level) {
			t.options.errs = append(t.options.errs, invalidConfig("compression: WithGzipLevel must be within [%d, %d], got %d", gzip.HuffmanOnly, gzip.BestCompression, level))
			return
		}
		t.options.override(EncodingGzip, newGzipCompressor(level))
	}
	return compressionOption
}

// WithDeflateLevel sets the deflate compression level: flate.HuffmanOnly
// (-2), flate.DefaultCompression (-1), or 0 through 9. It is this
// transport's deflate implementation, like WithCompressor for deflate: the
// last of the two wins.
func WithDeflateLevel(level int) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		if !validDeflateLevel(level) {
			t.options.errs = append(t.options.errs, invalidConfig("compression: WithDeflateLevel must be within [%d, %d], got %d", flate.HuffmanOnly, flate.BestCompression, level))
			return
		}
		t.options.override(EncodingDeflate, newDeflateCompressor(level))
	}
	return compressionOption
}

// validDeflateLevel reports whether level is accepted by compress/flate
// (and therefore by gzip and zlib, which share its level range).
func validDeflateLevel(level int) bool {
	ok := level >= flate.HuffmanOnly && level <= flate.BestCompression
	return ok
}

// WithCompressionPool sets the buffer pool.
func WithCompressionPool(pool *BufferPool) CompressionOption {
	compressionOption := func(t *CompressionTransport) {
		t.pool = pool
	}
	return compressionOption
}

// RoundTrip implements http.RoundTripper.
func (t *CompressionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := cloneRequest(req)
	// A base that negotiates on its own looks these up under their canonical
	// keys; under any other spelling it would add Accept-Encoding behind
	// this transport and decode what the caller asked to keep.
	canonicalizeKey(clone.Header, "Range")
	canonicalizeKey(clone.Header, "Accept-Encoding")

	// Negotiate complete representations only; range offsets refer to the
	// encoded bytes, and HEAD carries no body to decode.
	negotiate := clone.Method != http.MethodHead && len(clone.Header.Values("Range")) == 0
	matched := negotiate && clone.Header.Get("Accept-Encoding") == ""
	if matched {
		accept := "identity"
		if len(t.encodings) > 0 {
			accept = strings.Join(t.encodings, ", ")
		}
		clone.Header.Set("Accept-Encoding", accept)
	}

	resp, err := t.base.RoundTrip(clone)
	if err != nil {
		return nil, err
	}

	if bodiless(clone, resp) {
		return resp, nil
	}
	matched = resp.StatusCode == http.StatusPartialContent || resp.Header.Get("Content-Range") != ""
	if matched {
		return resp, nil // byte ranges refer to the encoded representation
	}
	encoding := contentCoding(resp.Header.Get("Content-Encoding"))
	c, ok := t.compressors[encoding]
	if !ok {
		return resp, nil // identity, stacked or unknown codings reach the caller as sent
	}

	// Decoding starts on the first Read, as net/http does for gzip: headers
	// return without waiting for body bytes, and a malformed stream fails
	// the read rather than the round trip.
	resp.Body = &decompressReader{body: resp.Body, compressor: c, encoding: encoding}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Uncompressed = true

	return resp, nil
}

// canonicalizeKey moves the values of every spelling of name in h under its
// canonical key, in sorted key order, as headerValuesFold reads them.
func canonicalizeKey(h http.Header, name string) {
	values := headerValuesFold(h, name)
	if len(values) == 0 {
		return
	}
	for key := range h {
		if strings.EqualFold(key, name) {
			delete(h, key)
		}
	}
	h[http.CanonicalHeaderKey(name)] = values
}

// bodiless reports whether resp carries no body to decode, whatever its
// Content-Encoding says (RFC 9110 §6.4.1).
func bodiless(req *http.Request, resp *http.Response) bool {
	switch {
	case req.Method == http.MethodHead, resp.Body == nil, resp.Body == http.NoBody:
		return true
	case resp.StatusCode == http.StatusNoContent, resp.StatusCode == http.StatusResetContent, resp.StatusCode == http.StatusNotModified:
		return true
	}
	ok := resp.StatusCode >= 100 && resp.StatusCode < 200
	return ok
}

// Compress compresses data using the specified encoding, compared
// case-insensitively.
func (t *CompressionTransport) Compress(data []byte, encoding string) ([]byte, error) {
	c, ok := t.compressors[contentCoding(encoding)]
	if !ok {
		err := fmt.Errorf("httpx: unsupported encoding: %s", encoding)
		return nil, err
	}

	buf := t.pool.Get()
	defer t.pool.Put(buf)

	compressed, err := c.Compress(data, buf)
	if err != nil {
		return nil, err
	}

	// Copy result since buffer goes back to pool
	result := make([]byte, len(compressed))
	copy(result, compressed)
	return result, nil
}

// decompressReader decodes body on demand. mu serialises Read and the
// decompressor's Close; Close closes body first so a blocked Read returns.
type decompressReader struct {
	body       io.ReadCloser
	compressor Compressor
	encoding   string

	mu  sync.Mutex
	r   io.Reader // nil until the first Read
	err error
}

func (d *decompressReader) Read(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.r == nil && d.err == nil {
		r, err := d.compressor.Decompress(d.body)
		if err != nil {
			// A failed constructor may return a typed nil reader; keep d.r nil.
			d.err = fmt.Errorf("httpx: decompress %s: %w", d.encoding, err)
		} else {
			d.r = r
		}
	}
	if d.err != nil {
		return 0, d.err
	}
	r, err := d.r.Read(p)
	return r, err
}

func (d *decompressReader) Close() error {
	err := d.body.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.r.(io.Closer)
	if ok {
		// Releases decoder resources; stream integrity was already reported by Read.
		_ = c.Close()
	}
	return err
}

// gzipCompressor implements Compressor for gzip with writer pooling.
type gzipCompressor struct {
	level int
	pool  sync.Pool
}

func newGzipCompressor(level int) *gzipCompressor {
	compressor := &gzipCompressor{level: level}
	return compressor
}

func (c *gzipCompressor) Compress(data []byte, buf *bytes.Buffer) ([]byte, error) {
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

func (c *gzipCompressor) Decompress(r io.Reader) (io.Reader, error) {
	decompress, err := gzip.NewReader(r)
	return decompress, err
}

func (c *gzipCompressor) getWriter(buf *bytes.Buffer) *gzip.Writer {
	pool := c.pool.Get()
	if pool != nil {
		gw := pool.(*gzip.Writer)
		gw.Reset(buf)
		return gw
	}
	w, _ := gzip.NewWriterLevel(buf, c.level)
	return w
}

func (c *gzipCompressor) putWriter(w *gzip.Writer) {
	c.pool.Put(w)
}

// deflateCompressor implements the HTTP "deflate" coding: the zlib format
// (RFC 1950) around DEFLATE data (RFC 9110 §8.4.1.2), with writer pooling.
type deflateCompressor struct {
	level int
	pool  sync.Pool
}

func newDeflateCompressor(level int) *deflateCompressor {
	compressor := &deflateCompressor{level: level}
	return compressor
}

func (c *deflateCompressor) Compress(data []byte, buf *bytes.Buffer) ([]byte, error) {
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

// Decompress reads the zlib format. A body without a zlib header is read as
// raw DEFLATE, which some servers send for "deflate"; browsers and curl
// accept both.
func (c *deflateCompressor) Decompress(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	header, err := br.Peek(2)
	if err == nil && isZlibHeader(header) {
		var decompress io.ReadCloser
		decompress, err = zlib.NewReader(br)
		return decompress, err
	}
	decompress := flate.NewReader(br)
	return decompress, nil
}

// isZlibHeader reports whether h starts a zlib stream: compression method 8
// and a header checksum that is a multiple of 31 (RFC 1950 §2.2).
func isZlibHeader(h []byte) bool {
	ok := h[0]&0x0f == 8 && (uint16(h[0])<<8|uint16(h[1]))%31 == 0
	return ok
}

func (c *deflateCompressor) getWriter(buf *bytes.Buffer) *zlib.Writer {
	pool := c.pool.Get()
	if pool != nil {
		zw := pool.(*zlib.Writer)
		zw.Reset(buf)
		return zw
	}
	w, _ := zlib.NewWriterLevel(buf, c.level) // level validated at construction
	return w
}

func (c *deflateCompressor) putWriter(w *zlib.Writer) {
	c.pool.Put(w)
}

// Ensure built-in compressors implement the interface.
var (
	_ Compressor = (*gzipCompressor)(nil)
	_ Compressor = (*deflateCompressor)(nil)
)

// CloseIdleConnections forwards to the wrapped transport.
func (t *CompressionTransport) CloseIdleConnections() { closeIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *CompressionTransport) Unwrap() http.RoundTripper { return t.base }
