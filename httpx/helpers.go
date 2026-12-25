package httpx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// replayBody gives every attempt of a request its body. With GetBody each
// attempt after the first gets a fresh copy from it. Without, the first
// attempt sends the body through a recorder capped at a byte limit, and a
// later attempt replays the recording — possible only once the first attempt
// has read the body to its end within the limit. Nothing is read ahead of the
// transport, so a stalled stream is cancelled by whatever cancels the
// attempt, and no goroutine is started.
type replayBody struct {
	getBody func() (io.ReadCloser, error)
	rec     *recordingBody // the recorder, without GetBody
	none    bool           // the request has no body
}

// newReplayBody prepares first — a clone the caller owns, whose Body may be
// replaced — for further attempts.
func newReplayBody(first *http.Request, limit int64) *replayBody {
	switch {
	case first.Body == nil || first.Body == http.NoBody:
		body := &replayBody{none: true}
		return body
	case first.GetBody != nil:
		body := &replayBody{getBody: first.GetBody}
		return body
	}
	rec := &recordingBody{body: first.Body, limit: limit, length: first.ContentLength}
	first.Body = rec
	body := &replayBody{rec: rec}
	return body
}

// ready reports whether another attempt can carry the same body.
func (b *replayBody) ready() bool {
	ready := b.none || b.getBody != nil || b.rec.complete()
	return ready
}

// next clones req for another attempt with a fresh body. Call it only after
// ready reported true.
func (b *replayBody) next(req *http.Request) (*http.Request, error) {
	next := req.Clone(req.Context())
	switch {
	case b.none:
	case b.getBody != nil:
		body, err := b.getBody()
		if err != nil {
			err = fmt.Errorf("replay request body: %w", err)
			return nil, err
		}
		next.Body = body
	default:
		next.Body = io.NopCloser(bytes.NewReader(b.rec.recorded()))
	}
	return next, nil
}

// recordingBody passes a request body through to the transport and keeps a
// copy of what it read, up to limit bytes. The transport may read it from
// another goroutine, even after RoundTrip returns.
type recordingBody struct {
	body   io.ReadCloser
	limit  int64
	length int64

	mu        sync.Mutex
	buf       []byte
	discarded bool
	done      bool // read to its end within limit
}

func (r *recordingBody) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done || r.discarded {
		return n, err
	}
	// Only exact io.EOF proves the recording is complete.
	size := int64(len(r.buf)) + int64(n)
	readFailed := err != nil && err != io.EOF
	lengthMismatch := r.length > 0 && (size > r.length || err == io.EOF && size != r.length)
	if readFailed || lengthMismatch || size > r.limit {
		r.discarded = true
		r.buf = nil
		return n, err
	}
	r.buf = append(r.buf, p[:n]...)
	r.done = err == io.EOF
	return n, err
}

func (r *recordingBody) Close() error {
	err := r.body.Close()
	return err
}

func (r *recordingBody) complete() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}

// recorded returns the whole body; it does not change once complete.
func (r *recordingBody) recorded() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf
}

// prefixedBody reads a buffered prefix and then the rest of the original
// body, and closes the original.
type prefixedBody struct {
	io.Reader
	io.Closer
}

func canReplayImmediately(req *http.Request) bool {
	reopenable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	replayable := len(req.Trailer) == 0 && reopenable
	return replayable
}

// A streaming body can fill in its trailers up to EOF.
func cloneRequest(req *http.Request) *http.Request {
	request := req.Clone(req.Context())
	request.Trailer = req.Trailer
	return request
}

// closeRequestBody closes the request body when a transport rejects a
// request without sending it; the RoundTripper contract makes the transport
// responsible for closing it even on error.
func closeRequestBody(req *http.Request) {
	if req.Body != nil && req.Body != http.NoBody {
		_ = req.Body.Close() // the request failed before it was sent; nothing to report
	}
}

const maxDiscardBytes = 8 << 10

// methodQuery is the QUERY method's name.
const methodQuery = "QUERY"

// idempotencyKeyHeader is the request header that names a write's
// idempotency key.
const idempotencyKeyHeader = "Idempotency-Key"

// drainAndClose reads remaining body and closes it for connection reuse.
func drainAndClose(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		// Synthetic transport responses may have no originating request.
		ctx := context.Background()
		if resp.Request != nil {
			ctx = resp.Request.Context()
		}
		// This discarded response cannot replace the retry/cache/hedge decision.
		drainBody(ctx, resp.Body, maxDiscardBytes)
	}
}

// isSafeMethod reports whether method only reads (RFC 9110 section 9.2.1),
// QUERY included.
func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, methodQuery:
		return true
	}
	return false
}

// readUpTo reads r to its end when that is at most limit bytes. Otherwise
// complete is false and buf holds what was read — up to limit+1 bytes — for
// the caller to put back in front of the rest. No arithmetic on limit can
// overflow, whatever its value.
func readUpTo(r io.Reader, limit int64) (buf []byte, complete bool, err error) {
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

// errReader returns err after the buffered prefix of a failed body.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// headerValuesFold includes non-canonical keys written directly into a
// Header map. They reach the wire too, so identity and cache restrictions
// must not silently omit them. Sorting makes duplicate spellings stable.
func headerValuesFold(h http.Header, name string) []string {
	var keys []string
	for key := range h {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var values []string
	for _, key := range keys {
		values = append(values, h[key]...)
	}
	return values
}
