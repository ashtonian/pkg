//go:build unit

package state

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// A file can grow or shrink between the look at its size and the read.
func TestReadBytesWhateverTheSizeWas(t *testing.T) {
	errDisk := errors.New("disk failure")
	content := bytes.Repeat([]byte("0123456789"), 20_000) // several readChunks
	const maxBytes = 150_000
	for _, length := range []int{0, 1, 100, readChunk, maxBytes - 1, maxBytes, maxBytes + 1, len(content)} {
		for _, size := range []int64{0, 1, int64(length), int64(length) + 1, maxBytes, 1 << 40} {
			data, err := readBytes(t.Context(), bytes.NewReader(content[:length]), "f", size, maxBytes)
			if length > maxBytes {
				if !errors.Is(err, ErrTooLarge) || data != nil {
					t.Fatalf("length %d, size %d: %d bytes, %v, want ErrTooLarge", length, size, len(data), err)
				}
				continue
			}
			if err != nil || !bytes.Equal(data, content[:length]) {
				t.Fatalf("length %d, size %d: %d bytes, %v", length, size, len(data), err)
			}
			failing := io.MultiReader(bytes.NewReader(content[:length]), iotest.ErrReader(errDisk))
			data, err = readBytes(t.Context(), failing, "f", size, maxBytes)
			if !errors.Is(err, errDisk) || data != nil {
				t.Fatalf("length %d, size %d: %d bytes, %v, want the read's error", length, size, len(data), err)
			}
		}
	}
}
