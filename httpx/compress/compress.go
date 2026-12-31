// Package compress negotiates response content encodings and decodes them.
//
// [New] wraps a transport. It asks for gzip and deflate, and for any encoding
// given a [Compressor] with [WithCompressor], such as Brotli from the
// compress/brotli module. A supported, complete response body is decoded
// lazily as it is read: a read error remains a body-read error, and a partial
// representation keeps its encoded bytes. net/http's transport handles gzip
// alone; this layer adds the choice of encodings and works on any transport.
//
// Request bodies are not compressed. [Transport.Compress] encodes one for a
// caller that wants to.
package compress

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// Compressor handles compression and decompression for a specific encoding.
// Implement this interface to add custom compression algorithms.
type Compressor interface {
	// Compress compresses data, using the provided buffer for output.
	// Returns the compressed bytes (may be a slice of buf's backing array).
	Compress(data []byte, buf *bytes.Buffer) ([]byte, error)

	// Decompress wraps a reader with decompression.
	Decompress(r io.Reader) (io.Reader, error)
}

// Transport negotiates response content encodings and lazily
// decompresses supported complete responses. It does not compress outgoing
// request bodies; callers can use Compress explicitly for that purpose.
type Transport struct {
	base        http.RoundTripper
	pool        *BufferPool
	encodings   []string              // Priority order for Accept-Encoding
	compressors map[string]Compressor // By lowercase content coding
	options     compressionOptions
}

// compressionOptions is what the options asked for. New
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

// compressionBufferSize is the starting capacity of the buffers in the pool
// a transport makes for itself.
const compressionBufferSize = 32 << 10

// builtinCompressor returns a new compressor for a built-in encoding, gzip
// or deflate, at its default level. Every transport gets its own.
func builtinCompressor(encoding string) (Compressor, bool) {
	switch encoding {
	case EncodingGzip:
		compressor := newGzipCompressor(gzip.DefaultCompression)
		return compressor, true
	case EncodingDeflate:
		compressor := newDeflateCompressor(flate.DefaultCompression)
		return compressor, true
	default:
		return nil, false
	}
}

// Option configures a Transport.
type Option func(*Transport)

