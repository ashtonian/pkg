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
// [Codec] carries the document encoding/json describes for a value, written
// and read directly: no JSON text is made except for a type that has its own
// JSON methods. [NativeCodec] follows msgpack tags and methods instead.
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
// marshal methods apply in both directions. Use [NativeCodec] for native
// MessagePack.
var Codec httpx.Codec = jsonCodec{}

// NativeCodec uses msgpack tags, binary values, timestamp extensions and
// MessagePack marshal methods. It does not honor json:"-". It is not
// registered automatically; use it only with a matching native peer.
var NativeCodec httpx.Codec = nativeCodec{}

// jsonCodec is the JSON data model in MessagePack.
type jsonCodec struct{}

func (jsonCodec) ContentType() string { return httpx.ContentTypeMsgpack }

func (jsonCodec) Encode(v any) ([]byte, error) {
	data, err := encode(v)
	return data, err
}

func (jsonCodec) Decode(data []byte, v any) error {
	err := decode(data, v)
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
