package httpxtest

import (
	"context"
	"io"
	"strings"
	"sync"
)

// CtxBody fails reads once its request context is cancelled, like a real
// response body whose connection was torn down.
type CtxBody struct {
	ctx    context.Context
	r      io.Reader
	Closed chan struct{}
	once   sync.Once
}

func NewCtxBody(ctx context.Context, s string) *CtxBody {
	body := &CtxBody{ctx: ctx, r: strings.NewReader(s), Closed: make(chan struct{})}
	return body
}

func (b *CtxBody) Read(p []byte) (int, error) {
	err := b.ctx.Err()
	if err != nil {
		return 0, err
	}
	r, err := b.r.Read(p)
	return r, err
}

func (b *CtxBody) Close() error {
	b.once.Do(func() { close(b.Closed) })
	return nil
}

// OpaqueBody hides the reader type so http.NewRequest cannot set GetBody.
func OpaqueBody(s string) io.ReadCloser {
	body := io.NopCloser(strings.NewReader(s))
	return body
}

// TrackedBody records whether it was closed.
type TrackedBody struct {
	io.Reader
	mu     sync.Mutex
	closed bool
}

func (b *TrackedBody) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

func (b *TrackedBody) WasClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}
