//go:build unit

package cbor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/netip"
	"testing"
	"time"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secret = "the real value"

type jsonRedacted struct{}

func (jsonRedacted) MarshalJSON() ([]byte, error) {
	text := []byte(`"[redacted]"`)
	return text, nil
}

func (jsonRedacted) MarshalText() ([]byte, error) {
	text := []byte(secret)
	return text, nil
}

func (jsonRedacted) MarshalBinary() ([]byte, error) {
	data := []byte(secret)
	return data, nil
}

type textRedacted struct{}

func (textRedacted) MarshalText() ([]byte, error) {
	text := []byte("[redacted]")
	return text, nil
}

func (textRedacted) MarshalBinary() ([]byte, error) {
	data := []byte(secret)
	return data, nil
}

type fieldHidden struct {
	Name string `json:"name"`
	Key  string `json:"-"`
}

func (f fieldHidden) MarshalBinary() ([]byte, error) {
	data := []byte(f.Key)
	return data, nil
}

type status int

func (status) MarshalText() ([]byte, error) {
	text := []byte("active")
	return text, nil
}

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
	require.NoError(t, err)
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
		{"behind an interface with a method", struct{ S json.Marshaler }{jsonRedacted{}}},
		{"behind an any in a struct in a slice", []struct{ S any }{{1}, {textRedacted{}}}},
		{"behind a pointer in an any", struct{ S any }{&fieldHidden{Name: "a", Key: secret}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := newCodec(t).Encode(tt.value)
			require.NoError(t, err)
			assert.NotContains(t, string(data), secret)
			want, err := json.Marshal(tt.value)
			require.NoError(t, err)
			var document any
			err = newCodec(t).Decode(data, &document)
			require.NoError(t, err)
			got, err := json.Marshal(document)
			require.NoError(t, err)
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
			require.NoError(t, err)
			var got row
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, newRow(), got)

			// A type that takes the JSON route reads a native document.
			var fromNative looseRow
			err = codec.Decode(data, &fromNative)
			require.NoError(t, err)
			assert.Equal(t, newRow(), fromNative.row)

			data, err = codec.Encode(loose)
			require.NoError(t, err)
			var gotLoose looseRow
			err = codec.Decode(data, &gotLoose)
			require.NoError(t, err)
			assert.Equal(t, loose, gotLoose)

			// And a native type reads a document of JSON forms.
			var fromJSONForms row
			err = codec.Decode(data, &fromJSONForms)
			require.NoError(t, err)
			assert.Equal(t, newRow(), fromJSONForms)
		})
	}
}

func TestTimesAreExactToTheMicrosecond(t *testing.T) {
	tests := []struct {
		at   time.Time
		want string
	}{
		{time.Date(1, 1, 1, 0, 0, 0, 1000, time.UTC), `0("0001-01-01T00:00:00.000001Z")`},
		{time.Date(1600, 1, 1, 0, 0, 0, 123456000, time.UTC), `0("1600-01-01T00:00:00.123456Z")`},
		{time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC), "1(-11676096000)"},
		{time.Date(1700, 1, 1, 0, 0, 0, 1000, time.UTC), "1(-8520335999.999999)"},
		{time.Date(1969, 12, 31, 23, 59, 59, 999999000, time.UTC), "1(-0.0000010000000000287557)"},
		{time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), "1(0)"},
		{time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC), "1(1798700400)"},
		{time.Date(2026, 12, 31, 7, 0, 0, 123457000, time.UTC), "1(1798700400.123457)"},
		{time.Date(2241, 12, 31, 0, 0, 0, 123456000, time.UTC), "1(8583408000.123456)"},
		{time.Unix(1<<33-1, 999999000).UTC(), "1(8589934591.999999)"},
		{time.Unix(1<<33, 1000).UTC(), `0("2242-03-16T12:56:32.000001Z")`},
		{time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), "1(253402300799)"},
		{time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC), `0("9999-12-31T23:59:59.999999Z")`},
	}
	codec := newCodec(t)
	for _, tt := range tests {
		t.Run(tt.at.Format(time.RFC3339Nano), func(t *testing.T) {
			data, err := codec.Encode(tt.at)
			require.NoError(t, err)
			shown, err := wire.Diagnose(data)
			require.NoError(t, err)
			assert.Equal(t, tt.want, shown)
			var got time.Time
			err = codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, tt.at, got)
			var untyped any
			err = codec.Decode(data, &untyped)
			require.NoError(t, err)
			assert.Equal(t, tt.at.Format(time.RFC3339Nano), untyped)
		})
	}
}

