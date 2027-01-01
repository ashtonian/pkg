// Package cbor provides a CBOR codec for httpx.
//
// The codec writes the fields encoding/json would write, under the same json
// tags, and gives times, UUIDs, bytes and integers their native CBOR form.
//
// Importing the package changes no client: a codec is passed where a body
// is encoded or decoded. Encode a request body with [httpx.EncodeRequest],
// and give a typed request helper the codec for the response with
// [httpx.WithResponseCodecs].
//
// [httpx.EncodeRequest]: https://pkg.go.dev/github.com/ashtonian/pkg/httpx#EncodeRequest
// [httpx.WithResponseCodecs]: https://pkg.go.dev/github.com/ashtonian/pkg/httpx#WithResponseCodecs
package cbor

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"

	wire "github.com/fxamacker/cbor/v2"
)

// ContentType is the media type of CBOR.
const ContentType = "application/cbor"

// Codec encodes and decodes CBOR. It is immutable and safe for concurrent use.
type Codec struct {
	settings settings
	// document reads any CBOR value without a Go type to guide it.
	document wire.DecMode
	decoder  wire.DecMode
	written  sync.Map // reflect.Type to the *shape for writing it
	read     sync.Map // reflect.Type to the *shape for reading it
	encoders sync.Map // form to wire.EncMode
}

type settings struct {
	maxDepth      int
	maxItems      int
	unknownFields bool
	textForms     bool
	exactNumbers  bool
}

// Option configures a [Codec].
type Option func(*settings)

// WithMaxDepth sets how deeply arrays, maps and tags may nest in a document
// that is decoded. The default is 32.
func WithMaxDepth(levels int) Option {
	option := func(s *settings) { s.maxDepth = levels }
	return option
}

// WithMaxItems sets how many elements one array, and how many pairs one map,
// may have in a document that is decoded. The default is 131072.
func WithMaxItems(items int) Option {
	option := func(s *settings) { s.maxItems = items }
	return option
}

// WithDisallowUnknownFields makes Decode refuse a member that matches no field.
func WithDisallowUnknownFields() Option {
	option := func(s *settings) { s.unknownFields = true }
	return option
}

// WithTextForms writes times as RFC 3339 text and UUIDs as their text. Times
// then keep their nanoseconds on the wire. Decode reads both forms either way.
func WithTextForms() Option {
	option := func(s *settings) { s.textForms = true }
	return option
}

// WithExactNumbers makes an interface receive a number as a [json.Number] with
// its digits, as [json.Decoder.UseNumber] does, instead of as a float64. Encode
// then refuses a json.Number, or a number in a type's JSON output, that it would
// have to round. The error wraps [ErrInexactNumber].
func WithExactNumbers() Option {
	option := func(s *settings) { s.exactNumbers = true }
	return option
}

// New returns a codec, or an error when a limit is out of range.
func New(opts ...Option) (*Codec, error) {
	s := settings{maxDepth: 32, maxItems: 131072}
	for _, opt := range opts {
		opt(&s)
	}
	document, err := s.documentOptions().DecMode()
	if err != nil {
		err = fmt.Errorf("configuring the CBOR decoder: %w", err)
		return nil, err
	}
	decoder, err := s.decoderOptions(document).DecMode()
	if err != nil {
		err = fmt.Errorf("configuring the CBOR decoder: %w", err)
		return nil, err
	}
	codec := &Codec{settings: s, document: document, decoder: decoder}
	return codec, nil
}

// ContentType returns [ContentType].
func (*Codec) ContentType() string { return ContentType }

// Encode returns v as CBOR. A value for which no setting of the library
// chooses the fields and methods encoding/json would is written from its JSON
// document, so its times, UUIDs and bytes have their JSON forms.
func (c *Codec) Encode(v any) ([]byte, error) {
	if v == nil {
		data := []byte{0xf6}
		return data, nil
	}
	sh := c.shapeOf(reflect.TypeOf(v), false)
	found := survey{codec: c, needs: sh.needs}
	if sh.walk {
		found.visitAny(v, 0)
	}
	f, ok := c.settings.formFor(found.needs)
	if !ok || found.tooDeep {
		data, err := c.encodeDocument(v)
		return data, err
	}
	data, err := c.marshal(v, f)
	if err != nil {
		return nil, err
	}
	written := review(data)
	if written.badText {
		// encoding/json replaces invalid UTF-8; a decoder refuses it in CBOR.
		data, err = c.encodeDocument(v)
		return data, err
	}
	if written.roughTime {
		f.textTimes = true
		data, err = c.marshal(v, f)
		if err != nil {
			return nil, err
		}
	}
	if written.zeroUUID && found.needs.ownZero && f.uuid != nil {
		text, isText := zeroText(f.uuid)
		if !isText {
			// encoding/json has the error of its MarshalText, or text for it.
			data, err = c.encodeDocument(v)
			return data, err
		}
		data = replaceZeroUUIDs(data, text)
	}
	return data, nil
}

func (c *Codec) marshal(v any, f form) ([]byte, error) {
	encoder, err := c.encoderFor(f)
	if err != nil {
		return nil, err
	}
	data, err := encoder.Marshal(v)
	return data, err
}

// Decode reads one CBOR document into v, a non-nil pointer. Times under tag 1
// are read to the microsecond. An interface receives what encoding/json would
// put there, so a number is a float64 and a time is its RFC 3339 text.
func (c *Codec) Decode(data []byte, v any) error {
	target := reflect.ValueOf(v)
	isPointer := target.Kind() == reflect.Pointer
	if !isPointer || target.IsNil() {
		err := &json.InvalidUnmarshalError{Type: reflect.TypeOf(v)}
		return err
	}
	target = target.Elem()
	sh := c.shapeOf(target.Type(), true)
	if sh.needs.document || c.isFilled(target, sh, 0) {
		err := c.decodeDocument(data, v, sh.guard)
		return err
	}
	err := c.decoder.Unmarshal(data, v)
	_, isMismatch := errors.AsType[*wire.UnmarshalTypeError](err)
	if isMismatch {
		// The writer may have used a JSON form, such as base64 for bytes.
		err = c.decodeDocument(data, v, sh.guard)
		return err
	}
	if err != nil {
		return err
	}
	if sh.guarded && !sh.guard.admits(&cursor{data: data}) {
		err = c.decodeDocument(data, v, sh.guard)
		return err
	}
	epochs := sh.walk && hasEpoch(data)
	err = c.settle(target, sh, epochs)
	return err
}

// JSON returns the JSON document that encoding/json would read into v as Decode
// reads data, for a program with a JSON decoder of its own. Only the type of v,
// a pointer, matters: it says which integers go in quotes. v can be a nil
// pointer, and is not written to.
func (c *Codec) JSON(data []byte, v any) ([]byte, error) {
	t := reflect.TypeOf(v)
	isPointer := t != nil && t.Kind() == reflect.Pointer
	if !isPointer {
		err := &json.InvalidUnmarshalError{Type: t}
		return nil, err
	}
	sh := c.shapeOf(t.Elem(), true)
	text, err := toJSON(nil, c.document, data, sh.guard)
	return text, err
}
