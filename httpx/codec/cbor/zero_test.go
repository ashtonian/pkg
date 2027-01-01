//go:build unit

package cbor

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// optionalID is a UUID whose zero value is unset: its text is empty, and the
// nil UUID is refused.
type optionalID [16]byte

func (id optionalID) MarshalText() ([]byte, error) {
	if id == (optionalID{}) {
		return nil, nil
	}
	text, err := uuid.UUID(id).MarshalText()
	return text, err
}

func (id *optionalID) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = optionalID{}
		return nil
	}
	parsed, err := uuid.ParseBytes(text)
	if err != nil {
		return err
	}
	if parsed == uuid.Nil {
		err = errors.New("the nil UUID is not an ID")
		return err
	}
	*id = optionalID(parsed)
	return nil
}

// strictID is an optionalID that cannot be written when it is unset.
type strictID [16]byte

func (id strictID) MarshalText() ([]byte, error) {
	if id == (strictID{}) {
		err := errors.New("an ID is unset")
		return nil, err
	}
	text, err := uuid.UUID(id).MarshalText()
	return text, err
}

// sealedID writes the nil UUID by itself.
type sealedID struct{}

func (sealedID) MarshalCBOR() ([]byte, error) {
	data, err := wire.Marshal(wire.Tag{Number: tagUUID, Content: make([]byte, 16)})
	return data, err
}

func (sealedID) MarshalJSON() ([]byte, error) {
	text := []byte(`"00000000-0000-0000-0000-000000000000"`)
	return text, nil
}

type optionalRow struct {
	ID     optionalID   `json:"id"`
	Next   *optionalID  `json:"next"`
	Others []optionalID `json:"others"`
	Held   any          `json:"held"`
}

// A UUID type can have a text of its own for its zero value, which every form
// of the document has to carry.
func TestZeroUUIDKeepsItsText(t *testing.T) {
	id := optionalID(uuid.MustParse("0197f1c2-7c5e-7a10-8a7e-0123456789ab"))
	late := time.Date(3000, 1, 1, 0, 0, 0, 5000, time.UTC)
	tests := []struct {
		name  string
		value any
	}{
		{"unset", optionalRow{}},
		{"set", optionalRow{ID: id, Next: &id, Others: []optionalID{id}}},
		{"both", optionalRow{ID: id, Next: new(optionalID), Others: []optionalID{{}, id, {}}, Held: ""}},
		{"only behind an interface", []any{optionalID{}, id}},
		{"beside 16 zero bytes", map[string]any{"id": optionalID{}, "raw": make([]byte, 16)}},
		{"beside a second UUID type", map[string]any{"id": optionalID{}, "other": uuid.Nil}},
		{"beside a type that writes the nil UUID", []any{optionalID{}, sealedID{}}},
		{"beside a time no float holds", []any{optionalID{}, late}},
		{"beside a json.Number", []any{optionalID{}, json.Number("1")}},
		{"a type with the nil UUID as its zero", []any{uuid.Nil, uuid.UUID(id)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, err := json.Marshal(tt.value)
			require.NoError(t, err)
			var want any
			err = json.Unmarshal(text, &want)
			require.NoError(t, err)
			for _, codec := range []*Codec{newCodec(t), newCodec(t, WithTextForms())} {
				data, err := codec.Encode(tt.value)
				require.NoError(t, err)
				var got any
				err = codec.Decode(data, &got)
				require.NoError(t, err)
				assert.Equal(t, want, got)
				target := reflect.New(reflect.TypeOf(tt.value))
				_, isRow := tt.value.(optionalRow)
				if !isRow {
					continue
				}
				err = codec.Decode(data, target.Interface())
				require.NoError(t, err)
				assert.Equal(t, tt.value, target.Elem().Interface())
			}
		})
	}
}

// Only an unset ID is text, and only when its type says so.
func TestZeroUUIDLeavesOthersNative(t *testing.T) {
	id := uuid.MustParse("0197f1c2-7c5e-7a10-8a7e-0123456789ab")
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"an unset and a set ID", []optionalID{{}, optionalID(id)}, `["", 37(h'0197f1c27c5e7a108a7e0123456789ab')]`},
		{"the nil UUID of another type", []uuid.UUID{uuid.Nil, id}, `[37(h'00000000000000000000000000000000'), 37(h'0197f1c27c5e7a108a7e0123456789ab')]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := newCodec(t).Encode(tt.value)
			require.NoError(t, err)
			shown, err := wire.Diagnose(data)
			require.NoError(t, err)
			assert.Equal(t, tt.want, shown)
		})
	}
}

func TestZeroUUIDLeavesTagsAlone(t *testing.T) {
	tagged := wire.Tag{Number: tagUUID, Content: make([]byte, 16)}
	data, err := newCodec(t).Encode([]any{optionalID{}, tagged})
	require.NoError(t, err)
	shown, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Equal(t, `["", 37(h'00000000000000000000000000000000')]`, shown)
}

func TestZeroUUIDWithoutText(t *testing.T) {
	codec := newCodec(t)
	_, err := codec.Encode([]strictID{{}})
	require.ErrorContains(t, err, "an ID is unset")
	_, err = codec.Encode([]strictID{{1}})
	require.NoError(t, err)
}

// A type that refuses the nil UUID as text is not given it as bytes.
func TestDecodeRefusesNilUUID(t *testing.T) {
	codec := newCodec(t)
	data, err := codec.Encode(map[string]any{"id": uuid.Nil})
	require.NoError(t, err)
	var row optionalRow
	err = codec.Decode(data, &row)
	require.ErrorContains(t, err, "the nil UUID is not an ID")
	var other struct {
		ID uuid.UUID `json:"id"`
	}
	err = codec.Decode(data, &other)
	require.NoError(t, err)
}
