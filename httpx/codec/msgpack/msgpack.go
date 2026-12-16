// Package msgpack provides MessagePack codec support for httpx.
//
// Import this package to register the msgpack codec:
//
//	import _ "github.com/ashtonian/pkg/httpx/codec/msgpack"
//
// Once imported, httpx's typed request helpers can decode MessagePack
// responses by Content-Type. Ordinary http.Client.Do still returns bytes.
// To encode request bodies as msgpack, use [httpx.EncodeRequest]:
//
//	httpx.EncodeRequest(req, msgpack.Codec, myValue)
//	result, resp, err := httpx.Do[MyType](client, req)
//
// [Codec] and the codecs [New] returns carry the document encoding/json
// describes for a value, written and read directly: no JSON text is made
// except for a type that has its own JSON methods. [NativeCodec] follows
// msgpack tags and methods instead.
package msgpack

import (
	"github.com/ashtonian/pkg/httpx"
	"github.com/vmihailenco/msgpack/v5"
)

func init() {
	httpx.RegisterCodec(Codec)
}

// Codec encodes the JSON data model as MessagePack, with IDs, times and
// bytes as the text JSON has for them. JSON field selection, tags and
// marshal methods apply in both directions. It is New() without options.
// Use [NativeCodec] for native MessagePack.
var Codec = New() //nolint:gochecknoglobals // the codec callers name, never reassigned here

// NativeCodec uses msgpack tags, binary values, timestamp extensions and
// MessagePack marshal methods. It does not honor json:"-". It is not
// registered automatically; use it only with a matching native peer.
var NativeCodec httpx.Codec = nativeCodec{}

// Option configures a codec made with [New].
type Option func(*jsonCodec)

// WithBinaryTypes writes UUIDs as their 16 bytes, time.Time as MessagePack's
// timestamp extension and byte slices as binary data, instead of the text
// JSON has for them. The timestamp holds the instant without its zone.
//
// It changes only what is written. Every codec made with New reads both
// forms, because the type being filled says what the bytes are.
func WithBinaryTypes() Option {
	option := func(c *jsonCodec) { c.binaryTypes = true }
	return option
}

// WithDisallowUnknownFields makes Decode refuse a map key that no field of
// the destination struct takes, with an error that matches [ErrUnknownField].
// Without it such a key is ignored, as encoding/json ignores it.
//
// The rest of the document is still stored. What a type with its own
// UnmarshalJSON does with a key it doesn't know is up to that method.
func WithDisallowUnknownFields() Option {
	option := func(c *jsonCodec) { c.disallowUnknown = true }
	return option
}

// New returns a codec for the JSON data model in MessagePack. The codec is
// safe for concurrent use. New registers nothing: pass the codec where it is
// used, or to [httpx.RegisterCodec].
func New(opts ...Option) httpx.Codec {
	var codec jsonCodec
	for _, opt := range opts {
		opt(&codec)
	}
	return codec
}

// jsonCodec is the JSON data model in MessagePack.
type jsonCodec struct {
	binaryTypes     bool
	disallowUnknown bool
}

func (jsonCodec) ContentType() string { return httpx.ContentTypeMsgpack }

func (c jsonCodec) Encode(v any) ([]byte, error) {
	data, err := encode(v, c.binaryTypes)
	return data, err
}

func (c jsonCodec) Decode(data []byte, v any) error {
	err := decode(data, v, c.disallowUnknown)
	return err
}

type nativeCodec struct{}

func (nativeCodec) ContentType() string { return httpx.ContentTypeMsgpack }
func (nativeCodec) Encode(v any) ([]byte, error) {
	data, err := msgpack.Marshal(v)
	return data, err
}
func (nativeCodec) Decode(data []byte, v any) error {
	err := msgpack.Unmarshal(data, v)
	return err
}
