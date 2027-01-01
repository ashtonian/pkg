//go:build unit

package cbor

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJSONText takes JSON text to CBOR and back, and has the library read the
// CBOR in between.
func TestJSONText(t *testing.T) {
	names := make([]string, 300)
	for i := range names {
		names[i] = fmt.Sprintf(`"name %d":[%d]`, i, i)
	}
	tests := []struct {
		name string
		text string
	}{
		{"scalars", `[true,false,null,"",0]`},
		{"empty containers", `{"a":{},"b":[],"c":[[],{}]}`},
		{"white space", " {\n\t\"a\" : [ 1 , 2 ] ,\r\n \"b\" : { } } \n"},
		{"escapes", `["\"\\\/\b\f\n\r\t","\u00e9\u2028","\ud83d\ude00","a\u0000b"]`},
		{"escaped names", `{"a\"b":1,"\u0061":2}`},
		{"text beyond ASCII", `["é世界😀"]`},
		{"integers", `[23,24,255,256,65535,65536,4294967295,4294967296,9223372036854775807]`},
		{"negative integers", `[-1,-24,-25,-256,-257,-65536,-65537,-9223372036854775808]`},
		{"integers beyond 64 bits", `[9223372036854775808,18446744073709551615,18446744073709551616,-9223372036854775809,-18446744073709551617]`},
		{"fractions", `[0.5,-1.25,3.141592653589793,1e-7,1e21,1.7976931348623157e308,5e-324]`},
		{"a list longer than one byte can count", "[" + strings.Repeat("1,", 299) + "1]"},
		{"a list longer than two bytes can count", "[" + strings.Repeat("[1],", 69999) + "[1]]"},
		{"a map longer than one byte can count", "{" + strings.Join(names, ",") + "}"},
		{"long text", `"` + strings.Repeat("a", 70000) + `"`},
	}
	document := newCodec(t).document
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := (jsonToCBOR{}).convert([]byte(tt.text))
			require.NoError(t, err)
			back, err := toJSON(document, data, nil)
			require.NoError(t, err)
			assert.JSONEq(t, tt.text, string(back))
			var value any
			err = wire.Unmarshal(data, &value)
			require.NoError(t, err)
		})
	}
}

func TestJSONTextKeepsDigits(t *testing.T) {
	const text = `[18446744073709551615,-9223372036854775809,123456789012345678901234567890,0.1,-0,100000]`
	data, err := (jsonToCBOR{}).convert([]byte(text))
	require.NoError(t, err)
	back, err := toJSON(newCodec(t).document, data, nil)
	require.NoError(t, err)
	assert.Equal(t, text, string(back))
}

// A MarshalJSON method can repeat a name, which CBOR does not allow.
func TestEncodeKeepsLastOfRepeatedNames(t *testing.T) {
	codec := newCodec(t)
	for _, value := range []any{
		json.RawMessage(`{"a":1,"b":2,"\u0061":{"c":3,"c":4}}`),
		struct{ V json.RawMessage }{json.RawMessage(`{"a":1,"a":2}`)},
	} {
		text, err := json.Marshal(value)
		require.NoError(t, err)
		var want, got any
		err = json.Unmarshal(text, &want)
		require.NoError(t, err)
		data, err := codec.Encode(value)
		require.NoError(t, err)
		err = codec.Decode(data, &got)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

type badJSON struct{ text string }

func (b badJSON) MarshalJSON() ([]byte, error) {
	text := []byte(b.text)
	return text, nil
}

func TestEncodeRefusesInvalidJSON(t *testing.T) {
	for _, text := range []string{"", "{", `{"a"}`, "[1,]", "tru", "1 2", `"a`} {
		_, err := newCodec(t).Encode(badJSON{text})
		assert.Error(t, err, text)
	}
}