// A time that no float holds takes its text form, and the times beside it with
// it. Nothing else does.
func TestEncodeWritesATimeNoFloatHolds(t *testing.T) {
	type row struct {
		ID    uuid.UUID
		From  time.Time
		Until any
	}
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	from := time.Date(2026, 12, 31, 7, 0, 0, 123456000, time.UTC)
	until := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	data, err := newCodec(t).Encode(row{id, from, until})
	require.NoError(t, err)
	shown, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Equal(t, `{"ID": 37(h'0198a3c27a1e7c008000000000000001'), "From": 0("2026-12-31T07:00:00.123456Z"), `+
		`"Until": 0("9999-12-31T23:59:59.999999Z")}`, shown)
}

func TestTextFormsKeepNanoseconds(t *testing.T) {
	type event struct {
		At   time.Time
		Held any
		Raw  []byte
	}
	at := time.Date(2026, 12, 31, 7, 0, 0, 123456789, time.UTC)
	codec := newCodec(t, WithTextForms())
	data, err := codec.Encode(event{At: at, Held: at, Raw: []byte{majorTag<<5 | tagEpoch, 0xfb}})
	require.NoError(t, err)
	var got event
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, at, got.At)
	assert.Equal(t, "2026-12-31T07:00:00.123456789Z", got.Held)
}

func TestEncodeUsesNativeForms(t *testing.T) {
	data, err := newCodec(t).Encode(newRow())
	require.NoError(t, err)
	text, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Contains(t, text, `"id": 37(h'0198a3c27a1e7c008000000000000001')`)
	assert.Contains(t, text, `"at": 1(`)
	assert.Contains(t, text, `"raw": h'010203'`)
	assert.Contains(t, text, `"n": 4611686018427387905`)
	assert.Contains(t, text, `"status": "active"`)
}

// decimal has the methods decimal types commonly have.
type decimal struct{ digits string }

func (d decimal) MarshalJSON() ([]byte, error) {
	text := []byte(`"` + d.digits + `"`)
	return text, nil
}

func (d decimal) MarshalText() ([]byte, error) {
	text := []byte(d.digits)
	return text, nil
}

func (d decimal) MarshalBinary() ([]byte, error) {
	data := []byte{1}
	return data, nil
}

func (d *decimal) UnmarshalJSON(b []byte) error {
	err := json.Unmarshal(b, &d.digits)
	return err
}

// ulid is an identifier of 16 bytes that is not a UUID.
type ulid [16]byte

func (u ulid) MarshalText() ([]byte, error) {
	text := fmt.Appendf(nil, "%026d", u[15])
	return text, nil
}

func (u ulid) MarshalBinary() ([]byte, error) {
	data := u[:]
	return data, nil
}

