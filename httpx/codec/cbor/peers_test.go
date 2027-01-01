//go:build unit

package cbor

import (
	"encoding/json"
	"math"
	"math/big"
	"testing"
	"time"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoPeersKeepNumberTypes(t *testing.T) {
	type native struct {
		Held  any            `json:"held"`
		Map   map[string]any `json:"map"`
		Inner *native        `json:"inner"`
	}
	// A json.Number sends this target through JSON.
	type throughJSON struct {
		native
		Number json.Number `json:"number"`
	}
	beyond := new(big.Int).Lsh(big.NewInt(1), 70)
	tests := []struct {
		name  string
		value any
		want  any
	}{
		{"an integer", 7, int64(7)},
		{"a small type", uint8(7), int64(7)},
		{"zero", 0, int64(0)},
		{"the least int64", int64(math.MinInt64), int64(math.MinInt64)},
		{"the greatest int64", int64(math.MaxInt64), int64(math.MaxInt64)},
		{"above int64", uint64(math.MaxInt64 + 1), uint64(math.MaxInt64 + 1)},
		{"the greatest uint64", uint64(math.MaxUint64), uint64(math.MaxUint64)},
		{"beyond 64 bits", beyond, beyond},
		{"below 64 bits", new(big.Int).Neg(beyond), new(big.Int).Neg(beyond)},
		{"a whole float", 2.0, 2.0},
		{"a zero float", 0.0, 0.0},
		{"a large float", 1e21, 1e21},
		{"a fraction", 0.1, 0.1},
		{"a small float", 5e-324, 5e-324},
		{"a float32", float32(1.5), 1.5},
	}
	codec := newCodec(t, WithGoPeers())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent := native{Held: []any{tt.value, map[string]any{"n": tt.value}}, Map: map[string]any{"n": tt.value}}
			sent.Inner = &native{Held: tt.value}
			want := native{Held: []any{tt.want, map[string]any{"n": tt.want}}, Map: map[string]any{"n": tt.want}}
			want.Inner = &native{Held: tt.want}
			data, err := codec.Encode(sent)
			require.NoError(t, err)
			var got native
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			var converted throughJSON
			err = codec.Decode(data, &converted)
			require.NoError(t, err)
			assert.Equal(t, want, converted.native)
		})
	}
}

func TestGoPeersKeepTheSignOfZero(t *testing.T) {
	codec := newCodec(t, WithGoPeers())
	data, err := codec.Encode([]any{math.Copysign(0, -1)})
	require.NoError(t, err)
	var natively []any
	err = codec.Decode(data, &natively)
	require.NoError(t, err)
	var converted struct {
		Held   any         `json:"held"`
		Number json.Number `json:"number"`
	}
	data, err = codec.Encode(map[string]any{"held": math.Copysign(0, -1)})
	require.NoError(t, err)
	err = codec.Decode(data, &converted)
	require.NoError(t, err)
	for _, got := range []any{natively[0], converted.Held} {
		number, isFloat := got.(float64)
		require.True(t, isFloat)
		assert.True(t, math.Signbit(number))
	}
}

func TestGoPeersKeepJSON(t *testing.T) {
	type event struct {
		ID     uuid.UUID       `json:"id"`
		Data   json.RawMessage `json:"data"`
		Amount decimal         `json:"amount"`
	}
	// omitempty on a type with a JSON method sends the value through JSON.
	type omitting struct {
		event
		Extra json.RawMessage `json:"extra,omitempty"`
	}
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	codec := newCodec(t, WithGoPeers())
	for _, text := range []string{
		`{"n":1e400}`, `{"n":-1E-400}`, `{"n":0.12345678901234567891}`, `{"n":1.50,"m":2.0}`,
		`18446744073709551616`, `{"a":1,"a":2}`, `"\u00e9<>&"`, `[]`, `null`, `true`,
	} {
		t.Run(text, func(t *testing.T) {
			want := event{ID: id, Data: json.RawMessage(text), Amount: decimal{"1.50"}}
			data, err := codec.Encode(want)
			require.NoError(t, err)
			var got event
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			data, err = codec.Encode(omitting{event: want, Extra: json.RawMessage(text)})
			require.NoError(t, err)
			var converted omitting
			err = codec.Decode(data, &converted)
			require.NoError(t, err)
			assert.Equal(t, want.ID, converted.ID)
			assert.Equal(t, text, string(converted.Data))
			assert.Equal(t, text, string(converted.Extra))
		})
	}
	spaced := json.RawMessage("{ \"a\" :\t1.0 }")
	data, err := codec.Encode([]json.RawMessage{spaced})
	require.NoError(t, err)
	var got []json.RawMessage
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, []json.RawMessage{spaced}, got)
}

