package compress

import (
	"bytes"
	"sync"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
)

// BufferPool is a sync.Pool-based buffer pool for reducing allocations.
type BufferPool struct {
	pool sync.Pool
	size int
}

// NewBufferPool creates a buffer pool whose buffers start with size bytes of
// capacity; size must be >= 0.
func NewBufferPool(size int) (*BufferPool, error) {
	if size < 0 {
		err := cfgerr.Invalid("buffer pool: size must be >= 0, got %d", size)
		return nil, err
	}
	bufferPool := newBufferPool(size)
	return bufferPool, nil
}

func newBufferPool(size int) *BufferPool {
	bufferPool := &BufferPool{
		size: size,
		pool: sync.Pool{
			New: func() any {
				buffer := bytes.NewBuffer(make([]byte, 0, size))
				return buffer
			},
		},
	}
	return bufferPool
}

// Get retrieves a buffer from the pool.
// The buffer is reset and ready for use.
func (p *BufferPool) Get() *bytes.Buffer {
	buf := p.pool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

// Put returns a buffer to the pool.
// Buffers that have grown significantly larger than the initial size
// are discarded to avoid holding excessive memory.
func (p *BufferPool) Put(b *bytes.Buffer) {
	if b == nil {
		return
	}
	// Discard buffers that have grown too large (4x initial size)
	bCap := b.Cap()
	if bCap > p.size*4 {
		return
	}
	p.pool.Put(b)
}

// Size returns the initial buffer size for this pool.
func (p *BufferPool) Size() int {
	return p.size
}
