package cursor

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// maxEnvelopeDepth bounds container nesting in a decoded cursor. Envelopes
// nest a handful of levels; anything deeper is malformed.
const maxEnvelopeDepth = 32

// boundsWalker walks MessagePack values and verifies, before any decoder sees
// them, that every declared length fits in the bytes that remain: an array of
// n elements needs at least n bytes, a map of n entries 2n, a string, binary
// or extension payload its full length. msgpack allocates a container from its
// declared length before reading the elements, so a few header bytes could
// otherwise request millions of elements; after this check every allocation
// is bounded by the input size.
//
// It also refuses a map that names a key twice, at any depth. msgpack decodes
// a repeated member into the value the first occurrence left behind, and when
// that value is a non-nil interface the decoder panics.
type boundsWalker struct {
	data []byte
	pos  int
}

var (
	errTruncated = errors.New("declared length exceeds the remaining input")
	errNotMap    = errors.New("not a map")
)

func (w *boundsWalker) remaining() int {
	remaining := len(w.data) - w.pos
	return remaining
}

// end checks that the values walked fill the input.
func (w *boundsWalker) end() error {
	if w.pos != len(w.data) {
		err := fmt.Errorf("%d trailing bytes after the value", len(w.data)-w.pos)
		return err
	}
	return nil
}

