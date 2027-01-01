//go:build unit

package httpbody

import (
	"bytes"
	"errors"
	"io"
	"math"
	"net/http"
	"testing"
	"testing/iotest"
)

// The size a sender names only sizes the buffer: whatever it is, the same
// bytes come back with the same outcome.
func TestReadUpToReadsTheSameWhateverSizeItIsTold(t *testing.T) {
	errBroken := errors.New("connection reset")
	content := bytes.Repeat([]byte("0123456789abcdef"), 200_000) // 3.2 MB, past trustedSize
	tests := []struct {
		name         string
		length       int // of the content r holds
		limit        int64
		broken       bool // r fails after its content instead of ending
		wantLength   int
		wantComplete bool
	}{
		{"empty", 0, 100, false, 0, true},
		{"under the limit", 99, 100, false, 99, true},
		{"at the limit", 100, 100, false, 100, true},
		{"over the limit", 101, 100, false, 101, false},
		{"far over the limit", 5000, 100, false, 101, false},
		{"a limit no body reaches", 5000, math.MaxInt64, false, 5000, true},
		{"larger than trustedSize", len(content), math.MaxInt64, false, len(content), true},
		{"a read fails", 50, 100, true, 50, false},
		{"a read fails past trustedSize", trustedSize + 10, math.MaxInt64, true, trustedSize + 10, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := content[:tt.length]
			length := int64(tt.length)
			for _, size := range []int64{-1, 0, 1, length - 1, length, length + 1, 3 * length, math.MaxInt64} {
				var r io.Reader = bytes.NewReader(body)
				if tt.broken {
					r = io.MultiReader(r, iotest.ErrReader(errBroken))
				}
				got, complete, err := ReadUpTo(r, size, tt.limit)
				if tt.broken != errors.Is(err, errBroken) {
					t.Fatalf("size %d: err = %v", size, err)
				}
				if complete != tt.wantComplete {
					t.Fatalf("size %d: complete = %v, want %v", size, complete, tt.wantComplete)
				}
				if !bytes.Equal(got, content[:tt.wantLength]) {
					t.Fatalf("size %d: read %d bytes, want the first %d", size, len(got), tt.wantLength)
				}
			}
		})
	}
}

// A reader may return its last bytes together with the end or an error.
func TestReadUpToTakesAnErrorReturnedWithData(t *testing.T) {
	for _, size := range []int64{0, 3, 5, 9} {
		got, complete, err := ReadUpTo(iotest.DataErrReader(bytes.NewReader([]byte("hello"))), size, 100)
		if string(got) != "hello" || !complete || err != nil {
			t.Fatalf("size %d: %q, %v, %v", size, got, complete, err)
		}
	}
}

func TestReadUpToDoesNotAllocateALengthOnItsWord(t *testing.T) {
	got, complete, err := ReadUpTo(bytes.NewReader([]byte("short")), math.MaxInt64-1, math.MaxInt64)
	if string(got) != "short" || !complete || err != nil {
		t.Fatalf("%q, %v, %v", got, complete, err)
	}
	if cap(got) > trustedSize+1 {
		t.Fatalf("a 5-byte body that named a huge length got a %d-byte buffer", cap(got))
	}
}

func TestExpectedSizeIgnoresTheLengthOfAHeadResponse(t *testing.T) {
	for _, tt := range []struct {
		name string
		req  *http.Request
		want int64
	}{
		{"GET", &http.Request{Method: http.MethodGet}, 42},
		{"HEAD", &http.Request{Method: http.MethodHead}, 0},
		{"no request", nil, 42},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ExpectedSize(&http.Response{ContentLength: 42, Request: tt.req})
			if got != tt.want {
				t.Fatalf("ExpectedSize = %d, want %d", got, tt.want)
			}
		})
	}
}