func TestGoPeersReadEmbeddedNumbersByTheirSpelling(t *testing.T) {
	codec := newCodec(t, WithGoPeers())
	data, err := codec.Encode(map[string]any{"data": json.RawMessage(`[1, 1.0, 1e2, 18446744073709551615, 18446744073709551616, 1e400, 1e-400, 0e-400]`)})
	require.NoError(t, err)
	beyond, _ := new(big.Int).SetString("18446744073709551616", 10)
	want := []any{int64(1), 1.0, 100.0, uint64(math.MaxUint64), beyond, json.Number("1e400"), json.Number("1e-400"), 0.0}
	var untyped any
	err = codec.Decode(data, &untyped)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"data": want}, untyped)
	var typed struct {
		Data []any `json:"data"`
	}
	err = codec.Decode(data, &typed)
	require.NoError(t, err)
	assert.Equal(t, want, typed.Data)
	text, err := codec.JSON(data, (*any)(nil))
	require.NoError(t, err)
	verbatim := []byte(`{"data":[1, 1.0, 1e2, 18446744073709551615, 18446744073709551616, 1e400, 1e-400, 0e-400]}`)
	assert.Equal(t, verbatim, text)
}

func TestGoPeersSendEveryJSONNumber(t *testing.T) {
	tests := []struct {
		number json.Number
		want   any
	}{
		{"5", int64(5)},
		{"", int64(0)},
		{"2.0", 2.0},
		{"1e3", 1000.0},
		{"0.12345678901234567891", 0.12345678901234568},
		{"9223372036854775808", uint64(math.MaxInt64 + 1)},
		{"1e400", json.Number("1e400")},
		{"-1.5E+400", json.Number("-1.5E+400")},
		{"1e-400", json.Number("1e-400")},
	}
	codec := newCodec(t, WithGoPeers())
	for _, tt := range tests {
		t.Run(string(tt.number), func(t *testing.T) {
			data, err := codec.Encode(map[string]any{"n": tt.number})
			require.NoError(t, err)
			var got map[string]any
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"n": tt.want}, got)
		})
	}
	_, err := codec.Encode([]any{json.Number("five")})
	require.ErrorContains(t, err, "five")
	_, err = codec.Encode([]any{json.Number(" 5")})
	require.Error(t, err)
}

// What an interface held before is the caller's, but for a pointer, which
// encoding/json decodes into.
func TestGoPeersDecodeIntoFilledTarget(t *testing.T) {
	type node struct {
		Next  *node `json:"-"`
		Value any   `json:"value"`
		Kept  any   `json:"kept"`
	}
	inner := &node{Kept: []byte{1}}
	outer := &node{Value: inner, Kept: time.Unix(0, 7)}
	outer.Next = outer
	inner.Next = outer
	codec := newCodec(t, WithGoPeers())
	data, err := codec.Encode(map[string]any{"value": map[string]any{"value": []any{3, 3.0}}})
	require.NoError(t, err)
	err = codec.Decode(data, outer)
	require.NoError(t, err)
	assert.Same(t, inner, outer.Value)
	assert.Equal(t, []any{int64(3), 3.0}, inner.Value)
	assert.Equal(t, []byte{1}, inner.Kept)
	assert.Equal(t, time.Unix(0, 7), outer.Kept)
}

