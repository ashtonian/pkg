//go:build unit

package compress

import (
	"errors"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

func TestBufferPoolRejectsANegativeSize(t *testing.T) {
	_, err := NewBufferPool(-1)
	if !errors.Is(err, cfgerr.ErrInvalid) {
		t.Errorf("NewBufferPool(-1) = %v, want an invalid configuration", err)
	}
}

func TestBufferPool(t *testing.T) {
	pool := httpxtest.Must(NewBufferPool(1024))

	// Get a buffer
	buf := pool.Get()
	if buf == nil {
		t.Fatal("expected non-nil buffer")
	}

	// Buffer should be empty
	bufLen := buf.Len()
	if bufLen != 0 {
		t.Errorf("expected empty buffer, got length %d", buf.Len())
	}

	// Write to buffer
	buf.WriteString("test data")
	bufLen = buf.Len()
	if bufLen != 9 {
		t.Errorf("expected length 9, got %d", buf.Len())
	}

	// Put buffer back
	pool.Put(buf)

	// Get another buffer - should be reset
	buf2 := pool.Get()
	buf2Len := buf2.Len()
	if buf2Len != 0 {
		t.Errorf("expected reset buffer, got length %d", buf2.Len())
	}
}

func TestBufferPool_LargeBuffer(t *testing.T) {
	pool := httpxtest.Must(NewBufferPool(1024))

	// Get a buffer and grow it significantly
	buf := pool.Get()
	data := make([]byte, 10*1024) // 10KB
	buf.Write(data)

	// Put should discard oversized buffers
	pool.Put(buf)

	// Next buffer should be new (default size)
	buf2 := pool.Get()
	buf2Cap := buf2.Cap()
	size := pool.Size()
	if buf2Cap > size*4 {
		t.Error("expected new buffer with default capacity")
	}
}

func TestBufferPool_NilPut(t *testing.T) {
	pool := httpxtest.Must(NewBufferPool(1024))

	// Should not panic
	pool.Put(nil)
}

func TestBufferPool_Size(t *testing.T) {
	pool := httpxtest.Must(NewBufferPool(2048))
	size := pool.Size()
	if size != 2048 {
		t.Errorf("expected size 2048, got %d", pool.Size())
	}
}
