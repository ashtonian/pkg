//go:build unit

package cbor

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"testing"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An interface receives the digits json.Decoder.UseNumber would leave there,
// whichever way the value is read.
func TestExactNumbersDecode(t *testing.T) {
	type native struct {
		ID   int64 `json:"id,string"`
		Held any   `json:"held"`
	}
	type throughJSON struct {
		Number json.Number `json:"number"`
		Held   any         `json:"held"`
	}
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"an integer", 7, "7"},
		{"an integer no float holds", int64(1<<53 + 1), "9007199254740993"},
		{"a negative integer", -7, "-7"},
		{"the least integer", int64(math.MinInt64), "-9223372036854775808"},
		{"the greatest integer", uint64(math.MaxUint64), "18446744073709551615"},
		{"an integer beyond 64 bits", new(big.Int).Lsh(big.NewInt(1), 70), "1180591620717411303424"},
		{"a whole float", 2.0, "2"},
		{"a fraction", 0.1, "0.1"},
		{"a small float", 1e-7, "1e-7"},
		{"a large float", 1e21, "1e+21"},
		{"negative zero", math.Copysign(0, -1), "-0"},
	}
	codec := newCodec(t, WithExactNumbers())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := wire.Marshal(map[string]any{"id": 5, "number": 5, "held": []any{tt.value, map[string]any{"n": tt.value}}})
			require.NoError(t, err)
			number := json.Number(tt.want)
			want := []any{number, map[string]any{"n": number}}
			var got native
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, native{ID: 5, Held: want}, got)
			var converted throughJSON
			err = codec.Decode(data, &converted)
			require.NoError(t, err)
			assert.Equal(t, throughJSON{Number: "5", Held: want}, converted)
		})
	}
}

func TestExactNumbersEncode(t *testing.T) {
	tests := []struct {
		number string
		want   string // empty when the number is refused
	}{
		{"0", "0"},
		{"-0", "-0.0"},
		{"0e5", "0.0"},
		{"0.1", "0.1"},
		{"0.10", "0.1"},
		{"2.0", "2.0"},
		{"1e3", "1000.0"},
		{"-1.5E-3", "-0.0015"},
		{"1e300", "1.0e+300"},
		{"5e-324", "5.0e-324"},
		{"9007199254740993", "9007199254740993"},
		{"9007199254740993.0", "9007199254740993"},
		{"-9.007199254740993e15", "-9007199254740993"},
		{"1234567890123456789012", "1234567890123456789012"},
		{"123456789012345678901e1", "1234567890123456789010"},
		{"0.10000000000000000001", ""},
		{"0.1000000000000000055511151231257827", ""},
		{"1e-400", ""},
		{"-1e-99999999999999999999", ""},
		{"1.5e-99999999999999999999", ""},
		{"9007199254740993.5", ""},
		{"1e400", ""},
		{"-1.5e99999999999999999999", ""},
	}
	exact := newCodec(t, WithExactNumbers())
	rounding := newCodec(t)
	for _, tt := range tests {
		t.Run(tt.number, func(t *testing.T) {
			for _, value := range []any{json.Number(tt.number), []any{json.RawMessage(tt.number)}} {
				_, err := rounding.Encode(value)
				if err != nil {
					require.ErrorIs(t, err, strconv.ErrRange)
				}
				data, err := exact.Encode(value)
				if tt.want == "" {
					require.ErrorIs(t, err, ErrInexactNumber)
					require.ErrorContains(t, err, tt.number)
					continue
				}
				require.NoError(t, err)
				shown, err := wire.Diagnose(data)
				require.NoError(t, err)
				assert.Contains(t, []string{tt.want, "[" + tt.want + "]"}, shown)
			}
		})
	}
}

// A document an exact codec has read is written back as it was.
func TestExactNumbersRoundTrip(t *testing.T) {
	codec := newCodec(t, WithExactNumbers())
	data, err := codec.Encode(map[string]any{"n": []any{int64(1<<53 + 1), 0.1, uint64(math.MaxUint64), 1.5e300}})
	require.NoError(t, err)
	var document any
	err = codec.Decode(data, &document)
	require.NoError(t, err)
	again, err := codec.Encode(document)
	require.NoError(t, err)
	assert.Equal(t, data, again)
}

func TestJSON(t *testing.T) {
	codec := newCodec(t)
	want := newQuotedRow()
	data, err := codec.Encode(want)
	require.NoError(t, err)
	text, err := codec.JSON(data, (*quotedRow)(nil))
	require.NoError(t, err)
	expected, err := json.Marshal(want)
	require.NoError(t, err)
	assert.JSONEq(t, string(expected), string(text))

	_, err = codec.JSON(data[:len(data)-1], &want)
	require.Error(t, err)
	_, err = codec.JSON(data, want)
	var invalid *json.InvalidUnmarshalError
	assert.ErrorAs(t, err, &invalid)
}