// The form of a value depends on what is beside it, and behind its interfaces.
func TestEncodeForms(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	const nativeID = "37(h'0198a3c27a1e7c008000000000000001')"
	const textID = `"0198a3c2-7a1e-7c00-8000-000000000001"`
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"any", []any{id, at, []byte{1}}, "[" + nativeID + ", 1(1), h'01']"},
		{"beside a decimal", []any{id, decimal{"1.50"}}, "[" + nativeID + `, "1.50"]`},
		{"beside a text type", []any{id, status(1)}, "[" + nativeID + `, "active"]`},
		{"beside an address", []any{id, at, netip.MustParseAddr("192.0.2.1")}, "[" + textID + `, 1(1), "192.0.2.1"]`},
		{"beside a byte array", []any{id, [1]byte{2}}, "[" + nativeID + ", [2]]"},
		{"decimal and text type", []any{id, at, decimal{"1.50"}, status(1)}, "[" + textID + `, "1970-01-01T00:00:01Z", "1.50", "active"]`},
		{"16 bytes that are no UUID", ulid{15: 7}, `"00000000000000000000000007"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := newCodec(t).Encode(tt.value)
			require.NoError(t, err)
			text, err := wire.Diagnose(data)
			require.NoError(t, err)
			assert.Equal(t, tt.want, text)
		})
	}
}

type loop struct {
	Name string
	Next *loop
	Any  any
}

func TestEncodeRefusesCycles(t *testing.T) {
	typed := &loop{}
	typed.Next = typed
	held := &loop{}
	held.Any = []any{held}
	keyed := map[string]any{}
	keyed["self"] = keyed
	for name, value := range map[string]any{"through a type": typed, "through an any": held, "through a map": keyed} {
		t.Run(name, func(t *testing.T) {
			_, err := newCodec(t).Encode(value)
			assert.ErrorContains(t, err, "cycle")
		})
	}
}

func TestDecodeIntoCycle(t *testing.T) {
	target := &loop{}
	target.Next = target
	codec := newCodec(t)
	data, err := codec.Encode(map[string]string{"Name": "a"})
	require.NoError(t, err)
	err = codec.Decode(data, target)
	require.NoError(t, err)
	assert.Equal(t, "a", target.Name)
}

func longMapWithDuplicate() []byte {
	data := []byte{0xb8, 40}
	for i := range 40 {
		data = append(data, 0x61, byte('A'+i%39), 0x00)
	}
	return data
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
		{"duplicate key in a long map", longMapWithDuplicate()},
		{"duplicate key in another map's value", []byte{0xa1, 0x61, 'a', 0xa2, 0x61, 'b', 0x01, 0x61, 'b', 0x02}},
		{"key that is not text", []byte{0xa1, 0x01, 0x02}},
		{"text that is not UTF-8", []byte{0x62, 0xc3, 0x28}},
		{"big integer that is not bytes", []byte{0xc2, 0x01}},
		{"time that is not a number", []byte{0xc1, 0x61, 'a'}},
		{"trailing data", []byte{0x01, 0x01}},
		{"NaN", []byte{0xf9, 0x7e, 0x00}},
		{"infinity", []byte{0xf9, 0x7c, 0x00}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := newCodec(t)
			var document any
			err := codec.Decode(tt.data, &document)
			require.Error(t, err)
			_, err = codec.settings.toJSON(codec.document).convert(nil, tt.data, nil)
			assert.Error(t, err)
		})
	}
}

// inner and quotedRow have integers that encoding/json reads in quotes only.
type inner struct {
	Serial int64 `json:"serial,string"`
}

type quotedRow struct {
	inner
	ID     uuid.UUID        `json:"id"`
	At     time.Time        `json:"at"`
	Low    int64            `json:"low,string"`
	High   *uint64          `json:"high,string"`
	Raw    []byte           `json:"raw"`
	Rows   []inner          `json:"rows"`
	Named  map[string]inner `json:"named"`
	Plain  int64            `json:"plain"`
	Absent *int64           `json:"absent,string"`
}

func newQuotedRow() quotedRow {
	high := uint64(math.MaxUint64)
	row := quotedRow{
		inner: inner{math.MaxInt64},
		ID:    uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001"),
		At:    time.Date(2026, 12, 31, 7, 0, 0, 123456000, time.UTC),
		Low:   math.MinInt64,
		High:  &high,
		Raw:   []byte{1, 2},
		Rows:  []inner{{1}, {-2}},
		Named: map[string]inner{"a": {3}},
		Plain: 4,
	}
	return row
}

func TestLimitsBoundADocument(t *testing.T) {
	nested := func(levels int) []byte {
		// Arrays of one element, the innermost empty.
		document := append(bytes.Repeat([]byte{0x81}, levels-1), 0x80)
		return document
	}
	array := func(items int) []byte {
		document := append([]byte{0x98, byte(items)}, make([]byte, items)...)
		return document
	}
	object := func(pairs int) []byte {
		document := []byte{0xb8, byte(pairs)}
		for i := range pairs {
			document = append(document, 0x62, 'k', byte('0'+i), 0x00)
		}
		return document
	}
	tests := []struct {
		name            string
		option          Option
		within, outside []byte
	}{
		{"WithMaxDepth", WithMaxDepth(4), nested(4), nested(5)},
		{"WithMaxDepth above the default", WithMaxDepth(40), nested(40), nested(41)},
		{"WithMaxItems of an array", WithMaxItems(24), array(24), array(25)},
		{"WithMaxItems of a map", WithMaxItems(24), object(24), object(25)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := newCodec(t, tt.option)
			var got any
			err := codec.Decode(tt.within, &got)
			require.NoError(t, err)
			err = codec.Decode(tt.outside, &got)
			require.Error(t, err)
		})
	}
}

func TestNewRefusesALimitOutOfRange(t *testing.T) {
	tests := []struct {
		option Option
		want   string
	}{
		{WithMaxDepth(0), "WithMaxDepth must be within [4, 65535], got 0"},
		{WithMaxDepth(3), "WithMaxDepth must be within [4, 65535], got 3"},
		{WithMaxDepth(65536), "WithMaxDepth must be within [4, 65535], got 65536"},
		{WithMaxItems(0), "WithMaxItems must be within [16, 2147483647], got 0"},
		{WithMaxItems(-1), "WithMaxItems must be within [16, 2147483647], got -1"},
	}
	for _, tt := range tests {
		_, err := New(tt.option)
		require.EqualError(t, err, tt.want)
	}
}

func TestQuotedIntegersKeepNativeForms(t *testing.T) {
	type quoted struct {
		ID    uuid.UUID `json:"id"`
		At    time.Time `json:"at"`
		Count int64     `json:"count,string"`
	}
	row := newQuotedRow()
	data, err := newCodec(t).Encode(quoted{row.ID, row.At.Truncate(time.Second), 7})
	require.NoError(t, err)
	shown, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Equal(t, `{"id": 37(h'0198a3c27a1e7c008000000000000001'), "at": 1(1798700400), "count": 7}`, shown)
}

// A document can hold an integer in quotes, as v0.1.0 wrote it, or beside
// something that sends the whole document through JSON.
func TestQuotedIntegersAreReadInBothForms(t *testing.T) {
	codec := newCodec(t)
	row := newQuotedRow()
	native, err := codec.Encode(row)
	require.NoError(t, err)
	text, err := newCodec(t).encodeDocument(row)
	require.NoError(t, err)
	mixed := map[string]any{}
	err = wire.Unmarshal(native, &mixed)
	require.NoError(t, err)
	mixed["raw"] = "AQI="
	mixed["id"] = row.ID.String()
	mixed["at"] = wire.Tag{Number: tagEpoch, Content: float64(row.At.UnixMicro()) / 1e6}
	beside, err := wire.Marshal(mixed)
	require.NoError(t, err)
	for name, data := range map[string][]byte{"native": native, "text": text, "beside text for bytes": beside} {
		t.Run(name, func(t *testing.T) {
			var got quotedRow
			err := codec.Decode(data, &got)
			require.NoError(t, err)
			assert.Equal(t, row, got)
			// A json.Number sends this target through JSON.
			type wide struct {
				quotedRow
				Number json.Number `json:"number"`
			}
			var other wide
			err = codec.Decode(data, &other)
			require.NoError(t, err)
			assert.Equal(t, row, other.quotedRow)
		})
	}
}

func TestQuotedIntegersRefuseOtherValues(t *testing.T) {
	codec := newCodec(t)
	for name, value := range map[string]any{
		"words": "seven", "a fraction": 7.5, "a bool": true, "too large": uint64(math.MaxUint64), "a list": []int{1},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := wire.Marshal(map[string]any{"serial": value})
			require.NoError(t, err)
			var got inner
			err = codec.Decode(data, &got)
			assert.Error(t, err)
		})
	}
}

// readsQuoted reads itself with encoding/json, which wants the quotes.
type readsQuoted struct{ Row inner }

func (r *readsQuoted) UnmarshalJSON(text []byte) error {
	var fields map[string]inner
	err := json.Unmarshal(text, &fields)
	r.Row = fields["Row"]
	return err
}

func TestQuotedIntegersInATypeThatReadsJSON(t *testing.T) {
	codec := newCodec(t)
	for _, value := range []any{readsQuoted{inner{5}}, struct{ Held any }{readsQuoted{inner{5}}}} {
		data, err := codec.Encode(value)
		require.NoError(t, err)
		shown, err := wire.Diagnose(data)
		require.NoError(t, err)
		assert.Contains(t, shown, `"serial": "5"`)
	}
	data, err := codec.Encode(readsQuoted{inner{5}})
	require.NoError(t, err)
	var got readsQuoted
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, readsQuoted{inner{5}}, got)
}

func TestOmitEmptyKeepsNativeForms(t *testing.T) {
	type row struct {
		ID   uuid.UUID  `json:"id,omitempty"`
		At   time.Time  `json:"at,omitempty"`
		Next *uuid.UUID `json:"next,omitempty"`
		Held any        `json:"held,omitempty"`
	}
	full := newQuotedRow()
	data, err := newCodec(t).Encode(row{ID: full.ID, At: full.At.Truncate(time.Second)})
	require.NoError(t, err)
	shown, err := wire.Diagnose(data)
	require.NoError(t, err)
	assert.Equal(t, `{"id": 37(h'0198a3c27a1e7c008000000000000001'), "at": 1(1798700400)}`, shown)
}
