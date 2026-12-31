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
	t.Log(text)
	var got ids
	err = codec.Decode(data, &got)
	assert.NoError(t, err)
	assert.Equal(t, want, got)

	for name, content := range map[string]any{
		"tag 37":           wire.Tag{Number: uuidTag, Content: id[:]},
		"untagged bytes":   id[:],
		"text":             id.String(),
		"3 bytes":          []byte{1, 2, 3},
		"3 bytes, tag 37":  wire.Tag{Number: uuidTag, Content: []byte{1, 2, 3}},
		"17 bytes, tag 37": wire.Tag{Number: uuidTag, Content: make([]byte, 17)},
	} {
		data, err := wire.Marshal(content)
		assert.NoError(t, err)
		var std uuid.UUID
		stdErr := codec.Decode(data, &std)
		var other google.UUID
		otherErr := codec.Decode(data, &other)
		t.Logf("%-17s std: %v %v | google: %v %v", name, std == uuid.UUID(id), stdErr, other == id, otherErr)
	}
}
