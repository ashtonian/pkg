// Package native encodes and decodes native MessagePack: msgpack tags, binary
// values, timestamp extensions and MessagePack marshal methods, as
// [github.com/vmihailenco/msgpack/v5] reads and writes them. [Unmarshal] bounds
// what it decodes, so the data can come from an untrusted sender.
//
// The package imports nothing from httpx, which its parent's NativeCodec
// wraps it for, so it suits a program that only decodes messages off a
// message bus.
package native

import (
	"bytes"
	"fmt"
	"sync"

	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	"github.com/vmihailenco/msgpack/v5"
)

// maxPooledBuffer is the largest buffer kept for a later document.
const maxPooledBuffer = 64 << 10

// buffers holds what documents are written to before their size is known.
var buffers = sync.Pool{New: newBuffer} //nolint:gochecknoglobals // scratch space; no call sees what another wrote

func newBuffer() any {
	buf := new(bytes.Buffer)
	return buf
}

// Marshal returns the MessagePack encoding of v, as the library's Marshal
// does. It does not detect a value that contains itself: the library recurses
// until the stack overflows, which ends the process.
func Marshal(v any) ([]byte, error) {
	buf := buffers.Get().(*bytes.Buffer)
	enc := msgpack.GetEncoder()
	enc.Reset(buf)
	err := enc.Encode(v)
	msgpack.PutEncoder(enc)
	size := buf.Cap()
	if size > maxPooledBuffer {
		if err != nil {
			return nil, err
		}
		data := buf.Bytes() // the caller's now, since no pool takes it
		return data, nil
	}
	var data []byte
	if err == nil {
		data = bytes.Clone(buf.Bytes())
	}
	buf.Reset()
	buffers.Put(buf)
	return data, err
}

// Unmarshal decodes the first MessagePack value in data into the value v
// points to, and ignores the bytes after it.
//
// It refuses arrays and maps nested deeper than 10,000 levels, and lengths
// beyond the end of data with an error matching [io.ErrUnexpectedEOF]; the
// lengths of nested arrays and maps count together. It returns an error if
// the decoder panics. Every other document decodes as the
// library's Unmarshal decodes it, to the same values and errors. After an
// error v can be partly filled.
//
// The bounds do not cover a type's own decode method that recurses by itself
// or calls the library's Unmarshal, or a map type whose values are that same
// type. The caller limits the size of data.
func Unmarshal(data []byte, v any) (err error) {
	// The library panics on a nil for a time.Time field, which any sender can
	// write.
	defer func() {
		p := recover() // nil for runtime.Goexit, which carries on
		if p != nil {
			err = fmt.Errorf("msgpack: the decoder panicked decoding into %T: %v", v, p)
		}
	}()
	r := limit.NewReader(data)
	dec := msgpack.GetDecoder()
	dec.Reset(r)
	err = dec.Decode(v)
	// Skipped after a panic, which can leave the decoder in any state.
	msgpack.PutDecoder(dec)
	return err
}
