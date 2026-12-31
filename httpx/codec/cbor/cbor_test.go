//go:build unit

package cbor

import (
	"encoding/json"
	"math/big"
	"net/netip"
	"testing"
	"time"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

const secret = "the real value"

type jsonRedacted struct{}

func (jsonRedacted) MarshalJSON() ([]byte, error)   { return []byte(`"[redacted]"`), nil }
func (jsonRedacted) MarshalText() ([]byte, error)   { return []byte(secret), nil }
func (jsonRedacted) MarshalBinary() ([]byte, error) { return []byte(secret), nil }

type textRedacted struct{}

func (textRedacted) MarshalText() ([]byte, error)   { return []byte("[redacted]"), nil }
func (textRedacted) MarshalBinary() ([]byte, error) { return []byte(secret), nil }

type fieldHidden struct {
	Name string `json:"name"`
	Key  string `json:"-"`
}

func (f fieldHidden) MarshalBinary() ([]byte, error) { return []byte(f.Key), nil }

type status int

func (status) MarshalText() ([]byte, error)    { return []byte("active"), nil }
func (s *status) UnmarshalText(b []byte) error { *s = 1; return nil }

type row struct {
	ID     uuid.UUID            `json:"id"`
	Status status               `json:"status"`
	At     time.Time            `json:"at"`
	Seen   *time.Time           `json:"seen,omitempty"`
	By     map[string]time.Time `json:"by"`
	Raw    []byte               `json:"raw"`
	N      int64                `json:"n"`
	Big    *big.Int             `json:"big"`
	Tags   []string             `json:"tags"`
}

type looseRow struct {
	row
	Extra any         `json:"extra"`
	Addr  netip.Addr  `json:"addr"`
	Num   json.Number `json:"num"`
}

func newCodec(t *testing.T, opts ...Option) *Codec {
	t.Helper()
	codec, err := New(opts...)
	assert.NoError(t, err)
	return codec
}

func newRow() row {
	at := time.Date(2026, 12, 31, 7, 0, 0, 1000, time.UTC)
	r := row{ID: uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001"), Status: 1, At: at, Seen: &at, By: map[string]time.Time{"a": at}, Raw: []byte{1, 2, 3}, N: 1<<62 + 1, Big: big.NewInt(7), Tags: []string{"x"}}
	return r
}

func TestEncodeKeepsRedaction(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{"JSON method", jsonRedacted{}},
		{"text method", textRedacted{}},
		{"hidden field", fieldHidden{Name: "a", Key: secret}},
		{"beside a UUID", struct {
			ID uuid.UUID
			S  textRedacted
		}{}},
		{"behind an any", map[string]any{"s": jsonRedacted{}}},
		{"pointer in a slice", []*textRedacted{{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := newCodec(t).Encode(tt.value)
			assert.NoError(t, err)
			assert.NotContains(t, string(data), secret)
			want, err := json.Marshal(tt.value)
			assert.NoError(t, err)
			var document any
			err = newCodec(t).Decode(data, &document)
			assert.NoError(t, err)
			got, err := json.Marshal(document)
			assert.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}
}

func TestRoundTrip(t *testing.T) {
	loose := looseRow{row: newRow(), Extra: "x", Addr: netip.MustParseAddr("192.0.2.1"), Num: "12.5"}
	for name, opts := range map[string][]Option{"native": nil, "text": {WithTextForms()}} {
		t.Run(name, func(t *testing.T) {
			codec := newCodec(t, opts...)
			data, err := codec.Encode(newRow())
			assert.NoError(t, err)
			var got row
			err = codec.Decode(data, &got)
			assert.NoError(t, err)
			assert.Equal(t, newRow(), got)

			// A type that takes the JSON route reads a native document.
			var fromNative looseRow
			err = codec.Decode(data, &fromNative)
			assert.NoError(t, err)
			assert.Equal(t, newRow(), fromNative.row)

			data, err = codec.Encode(loose)
			assert.NoError(t, err)
			var gotLoose looseRow
			err = codec.Decode(data, &gotLoose)
			assert.NoError(t, err)
			assert.Equal(t, loose, gotLoose)

			// And a native type reads a document of JSON forms.
			var fromJSONForms row
			err = codec.Decode(data, &fromJSONForms)
			assert.NoError(t, err)
			assert.Equal(t, newRow(), fromJSONForms)
		})
	}
}

func TestEncodeUsesNativeForms(t *testing.T) {
	data, err := newCodec(t).Encode(newRow())
	assert.NoError(t, err)
	text, err := wire.Diagnose(data)
	assert.NoError(t, err)
	assert.Contains(t, text, `"id": 37(h'0198a3c27a1e7c008000000000000001')`)
	assert.Contains(t, text, `"at": 1(`)
	assert.Contains(t, text, `"raw": h'010203'`)
	assert.Contains(t, text, `"n": 4611686018427387905`)
	assert.Contains(t, text, `"status": "active"`)
}

func TestDecodeRefusesHostileInput(t *testing.T) {
	deep := make([]byte, 40)
	for i := range deep {
		deep[i] = 0x81
	}
	tests := []struct {
		name string
		data []byte
	}{
		{"length beyond the data", []byte{0x9a, 0x00, 0x01, 0xff, 0xff}},
		{"bytes beyond the data", []byte{0x5b, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"nesting", append(deep, 0x00)},
		{"duplicate key", []byte{0xa2, 0x61, 'a', 0x01, 0x61, 'a', 0x02}},
		{"short UUID", []byte{0xd8, 0x25, 0x43, 1, 2, 3}},
		{"trailing data", []byte{0x01, 0x01}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var document any
			err := newCodec(t).Decode(tt.data, &document)
			assert.Error(t, err)
		})
	}
}
