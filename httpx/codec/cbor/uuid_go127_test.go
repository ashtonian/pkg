//go:build unit && go1.27

package cbor

import (
	"testing"
	"uuid"

	wire "github.com/fxamacker/cbor/v2"
	google "github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestStandardLibraryUUID(t *testing.T) {
	type ids struct {
		Std    uuid.UUID   `json:"std"`
		Google google.UUID `json:"google"`
	}
	id := google.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	want := ids{Std: uuid.UUID(id), Google: id}
	codec := newCodec(t)
	data, err := codec.Encode(want)
	assert.NoError(t, err)
	text, err := wire.Diagnose(data)
	assert.NoError(t, err)
	assert.Contains(t, text, `"std": "0198a3c2-7a1e-7c00-8000-000000000001"`)
	var got ids
	err = codec.Decode(data, &got)
	assert.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestStandardLibraryUUIDDecode(t *testing.T) {
	id := google.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	tests := []struct {
		name    string
		content any
		valid   bool
	}{
		{"tag 37", wire.Tag{Number: uuidTag, Content: id[:]}, true},
		{"text", id.String(), true},
		{"3 bytes", []byte{1, 2, 3}, false},
		{"3 bytes under tag 37", wire.Tag{Number: uuidTag, Content: []byte{1, 2, 3}}, false},
		{"17 bytes under tag 37", wire.Tag{Number: uuidTag, Content: make([]byte, 17)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := wire.Marshal(tt.content)
			assert.NoError(t, err)
			var got uuid.UUID
			err = newCodec(t).Decode(data, &got)
			if !tt.valid {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, uuid.UUID(id), got)
		})
	}
}
