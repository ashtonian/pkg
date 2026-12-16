package msgpack

import (
	"bytes"
	"fmt"
	"io"

	"github.com/vmihailenco/msgpack/v5"
)

// nativeReader feeds a document to the native decoder, which recurses on
// nesting and allocates what a header claims, and checks each value's header
// before handing it over.
//
// It follows the decoder instead of scanning ahead because only the decoder
// knows what an extension holds: for a map target it skips the extension's
// header and reads the payload as a map, and otherwise the payload is opaque.
type nativeReader struct {
	bytes.Reader
	data []byte
	next int   // where the next value starts
	body int   // where the last extension's payload starts, or -1
	open []int // values still due in each open array and map
	due  int   // their sum, each at least one byte
	err  error
}

// decodeNative returns a panic as an error: the library panics on a nil for a
// time.Time field, which any sender can write.
func decodeNative(data []byte, v any) (err error) {
	defer func() {
		p := recover() // nil for runtime.Goexit, which carries on
		if p != nil {
			err = fmt.Errorf("msgpack: the decoder panicked decoding into %T: %v", v, p)
		}
	}()
	r := &nativeReader{data: data, body: -1}
	r.Reset(data)
	dec := msgpack.GetDecoder()
	dec.Reset(r)
	err = dec.Decode(v)
	// Skipped after a panic, which can leave the decoder in any state.
	msgpack.PutDecoder(dec)
	return err
}

// ReadByte is how the decoder takes a value's first byte. It takes lengths,
// numbers and opaque payloads with Read, or with ReadByte before next.
func (r *nativeReader) ReadByte() (byte, error) {
	pos := len(r.data) - r.Len()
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
	b, err := r.Reader.ReadByte()
	return b, err
}

func (r *nativeReader) startValue(pos int) error {
	for len(r.open) > 0 && r.open[len(r.open)-1] == 0 {
		r.open = r.open[:len(r.open)-1]
	}
	if len(r.open) > 0 {
		r.open[len(r.open)-1]--
		r.due--
	}
	kind, header, length := nativeHead(r.data[pos:])
	payload := pos + header
	left := int64(max(0, len(r.data)-payload))
	needed := length
	container := kind == "array" || kind == "map"
	if container {
		if len(r.open) >= maxJSONDepth {
			err := fmt.Errorf("msgpack: %s at byte %d: nesting exceeds %d", kind, pos, maxJSONDepth)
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

// nativeHead returns the kind, header size and claimed length of the value
// data starts with. Kind is empty when there is no length to check, which
// includes a header cut short: the decoder reports that.
func nativeHead(data []byte) (kind string, header int, length int64) {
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
