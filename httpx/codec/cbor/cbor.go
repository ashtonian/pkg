// Package cbor provides a CBOR codec for httpx.
//
// The codec writes the fields encoding/json would write, under the same json
// tags, and gives times, UUIDs, bytes and integers their native CBOR form.
//
// Importing the package changes no client: a codec is passed where a body
// is encoded or decoded. Encode a request body with [httpx.EncodeRequest],
// and give a typed request helper the codec for the response with
// [httpx.WithResponseCodecs].
package cbor

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"

	"github.com/ashtonian/pkg/httpx"
	wire "github.com/fxamacker/cbor/v2"
)

// ContentType is the media type of CBOR.
const ContentType = "application/cbor"

const uuidTag = 37

var _ httpx.Codec = (*Codec)(nil)

// Codec encodes and decodes CBOR. It is immutable and safe for concurrent use.
type Codec struct {
	settings settings
	// document reads any CBOR value without a Go type to guide it.
	document wire.DecMode
	decoder  wire.DecMode
	shapes   sync.Map // reflect.Type to *shape
	encoders sync.Map // form to wire.EncMode
}

type settings struct {
	maxDepth      int
	maxItems      int
	unknownFields bool
	textForms     bool
}

// Option configures a [Codec].
type Option func(*settings)

// WithMaxDepth sets how deeply arrays, maps and tags may nest in a document
// that is decoded. The default is 32.
func WithMaxDepth(levels int) Option {
	return func(s *settings) { s.maxDepth = levels }
}

// WithMaxItems sets how many elements one array, and how many pairs one map,
// may have in a document that is decoded. The default is 131072.
func WithMaxItems(items int) Option {
	return func(s *settings) { s.maxItems = items }
}

// WithDisallowUnknownFields makes Decode refuse a member that matches no field.
func WithDisallowUnknownFields() Option {
	return func(s *settings) { s.unknownFields = true }
}

// WithTextForms writes times as RFC 3339 text and UUIDs as their text. Times
// then keep their nanoseconds on the wire. Decode reads both forms either way.
func WithTextForms() Option {
	return func(s *settings) { s.textForms = true }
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
		return []byte{0xf6}, nil
	}
	sh := c.shapeOf(reflect.TypeOf(v))
	found := survey{codec: c, needs: sh.needs}
	if sh.walk {
		found.visitAny(v, 0)
	}
	f, ok := c.settings.formFor(found.needs)
	if !ok || found.tooDeep {
		data, err := encodeDocument(v)
		return data, err
	}
	encoder, err := c.encoderFor(f)
	if err != nil {
		return nil, err
	}
	data, err := encoder.Marshal(v)
	if err != nil {
		return nil, err
	}
	if !hasValidText(data) {
		// encoding/json replaces invalid UTF-8; a decoder refuses it in CBOR.
		data, err = encodeDocument(v)
		return data, err
	}
	return data, nil
}

// Decode reads one CBOR document into v, a non-nil pointer. Times are read to
// the microsecond. An interface receives what encoding/json would put there,
// so a number is a float64 and a time is its RFC 3339 text.
func (c *Codec) Decode(data []byte, v any) error {
	target := reflect.ValueOf(v)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		err := &json.InvalidUnmarshalError{Type: reflect.TypeOf(v)}
		return err
	}
	target = target.Elem()
	sh := c.shapeOf(target.Type())
	found := survey{codec: c}
	found.visit(target, sh, 0)
	if sh.document || found.pointer || found.tooDeep || found.needs.document {
		err := c.decodeDocument(data, v)
		return err
	}
	err := c.decoder.Unmarshal(data, v)
	var mismatch *wire.UnmarshalTypeError
	if errors.As(err, &mismatch) {
		// The writer may have used a JSON form, such as base64 for bytes.
		err = c.decodeDocument(data, v)
		return err
	}
	if err != nil {
		return err
	}
	if !sh.guard.admits(&cursor{data: data}) {
		err = c.decodeDocument(data, v)
		return err
	}
	err = c.settle(target, sh)
	return err
}
