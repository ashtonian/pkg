// Package proto provides Protocol Buffers codec support for httpx.
//
// Importing the package changes no client: the codec is passed where a body
// is encoded or decoded. Encode a request body with [httpx.EncodeRequest].
// Decode into a message pointer, and give the typed request helper [Codec]
// with [httpx.WithResponseCodecs]: a response in another media type then
// fails with [httpx.ErrNoCodec]. Ordinary http.Client.Do still returns bytes.
//
//	err := httpx.EncodeRequest(req, proto.Codec, request)
//	if err != nil {
//		return err
//	}
//	reply, _, err := httpx.Do[*pb.Reply](client, req, httpx.WithResponseCodecs(proto.Codec))
package proto

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/httpx"
	"google.golang.org/protobuf/proto"
)

// Codec is the protobuf codec singleton. Use it with [httpx.EncodeRequest]
// for a request body and [httpx.WithResponseCodecs] for a response.
var Codec httpx.Codec = codec{}

// codec is the internal protobuf codec implementation.
type codec struct{}

func (codec) ContentType() string { return httpx.ContentTypeProtobuf }

func (codec) Encode(v any) ([]byte, error) {
	msg, ok := v.(proto.Message)
	if !ok {
		err := fmt.Errorf("httpx/proto: value does not implement proto.Message")
		return nil, err
	}
	data, err := proto.Marshal(msg)
	return data, err
}

// Decode unmarshals into v, a proto.Message or a pointer to a message
// pointer. httpx's typed helpers decode a T through a *T, so Do[*pb.Message]
// passes a **pb.Message: Decode allocates the message when the pointer is
// nil and stores it there. A defined pointer type is decoded the same way.
func (codec) Decode(data []byte, v any) error {
	target := reflect.ValueOf(v)
	kind := target.Kind()
	if kind == reflect.Pointer && target.IsNil() {
		err := fmt.Errorf("httpx/proto: nil destination of type %T", v)
		return err
	}
	msg, ok := v.(proto.Message)
	if ok {
		err := proto.Unmarshal(data, msg)
		return err
	}
	invalid := kind != reflect.Pointer || target.Elem().Kind() != reflect.Pointer
	if invalid {
		err := notMessage(v)
		return err
	}
	ptr := target.Elem()
	// The method set of a defined pointer type is empty: reach the message
	// through the plain pointer type with the same element.
	msgPtr := ptr.Convert(reflect.PointerTo(ptr.Type().Elem()))
	if msgPtr.IsNil() {
		msgPtr = reflect.New(msgPtr.Type().Elem())
	}
	msg, ok = msgPtr.Interface().(proto.Message)
	if !ok {
		err := notMessage(v)
		return err
	}
	err := proto.Unmarshal(data, msg)
	if err != nil {
		return err
	}
	ptr.Set(msgPtr.Convert(ptr.Type()))
	return nil
}

func notMessage(v any) error {
	err := fmt.Errorf("httpx/proto: %T is neither a proto.Message nor a pointer to one", v)
	return err
}
