//go:build unit && go1.27

package cbor

import (
	"testing"
	"uuid"

	wire "github.com/fxamacker/cbor/v2"
	google "github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStandardLibraryUUID(t *testing.T) {
	type ids struct {
		Std uuid.UUID `json:"std"`
		Raw []byte    `json:"raw"`
	}
	id := google.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	want := ids{Std: uuid.UUID(id), Raw: []byte{1}}
	codec := newCodec(t)
	data, err := codec.Encode(want)
	require.NoError(t, err)
	text, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Contains(t, text, `"std": 37(h'0198a3c27a1e7c008000000000000001')`)
	var got ids
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestStandardLibraryUUIDDecode(t *testing.T) {
	id := google.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	tests := []struct {
		name    string
		content any
		valid   bool
	}{
		{"tag 37", wire.Tag{Number: tagUUID, Content: id[:]}, true},
		{"text", id.String(), true},
		{"3 bytes", []byte{1, 2, 3}, false},
		{"3 bytes under tag 37", wire.Tag{Number: tagUUID, Content: []byte{1, 2, 3}}, false},
		{"17 bytes under tag 37", wire.Tag{Number: tagUUID, Content: make([]byte, 17)}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := wire.Marshal(tt.content)
			require.NoError(t, err)
			var got uuid.UUID
			err = newCodec(t).Decode(data, &got)
			if !tt.valid {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, uuid.UUID(id), got)
		})
	}
}

// BenchmarkStandardUUID is a list of 100 rows with the standard library's UUID.
func BenchmarkStandardUUID(b *testing.B) {
	type row struct {
		ID    uuid.UUID `json:"id"`
		Owner uuid.UUID `json:"owner"`
		Name  string    `json:"name"`
	}
	rows := make([]row, 100)
	for i, source := range newPage() {
		rows[i] = row{ID: uuid.UUID(source.ID), Owner: uuid.UUID(source.Owner), Name: source.Name}
	}
	codec, err := New()
	require.NoError(b, err)
	for name, c := range map[string]pageCodec{"json": jsonCodec{}, "cbor": codec} {
		data, err := c.Encode(rows)
		require.NoError(b, err)
		b.Run("encode/"+name, func(b *testing.B) {
			for b.Loop() {
				_, err := c.Encode(rows)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("decode/"+name, func(b *testing.B) {
			for b.Loop() {
				err := c.Decode(data, new([]row))
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
