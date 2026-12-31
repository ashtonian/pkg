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
	plans    sync.Map // reflect.Type to *plan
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
	document, err := s.decOptions().DecMode()
	if err != nil {
		err = fmt.Errorf("configuring the CBOR decoder: %w", err)
		return nil, err
	}
	codec := &Codec{settings: s, document: document}
	return codec, nil
}

// ContentType returns [ContentType].
func (*Codec) ContentType() string { return ContentType }

// Encode returns v as CBOR. A type for which the library would choose other
// fields or methods than encoding/json is written from its JSON document, so
// its values have their JSON forms. That includes a type that holds an
// interface.
func (c *Codec) Encode(v any) ([]byte, error) {
	if v == nil {
		return []byte{0xf6}, nil
	}
	p, err := c.planFor(reflect.TypeOf(v))
	if err != nil {
		return nil, err
	}
	if p.direct {
		data, err := p.enc.Marshal(v)
		if err != nil {
			return nil, err
		}
		if hasValidText(data) {
			return data, nil
		}
		// encoding/json replaces invalid UTF-8; a decoder refuses it in CBOR.
	}
	text, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	data, err := fromJSON(text)
	return data, err
}

// Decode reads one CBOR document into v, a non-nil pointer. Times are read to
// the microsecond.
func (c *Codec) Decode(data []byte, v any) error {
	target := reflect.ValueOf(v)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		err := &json.InvalidUnmarshalError{Type: reflect.TypeOf(v)}
		return err
	}
	p, err := c.planFor(target.Type().Elem())
	if err != nil {
		return err
	}
	if !p.direct || p.viaDocument {
		err = c.decodeDocument(data, v)
		return err
	}
	err = p.dec.Unmarshal(data, v)
	var mismatch *wire.UnmarshalTypeError
	if errors.As(err, &mismatch) {
		// The writer may have used a JSON form, such as base64 for bytes.
		err = c.decodeDocument(data, v)
		return err
	}
	if err != nil {
		return err
	}
	if p.times {
		roundTimes(target.Elem())
	}
	return nil
}
