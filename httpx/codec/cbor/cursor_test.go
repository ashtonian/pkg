//go:build unit

package cbor

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reviewPlainly states what review looks for, one rule at a time, and lists
// where the contents it looks at are.
func reviewPlainly(data []byte) (found findings, contents []int) {
	previous := head{}
	c := cursor{data: data}
	for len(c.data) > 0 {
		start := len(data) - len(c.data)
		h := c.head()
		isTime := previous.major == majorTag && previous.argument == tagEpoch
		isID := previous.major == majorTag && previous.argument == tagUUID
		previous = h
		if h.major == majorSimple && h.info == infoFloat64 {
			for i := range 8 {
				contents = append(contents, start+1+i)
			}
			seconds := math.Float64frombits(h.argument)
			isRough := !(math.Abs(seconds) < exactSeconds)
			if isTime && isRough && !math.IsNaN(seconds) {
				found.roughTime = true
			}
		}
		isString := h.major == majorText || h.major == majorBytes
		if !isString || h.info == infoIndefinite {
			continue
		}
		start = len(data) - len(c.data)
		content := c.content(h)
		for i := range content {
			contents = append(contents, start+i)
		}
		if h.major == majorText && !utf8.Valid(content) {
			found.badText = true
		}
		if h.major == majorBytes && isID && isZero(content) {
			found.zeroUUID = true
		}
	}
	return found, contents
}

// Every byte of each text, UUID and time takes every value in turn.
func TestReviewOfAlteredContents(t *testing.T) {
	nearlyZero := uuid.UUID{15: 1}
	at := time.Date(2026, 12, 31, 7, 0, 0, 456_000_000, time.UTC)
	long := strings.Repeat("long enough, ", 4) + "é"
	data, err := newCodec(t).Encode(map[string]any{
		"id":    nearlyZero,
		"at":    at,
		"name":  "kept é",
		"note":  long,
		"score": 0.1,
		"raw":   nearlyZero[:],
		"extra": json.RawMessage(`{"n":1,"note":"kept"}`),
	})
	require.NoError(t, err)
	_, contents := reviewPlainly(data)
	met := map[findings]int{}
	for _, i := range contents {
		original := data[i]
		for value := range 256 {
			data[i] = byte(value)
			want, _ := reviewPlainly(data)
			if want.badText {
				// The caller writes another document, so review stops there.
				require.True(t, review(data).badText, "byte %d is %#x", i, value)
				met[findings{badText: true}]++
				continue
			}
			require.Equal(t, want, review(data), "byte %d is %#x", i, value)
			met[want]++
		}
		data[i] = original
	}
	assert.NotZero(t, met[findings{}])
	assert.NotZero(t, met[findings{badText: true}])
	assert.NotZero(t, met[findings{roughTime: true}])
	assert.NotZero(t, met[findings{zeroUUID: true}])
}

// Each size of head is stepped over, and a text of each length is read to its
// last byte.
func TestReviewOfEachLength(t *testing.T) {
	late := time.Date(3000, 1, 1, 0, 0, 0, 5000, time.UTC)
	options := wire.EncOptions{Time: wire.TimeUnixMicro, TimeTag: wire.EncTagRequired}
	encoder, err := options.EncMode()
	require.NoError(t, err)
	tail, err := encoder.Marshal([]any{wire.Tag{Number: tagUUID, Content: make([]byte, 16)}, late})
	require.NoError(t, err)
	lengths := []int{255, 256, 257, 65535, 65536}
	for length := range 70 {
		lengths = append(lengths, length)
	}
	for _, length := range lengths {
		text := strings.Repeat("a", length)
		data, err := encoder.Marshal([]any{uint64(length), []byte(text), text})
		require.NoError(t, err)
		last := len(data) - 1
		data = append(data, tail...)
		assert.Equal(t, findings{roughTime: true, zeroUUID: true}, review(data), "length %d", length)
		if length == 0 {
			continue
		}
		data[last] = 0xff
		assert.True(t, review(data).badText, "length %d", length)
	}
}