// New creates a new compression transport.
//
// By default, it advertises the encodings added with WithCompressor and then
// gzip and deflate, in that order without quality weights. The server
// chooses the encoding. WithEncodings replaces that list. Each advertised
// encoding uses the implementation WithCompressor or a level option
// supplied, and the built-in gzip or deflate otherwise; the order of the
// options never changes which implementation is used.
// The transport automatically decompresses complete response bodies. Partial
// representations retain their encoding and byte offsets; Range and HEAD
// requests do not receive an automatic Accept-Encoding header.
//
// The transport alone decides what the origin sees, over any base: a base
// that negotiates on its own, as net/http's transparent gzip does, sees an
// Accept-Encoding it must keep, or a Range or HEAD request it leaves alone.
//
// Brotli is the compress/brotli module's:
//
//	compress.WithCompressor(compress.EncodingBrotli, brotli.New())
func New(base http.RoundTripper, opts ...Option) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("compression: base transport is nil")
		return nil, err
	}

	t := &Transport{base: base, pool: newBufferPool(compressionBufferSize)}
	for _, opt := range opts {
		opt(t)
	}
	o := &t.options
	if t.pool == nil {
		o.errs = append(o.errs, cfgerr.Invalid("compression: WithPool requires a non-nil pool"))
	}

	encodings := o.encodings
	if !o.selected {
		encodings = slices.Clone(o.added)
		for _, enc := range []string{EncodingGzip, EncodingDeflate} {
			if !slices.Contains(encodings, enc) {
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
		c, ok := builtinCompressor(enc)
		if !ok {
			o.errs = append(o.errs, cfgerr.Invalid("compression: WithEncodings: %q is not built in and no WithCompressor supplies it", enc))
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
// encodings are advertised, never their implementation: each is gzip,
// deflate, or one this transport was given with WithCompressor, wherever
// that option appears, or construction fails.
// Encodings compare case-insensitively; naming one twice is an error.
func WithEncodings(encodings ...string) Option {
	compressionOption := func(t *Transport) {
		o := &t.options
		o.selected = true
		o.encodings = o.encodings[:0:0]
		for _, enc := range encodings {
			enc = contentCoding(enc)
			switch {
			case enc == "":
				o.errs = append(o.errs, cfgerr.Invalid("compression: WithEncodings: empty encoding"))
			case slices.Contains(o.encodings, enc):
				o.errs = append(o.errs, cfgerr.Invalid("compression: WithEncodings: %q listed twice", enc))
			default:
				o.encodings = append(o.encodings, enc)
			}
		}
	}
	return compressionOption
}

// WithCompressor gives this transport an implementation of an encoding,
// wherever the option appears: one it does not have built in, such as the
// compress/brotli module's, or its own in place of the built-in gzip or
// deflate. Without WithEncodings, the encoding is advertised ahead of gzip
// and deflate; with it, list the encoding there to advertise it. Either way
// the transport decodes responses in it.
func WithCompressor(encoding string, c Compressor) Option {
	compressionOption := func(t *Transport) {
		o := &t.options
		encoding = contentCoding(encoding)
		if encoding == "" || c == nil {
			o.errs = append(o.errs, cfgerr.Invalid("compression: WithCompressor requires an encoding and a non-nil compressor"))
			return
		}
		o.override(encoding, c)
		if !slices.Contains(o.added, encoding) {
			o.added = append(o.added, encoding)
		}
	}
	return compressionOption
}

// WithGzipLevel sets the gzip compression level: gzip.HuffmanOnly (-2),
// gzip.DefaultCompression (-1), or 0 through 9. It is this transport's gzip
// implementation, like WithCompressor for gzip: the last of the two wins.
func WithGzipLevel(level int) Option {
	compressionOption := func(t *Transport) {
		if !validDeflateLevel(level) {
			t.options.errs = append(t.options.errs, cfgerr.Invalid("compression: WithGzipLevel must be within [%d, %d], got %d", gzip.HuffmanOnly, gzip.BestCompression, level))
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
func WithDeflateLevel(level int) Option {
	compressionOption := func(t *Transport) {
		if !validDeflateLevel(level) {
			t.options.errs = append(t.options.errs, cfgerr.Invalid("compression: WithDeflateLevel must be within [%d, %d], got %d", flate.HuffmanOnly, flate.BestCompression, level))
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

// WithPool sets the pool [Transport.Compress] takes
// its buffers from. By default each transport makes its own, of 32 KiB
// buffers; give several transports one pool to share it.
func WithPool(pool *BufferPool) Option {
	compressionOption := func(t *Transport) {
		t.pool = pool
	}
	return compressionOption
}

// WithoutDecoding returns a copy of ctx declaring that the response to a
// request made with it is handed over as it was sent: encoded, with its
// Content-Encoding and Content-Length. The layer still asks for the encodings
// it knows unless the request has an Accept-Encoding of its own. Use it to
// store or forward the encoded bytes.
//
// A cache above the layer neither answers such a request nor stores its
// response: it would hand the encoded body to a caller that expects a decoded
// one. The declaration holds for every request made with ctx or a context
// derived from it, so derive it for the one request.
func WithoutDecoding(ctx context.Context) context.Context {
	declared := semantics.DeclareEncoded(ctx)
	return declared
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := httpbody.CloneRequest(req)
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

	encoded := semantics.DeclaredEncoded(req.Context())
	if encoded || bodiless(clone, resp) {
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
// canonical key, in sorted key order, as semantics.HeaderValuesFold reads them.
func canonicalizeKey(h http.Header, name string) {
	values := semantics.HeaderValuesFold(h, name)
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
func (t *Transport) Compress(data []byte, encoding string) ([]byte, error) {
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
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }

// Encoding constants for compression.
const (
	EncodingBrotli   = "br"
	EncodingGzip     = "gzip"
	EncodingDeflate  = "deflate"
	EncodingZstd     = "zstd"
	EncodingIdentity = "identity"
)