// mapHeader reads the header of a map at depth and checks that its n
// entries can fit, leaving the walker on the first key. Any other value is
// errNotMap.
func (w *boundsWalker) mapHeader(depth int) (uint64, error) {
	remaining := w.remaining()
	if remaining == 0 {
		return 0, errTruncated
	}
	c := w.data[w.pos]
	if !isMap(c) {
		return 0, errNotMap
	}
	w.pos++
	var n uint64
	var err error
	switch c {
	case 0xde: // map16
		n, err = w.uint(2)
	case 0xdf: // map32
		n, err = w.uint(4)
	default: // fixmap
		n = uint64(c & 0x0f)
	}
	if err != nil {
		return 0, err
	}
	err = w.fits(n, 2, depth)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// skip consumes n bytes, failing if fewer remain.
func (w *boundsWalker) skip(n uint64) error {
	remaining := w.remaining()
	if n > uint64(remaining) {
		return errTruncated
	}
	w.pos += int(n)
	return nil
}

// uint reads a big-endian unsigned length of size bytes.
func (w *boundsWalker) uint(size int) (uint64, error) {
	remaining := w.remaining()
	if remaining < size {
		return 0, errTruncated
	}
	b := w.data[w.pos : w.pos+size]
	w.pos += size
	switch size {
	case 1:
		n := uint64(b[0])
		return n, nil
	case 2:
		n := uint64(binary.BigEndian.Uint16(b))
		return n, nil
	default:
		n := uint64(binary.BigEndian.Uint32(b))
		return n, nil
	}
}

// array checks that n elements, each at least one byte, can fit, then walks
// them.
func (w *boundsWalker) array(n uint64, depth int) error {
	err := w.fits(n, 1, depth)
	if err != nil {
		return err
	}
	for range n {
		err = w.value(depth + 1)
		if err != nil {
			return err
		}
	}
	return nil
}

// mapEntries walks the n entries of a map whose header mapHeader read,
// refusing a key an earlier entry of the same map named.
func (w *boundsWalker) mapEntries(n uint64, depth int) error {
	seen := make(map[string]struct{}, n)
	for range n {
		start := w.pos
		err := w.value(depth + 1)
		if err != nil {
			return err
		}
		key := keyIdentity(w.data[start:w.pos])
		_, dup := seen[key]
		if dup {
			err = fmt.Errorf("a map names the key %q twice", key[1:])
			return err
		}
		seen[key] = struct{}{}
		err = w.value(depth + 1)
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *boundsWalker) fits(n uint64, minBytes uint64, depth int) error {
	if depth >= maxEnvelopeDepth {
		err := fmt.Errorf("nesting exceeds %d levels", maxEnvelopeDepth)
		return err
	}
	remaining := w.remaining()
	if n > uint64(remaining)/minBytes {
		return errTruncated
	}
	return nil
}

// memberName returns the struct member name an encoded map key selects. The
// decoder reads a member's name from any string or binary encoding, and nil
// as the empty name, so fixstr "v", str8 "v" and bin8 "v" all select v. ok is
// false for a key of any other type.
func memberName(enc []byte) (name []byte, ok bool) {
	c := enc[0]
	switch {
	case c == 0xc0:
		return nil, true
	case c >= 0xa0 && c <= 0xbf:
		name = enc[1:]
		return name, true
	}
	switch c {
	case 0xc4, 0xd9:
		name = enc[2:]
		return name, true
	case 0xc5, 0xda:
		name = enc[3:]
		return name, true
	case 0xc6, 0xdb:
		name = enc[5:]
		return name, true
	}
	return nil, false
}

// keyIdentity names what an encoded map key selects: a member name compares
// by content (memberName), any other key by its encoded bytes.
func keyIdentity(enc []byte) string {
	name, ok := memberName(enc)
	if ok {
		identity := "t" + string(name)
		return identity
	}
	identity := "r" + string(enc)
	return identity
}

// isMap reports whether c opens a MessagePack map.
func isMap(c byte) bool {
	ok := (c >= 0x80 && c <= 0x8f) || c == 0xde || c == 0xdf
	return ok
}

func (w *boundsWalker) value(depth int) error {
	remaining := w.remaining()
	if remaining == 0 {
		return errTruncated
	}
	c := w.data[w.pos]
	if isMap(c) {
		n, err := w.mapHeader(depth)
		if err != nil {
			return err
		}
		err = w.mapEntries(n, depth)
		return err
	}
	w.pos++
	switch {
	case c <= 0x7f, c >= 0xe0: // positive / negative fixint
		return nil
	case c >= 0x90 && c <= 0x9f: // fixarray
		err := w.array(uint64(c&0x0f), depth)
		return err
	case c >= 0xa0 && c <= 0xbf: // fixstr
		err := w.skip(uint64(c & 0x1f))
		return err
	}
	switch c {
	case 0xc0, 0xc2, 0xc3: // nil, false, true
		return nil
	case 0xc4, 0xd9: // bin8, str8
		err := w.sized(1, 0)
		return err
	case 0xc5, 0xda: // bin16, str16
		err := w.sized(2, 0)
		return err
	case 0xc6, 0xdb: // bin32, str32
		err := w.sized(4, 0)
		return err
	case 0xc7: // ext8: length, type, payload
		err := w.sized(1, 1)
		return err
	case 0xc8: // ext16
		err := w.sized(2, 1)
		return err
	case 0xc9: // ext32
		err := w.sized(4, 1)
		return err
	case 0xca: // float32
		err := w.skip(4)
		return err
	case 0xcb: // float64
		err := w.skip(8)
		return err
	case 0xcc, 0xd0: // uint8, int8
		err := w.skip(1)
		return err
	case 0xcd, 0xd1: // uint16, int16
		err := w.skip(2)
		return err
	case 0xce, 0xd2: // uint32, int32
		err := w.skip(4)
		return err
	case 0xcf, 0xd3: // uint64, int64
		err := w.skip(8)
		return err
	case 0xd4: // fixext1: type + 1
		err := w.skip(2)
		return err
	case 0xd5: // fixext2
		err := w.skip(3)
		return err
	case 0xd6: // fixext4
		err := w.skip(5)
		return err
	case 0xd7: // fixext8
		err := w.skip(9)
		return err
	case 0xd8: // fixext16
		err := w.skip(17)
		return err
	case 0xdc: // array16
		n, err := w.uint(2)
		if err != nil {
			return err
		}
		err = w.array(n, depth)
		return err
	case 0xdd: // array32
		n, err := w.uint(4)
		if err != nil {
			return err
		}
		err = w.array(n, depth)
		return err
	}
	err := fmt.Errorf("invalid MessagePack type byte 0x%02x", c)
	return err
}

// sized reads a lenSize-byte payload length, skips extra header bytes (an
// extension's type), then the payload.
func (w *boundsWalker) sized(lenSize int, extra uint64) error {
	n, err := w.uint(lenSize)
	if err != nil {
		return err
	}
	err = w.skip(extra)
	if err != nil {
		return err
	}
	err = w.skip(n)
	return err
}
