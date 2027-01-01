// Package httpbody holds what the layers share for request and response
// bodies: cloning, draining, bounded reads and release on completion.
package httpbody

import (
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// ReleaseWhenDone arranges for release to run exactly once when the
// caller is finished with resp: when its body reaches EOF or a read error,
// or is closed. A response without a body releases immediately. The
// response of a protocol upgrade (101) keeps the body's writer so the
// connection stays usable.
func ReleaseWhenDone(resp *http.Response, release func()) *http.Response {
	if resp.Body == nil || resp.Body == http.NoBody {
		release()
		return resp
	}
	b := &releasingBody{body: resp.Body, release: release}
	w, ok := resp.Body.(io.Writer)
	if ok {
		resp.Body = &releasingReadWriteBody{releasingBody: b, w: w}
	} else {
		resp.Body = b
	}
	return resp
}

type releasingBody struct {
	body    io.ReadCloser
	once    sync.Once
	release func()
}

func (b *releasingBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil {
		b.once.Do(b.release)
	}
	return n, err
}

func (b *releasingBody) Close() error {
	err := b.body.Close()
	b.once.Do(b.release)
	return err
}

type releasingReadWriteBody struct {
	*releasingBody
	w io.Writer
}

func (b *releasingReadWriteBody) Write(p []byte) (int, error) {
	w, err := b.w.Write(p)
	return w, err
}

// IdleConnectionsCloser is implemented by transports that pool connections.
type IdleConnectionsCloser interface {
	CloseIdleConnections()
}

// CloseIdleConnections forwards to rt when it pools connections.
func CloseIdleConnections(rt http.RoundTripper) {
	c, ok := rt.(IdleConnectionsCloser)
	if ok {
		c.CloseIdleConnections()
	}
}

// Cleanup is what DrainAndClose observed, field for field a CleanupResult.
type Cleanup struct {
	BytesDrained int64
	EOF          bool
	DrainErr     error
	CloseErr     error
}

// DrainAndClose reads at most maxDrainBytes of body, then closes it once.
func DrainAndClose(ctx context.Context, body io.ReadCloser, maxDrainBytes int64) (result Cleanup) {
	if maxDrainBytes < 0 {
		result.DrainErr = cfgerr.Invalid("DrainAndClose: maxDrainBytes must be >= 0")
	} else if cfgerr.IsNil(ctx) {
		result.DrainErr = cfgerr.Invalid("DrainAndClose: context must not be nil")
	}
	if cfgerr.IsNil(body) {
		result.EOF = true
		return result
	}
	defer func() { result.CloseErr = body.Close() }()
	if body == http.NoBody {
		result.EOF = true
		return result
	}
	if result.DrainErr != nil || maxDrainBytes == 0 {
		return result
	}
	buffer := make([]byte, min(maxDrainBytes, 32<<10))
	emptyReads := 0
	for result.BytesDrained < maxDrainBytes {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			result.DrainErr = ctxErr
			return result
		}
		remaining := maxDrainBytes - result.BytesDrained
		n, err := body.Read(buffer[:min(int64(len(buffer)), remaining)])
		result.BytesDrained += int64(n)
		if err == io.EOF {
			result.EOF = true
			return result
		}
		if err != nil {
			result.DrainErr = err
			return result
		}
		if n != 0 {
			emptyReads = 0
			continue
		}
		emptyReads++
		if emptyReads >= 100 {
			result.DrainErr = io.ErrNoProgress
			return result
		}
	}
	return result
}

// Prefixed reads a buffered prefix and then the rest of the original
// body, and closes the original.
type Prefixed struct {
	io.Reader
	io.Closer
}

// A streaming body can fill in its trailers up to EOF.
func CloneRequest(req *http.Request) *http.Request {
	request := req.Clone(req.Context())
	request.Trailer = req.Trailer
	return request
}

// CloseRequestBody closes the request body when a transport rejects a
// request without sending it; the RoundTripper contract makes the transport
// responsible for closing it even on error.
func CloseRequestBody(req *http.Request) {
	if req.Body != nil && req.Body != http.NoBody {
		_ = req.Body.Close() // the request failed before it was sent; nothing to report
	}
}

const MaxDiscardBytes = 8 << 10

// DrainResponse reads what is left of resp's body while ctx lasts, then
// closes it, so its connection can be reused.
func DrainResponse(ctx context.Context, resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	// The response is being discarded: how its cleanup went changes nothing
	// about the retry or hedge decision already taken.
	DrainAndClose(ctx, resp.Body, MaxDiscardBytes)
}

// trustedSize is the most ReadUpTo allocates because of a length the sender
// named. Past it, the buffer only doubles what has arrived.
const trustedSize = 1 << 20

// ReadUpTo reads r to its end when that is at most limit bytes. Otherwise
// complete is false and buf holds what was read — up to limit+1 bytes — for
// the caller to put back in front of the rest. No arithmetic on limit can
// overflow, whatever its value.
//
// size is how long r is said to be, and not positive when that is unknown. It
// only sizes the buffer: a longer or shorter r is read the same.
func ReadUpTo(r io.Reader, size, limit int64) (buf []byte, complete bool, err error) {
	if size > 0 && size < limit {
		buf, err = readSized(r, size)
		if err == io.EOF { //nolint:errorlint // as io.ReadAll: an EOF that an error wraps is a failure
			return buf, true, nil
		}
		if err != nil {
			return buf, false, err
		}
		var rest []byte
		rest, complete, err = ReadUpTo(r, 0, limit-int64(len(buf)))
		buf = append(buf, rest...)
		return buf, complete, err
	}
	buf, err = io.ReadAll(io.LimitReader(r, limit))
	if err != nil || int64(len(buf)) < limit {
		complete = err == nil
		return buf, complete, err
	}
	// ReadFull would discard an error returned with the extra byte.
	extra, err := io.ReadAll(io.LimitReader(r, 1))
	buf = append(buf, extra...)
	complete = len(extra) == 0 && err == nil
	return buf, complete, err
}

// readSized reads r until a read fails, with io.EOF at its end, or until r has
// given the one byte more than size that shows it is longer.
func readSized(r io.Reader, size int64) ([]byte, error) {
	buf := make([]byte, 0, min(size, trustedSize)+1)
	for {
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			return buf, err
		}
		if int64(len(buf)) > size {
			return buf, nil
		}
		if len(buf) == cap(buf) {
			grown := make([]byte, len(buf), min(size, 2*int64(cap(buf)))+1)
			copy(grown, buf)
			buf = grown
		}
	}
}

// ExpectedSize is the length resp gives its body, for [ReadUpTo]. A response
// to HEAD names the length of a body it does not have.
func ExpectedSize(resp *http.Response) int64 {
	if resp.Request != nil && resp.Request.Method == http.MethodHead {
		return 0
	}
	return resp.ContentLength
}

// ErrReader returns err after the buffered prefix of a failed body.
type ErrReader struct{ Err error }

func (e ErrReader) Read([]byte) (int, error) { return 0, e.Err }
