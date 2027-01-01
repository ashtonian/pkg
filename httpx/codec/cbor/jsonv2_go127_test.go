//go:build unit && go1.27 && goexperiment.jsonv2

package cbor

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"testing"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const redacted = "[redacted]"

// The types that hide their value by one method each.
type (
	streamed         struct{ Value string }
	streamedPointer  struct{ Value string }
	appended         struct{ Value string }
	appendedPointer  struct{ Value string }
	streamedNumber   int
	appendedOverCBOR struct{ Value string }
	streamedOverJSON struct{ Value string }
)

func (streamed) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String(redacted))
	return err
}

func (*streamedPointer) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String(redacted))
	return err
}

func (streamedNumber) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String(redacted))
	return err
}

func (streamedOverJSON) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal("the method encoding/json passes over")
	return data, err
}

func (streamedOverJSON) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String(redacted))
	return err
}

func (appended) AppendText(b []byte) ([]byte, error) {
	b = append(b, redacted...)
	return b, nil
}

func (*appendedPointer) AppendText(b []byte) ([]byte, error) {
	b = append(b, redacted...)
	return b, nil
}

func (appendedOverCBOR) AppendText(b []byte) ([]byte, error) {
	b = append(b, "text"...)
	return b, nil
}

func (appendedOverCBOR) MarshalCBOR() ([]byte, error) {
	data, err := wire.Marshal("own form")
	return data, err
}

// A type that hides its value by a method encoding/json calls since its second
// version is hidden in CBOR too, wherever it stands.
func TestEncodeCallsTheMethodsOfJSONv2(t *testing.T) {
	const secret = "placeholder"
	tests := []struct {
		name  string
		value any
	}{
		{"MarshalJSONTo", streamed{secret}},
		{"MarshalJSONTo of a pointer", &streamedPointer{secret}},
		{"MarshalJSONTo of a pointer, in a slice", []streamedPointer{{secret}}},
		{"MarshalJSONTo of a number", struct {
			N streamedNumber `json:"n"`
		}{7}},
		{"MarshalJSONTo beside MarshalJSON", streamedOverJSON{secret}},
		{"AppendText", appended{secret}},
		{"AppendText of a pointer", &appendedPointer{secret}},
		{"a field", struct {
			A streamed
			B appended
		}{streamed{secret}, appended{secret}}},
		{"a field with omitempty", struct {
			A streamed `json:"a,omitempty"`
			B appended `json:"b,omitempty"`
		}{}},
		{"embedded", struct{ streamed }{streamed{secret}}},
		{"slices", [][]appended{{{secret}}}},
		{"map values", map[string]streamed{"a": {secret}}},
		{"behind an any", []any{streamed{secret}, &appended{secret}, map[string]any{"a": appended{secret}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, err := json.Marshal(tt.value)
			require.NoError(t, err)
			codec := newCodec(t)

			data, err := codec.Encode(tt.value)
			require.NoError(t, err)

			assert.NotContains(t, string(data), secret)
			got, err := codec.settings.toJSON(codec.document).convert(nil, data, nil)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}
}

// A type's own CBOR form comes before any of its JSON methods.
func TestMarshalCBORComesFirst(t *testing.T) {
	codec := newCodec(t)
	data, err := codec.Encode(appendedOverCBOR{"x"})
	require.NoError(t, err)
	text, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Equal(t, `"own form"`, text)
}

var errRefused = errors.New("refused by the type")

// refusing takes no value.
type refusing struct{ N int }

func (*refusing) UnmarshalJSONFrom(*jsontext.Decoder) error {
	return errRefused
}

// A type that checks what it reads in UnmarshalJSONFrom checks a CBOR body too.
func TestDecodeCallsUnmarshalJSONFrom(t *testing.T) {
	object := map[string]int{"N": 5}
	tests := []struct {
		name   string
		body   any
		target any
	}{
		{"itself", object, new(refusing)},
		{"a field", map[string]any{"R": object}, new(struct{ R refusing })},
		{"a pointer", map[string]any{"R": object}, new(struct{ R *refusing })},
		{"a slice", []any{object}, new([]refusing)},
		{"a map value", map[string]any{"a": object}, new(map[string]refusing)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := wire.Marshal(tt.body)
			require.NoError(t, err)
			codec := newCodec(t)

			err = codec.Decode(data, tt.target)

			assert.ErrorIs(t, err, errRefused)
		})
	}
}
