// Package native encodes and decodes native MessagePack: msgpack tags, binary
// values, timestamp extensions and MessagePack marshal methods, as
// [github.com/vmihailenco/msgpack/v5] reads and writes them. [Unmarshal] bounds
// what it decodes, so the data can come from an untrusted sender.
//
// The package imports nothing from httpx and registers no codec. Importing its
// parent, whose NativeCodec wraps it, adds MessagePack to the Accept header of
// httpx's typed requests; importing this package changes no request, so it
// suits a program that only decodes messages off a message bus.
package native

import (
	"fmt"

	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	"github.com/vmihailenco/msgpack/v5"
)

// Marshal returns the MessagePack encoding of v, as the library's Marshal
// does. It does not detect a value that contains itself: the library recurses
// until the stack overflows, which ends the process.
func Marshal(v any) ([]byte, error) {
	data, err := msgpack.Marshal(v)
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
