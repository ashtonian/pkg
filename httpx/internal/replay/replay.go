// Package replay gives each attempt of a request a fresh copy of its body,
// and carries a caller's declaration that the request is safe to send again.
package replay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// Body gives every attempt of a request its body. With GetBody each
// attempt after the first gets a fresh copy from it. Without, the first
// attempt sends the body through a recorder capped at a byte limit, and a
// later attempt replays the recording — possible only once the first attempt
// has read the body to its end within the limit. Nothing is read ahead of the
// transport, so a stalled stream is cancelled by whatever cancels the
// attempt, and no goroutine is started.
type Body struct {
	getBody func() (io.ReadCloser, error)
	rec     *recordingBody // the recorder, without GetBody
	none    bool           // the request has no body
}

// NewBody prepares first — a clone the caller owns, whose Body may be
// replaced — for further attempts.
func NewBody(first *http.Request, limit int64) *Body {
	switch {
	case first.Body == nil || first.Body == http.NoBody:
		body := &Body{none: true}
		return body
	case first.GetBody != nil:
		body := &Body{getBody: first.GetBody}
		return body
	}
	rec := &recordingBody{body: first.Body, limit: limit, length: first.ContentLength}
	first.Body = rec
	body := &Body{rec: rec}
	return body
}

// Ready reports whether another attempt can carry the same body.
func (b *Body) Ready() bool {
	ready := b.none || b.getBody != nil || b.rec.complete()
	return ready
}

// Next clones req under ctx for another attempt with a fresh body. Call it
// only after Ready reported true.
func (b *Body) Next(ctx context.Context, req *http.Request) (*http.Request, error) {
	next := req.Clone(ctx)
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

func CanReplayImmediately(req *http.Request) bool {
	reopenable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	replayable := len(req.Trailer) == 0 && reopenable
	return replayable
}

// replaySafeKey is the context key of retry.WithReplaySafe's declaration.
type replaySafeKey struct{}

// DeclareSafe is ctx with retry.WithReplaySafe's declaration.
func DeclareSafe(ctx context.Context) context.Context {
	declared := context.WithValue(ctx, replaySafeKey{}, true)
	return declared
}

// DeclaredSafe reports whether ctx carries retry.WithReplaySafe's
// declaration.
func DeclaredSafe(ctx context.Context) bool {
	declared, _ := ctx.Value(replaySafeKey{}).(bool)
	return declared
}

// WithoutSafe is ctx without retry.WithReplaySafe's declaration, for a
// request that work on behalf of another starts.
func WithoutSafe(ctx context.Context) context.Context {
	undeclared := context.WithValue(ctx, replaySafeKey{}, false)
	return undeclared
}
