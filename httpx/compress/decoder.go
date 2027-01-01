package compress

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"sync"
)

// decoder is what decoding one response needs: the window, the tables and the
// input buffer, over 40 kB together. A pool lends it to one response at a time.
type decoder interface {
	io.Reader
	// open starts on the encoded stream src, whatever the last one left behind.
	open(src io.Reader) error
	// forget drops the stream, so that an idle decoder holds no response.
	forget()
}

// openPooled returns a reader of src through a decoder that pool lends it.
func openPooled(pool *sync.Pool, src io.Reader) (io.Reader, error) {
	borrowed := pool.Get().(decoder)
	err := borrowed.open(src)
	if err != nil {
		borrowed.forget()
		pool.Put(borrowed)
		return nil, err
	}
	reader := &pooledReader{pool: pool, decoder: borrowed}
	return reader, nil
}

// pooledReader reads one response. Close returns the decoder, after which a
// Read fails here instead of reaching the response that borrows it next. Its
// caller serializes Read and Close.
type pooledReader struct {
	pool    *sync.Pool
	decoder decoder // nil once closed
	err     error   // what the last Read returned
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
	r.decoder.forget()
	r.pool.Put(r.decoder)
	r.decoder = nil
	return nil
}

type gzipDecoder struct {
	input *bufio.Reader
	gzip  gzip.Reader
}

func newGzipDecoder() any {
	d := &gzipDecoder{input: bufio.NewReader(nil)}
	return d
}

func (d *gzipDecoder) open(src io.Reader) error {
	d.input.Reset(src)
	err := d.gzip.Reset(d.input)
	return err
}

func (d *gzipDecoder) Read(p []byte) (int, error) {
	n, err := d.gzip.Read(p)
	return n, err
}

func (d *gzipDecoder) forget() { d.input.Reset(nil) }

// deflateDecoder reads the zlib format. A body without a zlib header is read as
// raw DEFLATE, which some servers send for "deflate"; browsers and curl
// accept both.
type deflateDecoder struct {
	input  *bufio.Reader
	zlib   io.Reader // for zlib streams; nil before the first
	raw    io.Reader // for raw ones; nil before the first
	stream io.Reader // the one the open stream is read by
}

func newDeflateDecoder() any {
	d := &deflateDecoder{input: bufio.NewReader(nil)}
	return d
}

func (d *deflateDecoder) open(src io.Reader) error {
	d.input.Reset(src)
	header, err := d.input.Peek(2)
	if err == nil && isZlibHeader(header) {
		err = d.openZlib()
		d.stream = d.zlib
		return err
	}
	err = d.openRaw() // what Peek failed with comes back from the first Read
	d.stream = d.raw
	return err
}

func (d *deflateDecoder) openZlib() error {
	if d.zlib != nil {
		err := d.zlib.(zlib.Resetter).Reset(d.input, nil)
		return err
	}
	reader, err := zlib.NewReader(d.input)
	if err != nil {
		return err
	}
	d.zlib = reader
	return nil
}

func (d *deflateDecoder) openRaw() error {
	if d.raw != nil {
		err := d.raw.(flate.Resetter).Reset(d.input, nil)
		return err
	}
	d.raw = flate.NewReader(d.input)
	return nil
}

func (d *deflateDecoder) Read(p []byte) (int, error) {
	n, err := d.stream.Read(p)
	return n, err
}

func (d *deflateDecoder) forget() { d.input.Reset(nil) }

// isZlibHeader reports whether h starts a zlib stream: compression method 8
// and a header checksum that is a multiple of 31 (RFC 1950 §2.2).
func isZlibHeader(h []byte) bool {
	ok := h[0]&0x0f == 8 && (uint16(h[0])<<8|uint16(h[1]))%31 == 0
	return ok
}
