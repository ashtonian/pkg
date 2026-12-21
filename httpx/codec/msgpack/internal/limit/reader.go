package limit

import (
	"bytes"
	"fmt"
	"io"
)

// Reader feeds a document to a decoder of github.com/vmihailenco/msgpack/v5,
// which recurses on nesting and allocates what a header claims, and checks
// each value's header before handing it over. It refuses arrays and maps
// nested deeper than [MaxDepth], and any length longer than the rest of the
// document. The lengths of all open arrays and maps count together, each
// value as at least one byte, so containers that each claim only what is left
// cannot add up to more than the document holds.
//
// It follows the decoder instead of scanning ahead because only the decoder
// knows what an extension holds: for a map target it skips the extension's
// header and reads the payload as a map, and otherwise the payload is opaque.
//
// Reader implements io.Reader and io.ByteScanner, so the decoder reads it
// directly rather than through a buffer that would read ahead of it.
type Reader struct {
	src  bytes.Reader
	data []byte
	next int   // where the next value starts
	body int   // where the last extension's payload starts, or -1
	open []int // values still due in each open array and map
	due  int   // their sum, each at least one byte
	err  error
}

// NewReader returns a Reader positioned at the start of data.
func NewReader(data []byte) *Reader {
	r := &Reader{data: data, body: -1}
	r.src.Reset(data)
	return r
}

// Len returns how many bytes of the document are unread.
func (r *Reader) Len() int {
	n := r.src.Len()
	return n
}

// Read is how the decoder takes lengths, numbers and opaque payloads.
func (r *Reader) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	return n, err
}

// UnreadByte steps back over the byte ReadByte returned, as the decoder does
// to peek at a value's first byte.
func (r *Reader) UnreadByte() error {
	err := r.src.UnreadByte()
	return err
}

// ReadByte is how the decoder takes a value's first byte. It takes lengths,
// numbers and opaque payloads with Read, or with ReadByte before next. Once a
// header is refused, every later call returns the same error.
func (r *Reader) ReadByte() (byte, error) {
	pos := len(r.data) - r.src.Len()
	// The decoder is reading an extension's payload as a value, which stands
	// in the extension's place.
	if pos == r.body {
		r.body = -1
		r.next = pos
		if len(r.open) > 0 {
			r.open[len(r.open)-1]++
			r.due++
		}
	}
	if pos >= r.next && pos < len(r.data) && r.err == nil {
		r.err = r.startValue(pos)
	}
	if r.err != nil {
		return 0, r.err
	}
	b, err := r.src.ReadByte()
	return b, err
}

func (r *Reader) startValue(pos int) error {
	for len(r.open) > 0 && r.open[len(r.open)-1] == 0 {
		r.open = r.open[:len(r.open)-1]
	}
	if len(r.open) > 0 {
		r.open[len(r.open)-1]--
		r.due--
	}
	kind, header, length := valueHead(r.data[pos:])
	payload := pos + header
	left := int64(max(0, len(r.data)-payload))
	needed := length
	container := kind == "array" || kind == "map"
	if container {
		if len(r.open) >= MaxDepth {
			err := fmt.Errorf("msgpack: %s at byte %d: nesting exceeds %d", kind, pos, MaxDepth)
			return err
		}
		if kind == "map" {
			needed *= 2
		}
		needed += int64(r.due)
	}
	if needed > left {
		err := fmt.Errorf("msgpack: %s of length %d at byte %d: at least %d more bytes are due and %d remain: %w",
			kind, length, pos, needed, left, io.ErrUnexpectedEOF)
		return err
	}
	if container {
		r.open = append(r.open, int(needed)-r.due)
		r.due = int(needed)
		r.next = payload
		return nil
	}
	r.next = payload + int(length)
	// An interned string is extension -128. The decoder takes its one-byte
	// index with ReadByte, though the index is not a value.
	interned := length == 1 && r.data[payload-1] == 0x80
	if kind == "extension" && length > 0 && !interned {
		r.body = payload
	}
	return nil
}

// valueHead returns the kind, header size and claimed length of the value
// data starts with. Kind is empty when there is no length to check, which
// includes a header cut short: the decoder reports that.
func valueHead(data []byte) (kind string, header int, length int64) {
	c := data[0]
	header = 1
	width := 0 // of the length after the code
	switch {
	case c <= 0x7f || c >= 0xe0 || (c >= 0xc0 && c <= 0xc3): // small integer, nil, bool
	case c <= 0x8f:
		kind, length = "map", int64(c&0x0f)
	case c <= 0x9f:
		kind, length = "array", int64(c&0x0f)
	case c <= 0xbf:
		kind, length = "string", int64(c&0x1f)
	case c <= 0xc6:
		kind, width = "binary", 1<<(c-0xc4)
	case c <= 0xc9:
		kind, width = "extension", 1<<(c-0xc7)
	case c <= 0xcb: // float32, float64
		header += 4 << (c - 0xca)
	case c <= 0xd3: // uint8 to uint64, int8 to int64
		header += 1 << (c & 3)
	case c <= 0xd8:
		kind, length = "extension", 1<<(c-0xd4)
	case c <= 0xdb:
		kind, width = "string", 1<<(c-0xd9)
	case c <= 0xdd:
		kind, width = "array", 2<<(c-0xdc)
	default:
		kind, width = "map", 2<<(c-0xde)
	}
	header += width
	if kind == "extension" {
		header++ // its type
	}
	if header > len(data) {
		return "", header, 0
	}
	for _, b := range data[1 : 1+width] {
		length = length<<8 | int64(b)
	}
	return kind, header, length
}
