// Package msgpack provides MessagePack codec support for httpx.
//
// Importing the package changes no client: a codec is passed where a body
// is encoded or decoded. Encode a request body with [httpx.EncodeRequest],
// and give a typed request helper the codec for the response with
// [httpx.WithResponseCodecs]. Ordinary http.Client.Do still returns bytes.
//
//	err := httpx.EncodeRequest(req, msgpack.Codec, request)
//	if err != nil {
//		return err
//	}
//	reply, resp, err := httpx.Do[Reply](client, req, httpx.WithResponseCodecs(msgpack.Codec))
package msgpack

import (
	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack/native"
)

// Codec encodes the JSON data model as MessagePack. JSON field selection,
// tags and marshal methods apply in both directions; bytes and text values
// have their JSON representation. Use [NativeCodec] for native MessagePack.
var Codec httpx.Codec = jsonCodec{}

// NativeCodec uses msgpack tags, binary values, timestamp extensions and
// MessagePack marshal methods. It does not honor json:"-". Use it only with
// a matching native peer. Decode
// refuses documents nested deeper than 10,000 levels and lengths beyond the
// end of the data, and returns an error if the decoder panics.
var NativeCodec httpx.Codec = nativeCodec{}

type nativeCodec struct{}

func (nativeCodec) ContentType() string { return httpx.ContentTypeMsgpack }
func (nativeCodec) Encode(v any) ([]byte, error) {
	data, err := native.Marshal(v)
	return data, err
}
func (nativeCodec) Decode(data []byte, v any) error {
	err := native.Unmarshal(data, v)
	return err
}
