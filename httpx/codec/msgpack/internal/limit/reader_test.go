//go:build unit

package limit

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// The largest claims go no further than the reader: a decoder that believed
// them would exhaust the machine running the test.
func TestReaderRefusesLargestLengths(t *testing.T) {
	for _, code := range []byte{0xdb, 0xc6, 0xc9, 0xdd, 0xdf} {
		data := []byte{code, 0xff, 0xff, 0xff, 0xff, 5}
		reader := NewReader(data)
		_, err := reader.ReadByte()
		refused := strings.Contains(fmt.Sprint(err), " of length 4294967295 at byte 0: ")
		if !refused || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("code %x: error %v", code, err)
		}
		_, again := reader.ReadByte()
		if !errors.Is(again, err) {
			t.Errorf("code %x: reading on gives %v", code, again)
		}
	}
}