func TestEmbeddedJSONIsChecked(t *testing.T) {
	embed := func(text string) wire.Tag {
		tagged := wire.Tag{Number: tagEmbeddedJSON, Content: []byte(text)}
		return tagged
	}
	peers := newCodec(t, WithGoPeers())
	strict := newCodec(t, WithGoPeers(), WithDisallowUnknownFields())
	type row struct {
		A      int             `json:"a"`
		Raw    json.RawMessage `json:"raw"`
		Number json.Number     `json:"number"`
	}
	for _, text := range []string{``, `1,"raw":2`, `{`, `1 2`, `nul`} {
		for name, document := range map[string]any{"a member": map[string]any{"a": embed(text)}, "raw": map[string]any{"raw": embed(text)}, "whole": embed(text)} {
			data, err := wire.Marshal(document)
			require.NoError(t, err)
			var typed row
			err = peers.Decode(data, &typed)
			require.Error(t, err, "%s %q", name, text)
			var untyped any
			err = peers.Decode(data, &untyped)
			require.Error(t, err, "%s %q", name, text)
		}
	}
	data, err := wire.Marshal(embed(`{"a":1,"b":2}`))
	require.NoError(t, err)
	var got row
	err = peers.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, 1, got.A)
	err = strict.Decode(data, &got)
	require.ErrorContains(t, err, `"b"`)
}

// Without the option the tag means nothing, so JSON cannot bypass the limits.
func TestEmbeddedJSONNeedsTheOption(t *testing.T) {
	data, err := newCodec(t, WithGoPeers()).Encode(struct{ A json.RawMessage }{json.RawMessage(`{"n":1}`)})
	require.NoError(t, err)
	codec := newCodec(t)
	var untyped any
	err = codec.Decode(data, &untyped)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"A": "eyJuIjoxfQ=="}, untyped)
	var typed struct{ A struct{ N int } }
	err = codec.Decode(data, &typed)
	require.Error(t, err)
}

func TestGoPeersExcludesExactNumbers(t *testing.T) {
	_, err := New(WithExactNumbers(), WithGoPeers())
	require.ErrorContains(t, err, "WithGoPeers")
}

// A json.Number is written as a number without changing what is beside it.
func TestJSONNumberKeepsNativeForms(t *testing.T) {
	type row struct {
		Declared json.Number  `json:"declared"`
		Omitted  json.Number  `json:"omitted,omitempty"`
		Pointer  *json.Number `json:"pointer"`
		Raw      []byte       `json:"raw"`
		Held     []any        `json:"held"`
	}
	number := json.Number("-3")
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	value := row{Declared: "1.5", Pointer: &number, Raw: []byte{1}, Held: []any{json.Number("7"), id, map[string]json.Number{"n": "1e2"}, "7"}}
	diagnosis := `{"raw": h'01', "held": [7, 37(h'0198a3c27a1e7c008000000000000001'), {"n": 100.0}, "7"], "pointer": -3, "declared": 1.5}`
	for _, codec := range []*Codec{newCodec(t), newCodec(t, WithExactNumbers()), newCodec(t, WithGoPeers())} {
		data, err := codec.Encode(value)
		require.NoError(t, err)
		shown, err := wire.Diagnose(data)
		require.NoError(t, err)
		assert.Equal(t, diagnosis, shown)
	}
}

// A type with a MarshalCBOR method can write any tag, the one that marks a
// json.Number too.
func TestJSONNumberBesideItsMark(t *testing.T) {
	for _, mark := range []string{"\xd9\xff\xff\x05", "\xd9\xff\xff\xa1\x61a\x01"} {
		data, err := newCodec(t).Encode([]any{wire.RawMessage(mark), json.Number("7")})
		require.NoError(t, err)
		assert.Equal(t, "\x82"+mark+"\x07", string(data))
	}
}

// A struct and its first field have one address.
func TestGoPeersSettleAStructBehindItsFirstField(t *testing.T) {
	type pair struct {
		First  any `json:"first"`
		Second any `json:"second"`
	}
	held := &pair{}
	target := struct {
		Field  *any        `json:"field"`
		Whole  *pair       `json:"whole"`
		Number json.Number `json:"number"`
	}{Field: &held.First, Whole: held}
	codec := newCodec(t, WithGoPeers())
	data, err := codec.Encode(map[string]any{"whole": map[string]any{"first": 1, "second": 2}})
	require.NoError(t, err)
	err = codec.Decode(data, &target)
	require.NoError(t, err)
	assert.Equal(t, &pair{First: int64(1), Second: int64(2)}, held)
}

// JSON writes 2.0 as 2, so a value that only encoding/json can write loses it.
func TestGoPeersThroughJSONWriteFloatsAsJSONDoes(t *testing.T) {
	codec := newCodec(t, WithGoPeers())
	data, err := codec.Encode(map[int]any{1: 2.0, 2: 2.5})
	require.NoError(t, err)
	var got map[int]any
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, map[int]any{1: int64(2), 2: 2.5}, got)
}
