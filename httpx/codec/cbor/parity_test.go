//go:build unit

package cbor

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	wire "github.com/fxamacker/cbor/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pointerJSON struct{ N int }

func (*pointerJSON) MarshalJSON() ([]byte, error) {
	text := []byte(`"pointer method"`)
	return text, nil
}

type pointerText struct{ N int }

func (*pointerText) MarshalText() ([]byte, error) {
	text := []byte("pointer method")
	return text, nil
}

type valueJSON struct{ N int }

func (valueJSON) MarshalJSON() ([]byte, error) {
	text := []byte(`{"z":1,"a":[1.5,null,true,12345678901234567890123]}`)
	return text, nil
}

type textKey string

func (k textKey) MarshalText() ([]byte, error) {
	text := []byte("key " + string(k))
	return text, nil
}

type (
	namedBytes []byte
	byteLike   uint8
	left       struct{ Shared, Left string }
	right      struct{ Shared, Right string }
	Exported   struct{ Inner string }
	node       struct {
		Name string  `json:"name"`
		Next []*node `json:"next,omitempty"`
	}
	stamped struct {
		time.Time
		Label string
	}
	zeroable  struct{ N int }
	plainTime time.Time
	blob      []byte
	readsJSON int
	hidden    int
)

func (blob) MarshalBinary() ([]byte, error) {
	data := []byte("binary form")
	return data, nil
}

func (readsJSON) MarshalText() ([]byte, error) {
	text := []byte("text form")
	return text, nil
}

func (*readsJSON) UnmarshalJSON(b []byte) error { return nil }
func (hidden) MarshalText() ([]byte, error) {
	text := []byte("embedded, not exported")
	return text, nil
}

func (z zeroable) IsZero() bool {
	result := z.N == 42
	return result
}

// TestEncodeMatchesJSON holds the codec to encoding/json's choice of fields,
// names and methods. Values are compared in their JSON forms.
func TestEncodeMatchesJSON(t *testing.T) {
	text := "x"
	at := time.Date(2026, 12, 31, 7, 0, 0, 123456000, time.UTC)
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	tests := []struct {
		name  string
		value any
	}{
		{"nil", nil},
		{"nil pointer", (*row)(nil)},
		{"scalars", struct {
			B bool
			I int8
			U uint64
			F float32
			G float64
			S string
		}{true, -5, math.MaxUint64, 1.5, 1e21, "é<>&"}},
		{"whole floats", []float64{0, 1, -3, 1e15}},
		{"omitted when empty", struct {
			A int            `json:"a,omitempty"`
			B []int          `json:"b,omitempty"`
			C map[string]int `json:"c,omitempty"`
			D struct{}       `json:"d,omitempty"`
			E *int           `json:"e,omitempty"`
			F float64        `json:"f,omitempty"`
			G [0]int         `json:"g,omitempty"`
			H string         `json:"h,omitempty"`
			I [2]int         `json:"i,omitempty"`
		}{B: []int{}, C: map[string]int{}}},
		{"omitted when zero", struct {
			A time.Time `json:"a,omitzero"`
			B zeroable  `json:"b,omitzero"`
			C zeroable  `json:"c,omitzero"`
			D []int     `json:"d,omitzero"`
		}{B: zeroable{42}, D: []int{}}},
		{"nil containers", struct {
			S []int
			M map[string]int
			B []byte
			P *int
		}{}},
		{"tag names", struct {
			A int `json:"-"`
			//lint:ignore SA5008 encoding/json names this field "-"
			B int `json:"-,"` //nolint:staticcheck // as the line above
			C int `json:",omitempty"`
			D int `json:"d e"`
			//lint:ignore SA5008 encoding/json ignores this name
			E int `json:"bad\"name"` //nolint:staticcheck // as the line above
			F int `json:"naïve"`
			g int
		}{1, 2, 3, 4, 5, 6, 7}},
		{"string option", struct {
			N int64 `json:"n,string"`
			B bool  `json:"b,string"`
		}{1 << 60, true}},
		{"string option on an integer", struct {
			N int64  `json:"n,string"`
			P *uint8 `json:"p,omitempty,string"`
			Q *int   `json:"q,string"`
			S status `json:"s,string"`
		}{N: math.MinInt64, P: new(uint8)}},
		{"omitted when empty, with a method", struct {
			Raw   json.RawMessage `json:"raw,omitempty"`
			Zero  status          `json:"zero,omitempty"`
			List  jsonList        `json:"list,omitempty"`
			Addr  netip.Addr      `json:"addr,omitempty"`
			Held  json.Marshaler  `json:"held,omitempty"`
			Price decimal         `json:"price,omitempty"`
		}{}},
		{"kept when not empty, with a method", struct {
			Raw  json.RawMessage `json:"raw,omitempty"`
			One  status          `json:"one,omitempty"`
			List jsonList        `json:"list,omitempty"`
			Addr netip.Addr      `json:"addr,omitempty"`
		}{json.RawMessage(`{"a":1}`), 1, jsonList{1}, netip.MustParseAddr("192.0.2.1")}},
		{"cbor tags are ignored", struct {
			A int `json:"a" cbor:"other"`
			B int `cbor:"-"`
			C int `cbor:"1,keyasint"`
		}{1, 2, 3}},
		{"embedded", struct {
			left
			Exported
			Own string
		}{left{"s", "l"}, Exported{"i"}, "o"}},
		{"embedded names that clash", struct {
			left
			right
		}{left{"s", "l"}, right{"s", "r"}}},
		{"embedded under a name", struct {
			Exported `json:"named"`
		}{Exported{"i"}}},
		{"nil embedded pointer", struct {
			*Exported
			N int
		}{N: 1}},
		{"embedded method", stamped{at, "l"}},
		{"recursive", node{Name: "a", Next: []*node{{Name: "b"}}}},
		{"pointer JSON method on a value", struct{ V pointerJSON }{pointerJSON{1}}},
		{"pointer JSON method on a pointer", struct{ V *pointerJSON }{&pointerJSON{1}}},
		{"pointer JSON method in a slice", []pointerJSON{{1}}},
		{"pointer JSON method through a pointer", &struct{ V pointerJSON }{pointerJSON{1}}},
		{"pointer text method on a value", struct{ V pointerText }{pointerText{1}}},
		{"pointer text method on a pointer", struct{ V *pointerText }{&pointerText{1}}},
		{"JSON method", struct{ V valueJSON }{}},
		{"nil pointer with a method", struct{ V *valueJSON }{}},
		{"raw JSON", struct{ V json.RawMessage }{json.RawMessage(`{"b":[1,2.5]}`)}},
		{"JSON numbers", []json.Number{"1", "-0", "2.50", "1e3", "123456789012345678901234567890"}},
		{"big integers", []*big.Int{big.NewInt(-7), new(big.Int).Lsh(big.NewInt(1), 100)}},
		{"integer keys", map[int]string{1: "a", -2: "b"}},
		{"text keys", map[textKey]int{"a": 1}},
		{"byte forms", struct {
			A []byte
			B namedBytes
			C [3]byte
			D []byteLike
			E *[]byte
		}{[]byte{1}, namedBytes{2}, [3]byte{3, 4, 5}, []byteLike{6}, &[]byte{7}}},
		{"UUIDs", struct {
			A uuid.UUID
			B *uuid.UUID
			C []uuid.UUID
			D map[string]uuid.UUID
			E uuid.NullUUID
		}{id, &id, []uuid.UUID{id}, map[string]uuid.UUID{"a": id}, uuid.NullUUID{UUID: id, Valid: true}}},
		{"times", struct {
			A time.Time
			B *time.Time
			C []time.Time
			D time.Duration
		}{at, &at, []time.Time{at}, time.Second}},
		{"times before 1970", []time.Time{time.Date(1969, 12, 31, 23, 59, 59, 999999000, time.UTC)}},
		{"times no float holds", []time.Time{at, time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)}},
		{"addresses", struct {
			A netip.Addr
			B netip.Prefix
		}{netip.MustParseAddr("2001:db8::1"), netip.MustParsePrefix("192.0.2.0/24")}},
		{"an address beside a UUID", struct {
			A netip.Addr
			B uuid.UUID
		}{netip.MustParseAddr("192.0.2.1"), id}},
		{"any", map[string]any{"a": []any{1, "b", nil, at, id, []byte{1}, &text}}},
		{"invalid UTF-8", struct{ S string }{"a\xffb"}},
		{"invalid UTF-8 in a long string", []string{strings.Repeat("é", 200), strings.Repeat("a", 70000) + "\xff"}},
		{"named time", struct{ T plainTime }{plainTime(at)}},
		{"binary method only", struct{ B blob }{blob{1}}},
		{"text method with UnmarshalJSON", readsJSON(1)},
		{"address of a URL", struct{ U url.URL }{url.URL{Scheme: "https", Host: "example.com"}}},
		{"unexported embedded number", struct {
			hidden
			N int
		}{1, 2}},
		{"decimals", []decimal{{"1.50"}, {"-2"}}},
		{"a decimal beside a text type", struct {
			D decimal
			S status
			U uuid.UUID
			T time.Time
		}{decimal{"1.50"}, 1, id, at}},
		{"structs behind an any", []struct{ V any }{{node{Name: "a"}}, {stamped{at, "l"}}, {&pointerJSON{1}}, {pointerText{1}}, {json.Number("5")}}},
		{"typed containers of any", map[string][]any{"a": {id, map[int]any{1: at}}}},
		{"a type that only writes JSON", onlyWrites{At: at, Value: id}},
		{"a type that only reads JSON", onlyReads{At: at, Value: id}},
		{"a big integer by value", struct{ V big.Int }{*big.NewInt(5)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, err := json.Marshal(tt.value)
			require.NoError(t, err)
			for _, codec := range []*Codec{newCodec(t), newCodec(t, WithGoPeers())} {
				data, err := codec.Encode(tt.value)
				require.NoError(t, err)
				var g *guard
				if tt.value != nil {
					g = codec.shapeOf(reflect.TypeOf(tt.value), true).guard
				}
				got, err := codec.settings.toJSON(codec.document).convert(nil, data, g)
				require.NoError(t, err)
				assert.JSONEq(t, string(want), string(got))
			}
		})
	}
}

type level int

func (l *level) UnmarshalText(b []byte) error {
	if string(b) != "low" {
		err := errors.New("unknown level")
		return err
	}
	*l = 1
	return nil
}

// grade is a byte, which the library stores in a list without its method.
type grade uint8

func (g *grade) UnmarshalText(b []byte) error {
	if string(b) != "a" {
		err := errors.New("unknown grade")
		return err
	}
	*g = 1
	return nil
}

// jsonList is a slice with a JSON method of its own.
type jsonList []int

func (l jsonList) MarshalJSON() ([]byte, error) {
	text := fmt.Appendf(nil, `{"length":%d}`, len(l))
	return text, nil
}

// onlyWrites and onlyReads each have a JSON method for one direction.
type onlyWrites struct {
	At    time.Time
	Value any
}

func (w onlyWrites) MarshalJSON() ([]byte, error) {
	text, err := json.Marshal(map[string]any{"At": w.At, "Value": w.Value, "Extra": 1})
	return text, err
}

type onlyReads struct {
	At    time.Time
	Value any
}

func (r *onlyReads) UnmarshalJSON([]byte) error {
	r.At = time.Date(2026, 1, 1, 0, 0, 0, 7, time.UTC)
	r.Value = int64(5)
	return nil
}

func newTarget[T any]() any {
	target := new(T)
	return target
}

type decodeCase struct {
	name string
	// value is what the document holds, in the library's own forms.
	value any
	// target makes the value to decode into.
	target func() any
}

// TestDecodeMatchesJSON holds the codec to what encoding/json reads from the
// same document in its JSON forms, errors included.
func TestDecodeMatchesJSON(t *testing.T) {
	id := uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001")
	nativeID := wire.Tag{Number: tagUUID, Content: id[:]}
	nativeTime := wire.Tag{Number: 1, Content: 1798700400.000001}
	huge := new(big.Int).Lsh(big.NewInt(1), 2000)
	type levels struct {
		Level level            `json:"level"`
		List  []*level         `json:"list"`
		By    map[string]level `json:"by"`
		Other string           `json:"other"`
		left
	}
	type envelope struct {
		Data any `json:"data"`
	}
	type ids struct {
		ID  uuid.UUID
		Raw []byte
	}
	tests := []decodeCase{
		{"forms in an any", map[string]any{"i": -5, "u": uint64(math.MaxUint64), "f": 1.5, "b": []byte{1}, "id": nativeID, "t": nativeTime, "n": nil, "l": []any{1, nativeID}, "big": big.NewInt(7)}, newTarget[any]},
		{"forms in typed containers of any", map[string]any{"a": []any{1, nativeID}}, newTarget[map[string][]any]},
		{"an unknown tag in an any", []any{wire.Tag{Number: 9999, Content: []byte{1}}, wire.Tag{Number: 9999}}, newTarget[any]},
		{"an integer beyond float64 in an any", huge, newTarget[any]},
		{"a simple value in an any", wire.SimpleValue(99), newTarget[any]},
		{"a year JSON has no form for", wire.Tag{Number: 1, Content: int64(300000000000)}, newTarget[any]},
		{"a pointer in an any", map[string]any{"data": map[string]any{"name": "a"}}, func() any {
			target := &envelope{Data: new(node)}
			return target
		}},
		{"a value in an any", map[string]any{"data": 5}, func() any {
			target := &envelope{Data: "old"}
			return target
		}},
		{"null over a value in an any", map[string]any{"data": nil}, func() any {
			target := &envelope{Data: "old"}
			return target
		}},
		{"an interface with a method", []any{5}, newTarget[[]error]},
		{"text for a text type", map[string]any{"level": "low", "list": []string{"low"}, "by": map[string]string{"a": "low"}}, newTarget[levels]},
		{"null for a text type", map[string]any{"level": nil, "list": []any{nil}}, newTarget[levels]},
		{"a number for a text type", map[string]any{"level": 99}, newTarget[levels]},
		{"a number for a text type under another case", map[string]any{"LEVEL": 99}, newTarget[levels]},
		{"a number for a text type in a list", map[string]any{"list": []int{99}}, newTarget[levels]},
		{"a number for a text type in a map", map[string]any{"other": "x", "by": map[string]int{"a": 99}}, newTarget[levels]},
		{"a tagged number for a text type", map[string]any{"level": wire.Tag{Number: 9999, Content: 99}}, newTarget[levels]},
		{"a map for an address", map[string]int{"a": 1}, newTarget[netip.Addr]},
		{"bytes for a slice with a text method", []byte{192, 0, 2, 1}, newTarget[net.IP]},
		{"a UUID beside bytes", map[string]any{"ID": nativeID, "Raw": []byte{1, 2}}, newTarget[ids]},
		{"a UUID as text", map[string]any{"ID": id.String()}, newTarget[ids]},
		{"a UUID as numbers", map[string]any{"ID": []int{1, 2}}, newTarget[ids]},
		{"a short UUID", map[string]any{"ID": wire.Tag{Number: tagUUID, Content: []byte{1, 2}}}, newTarget[ids]},
		{"a UUID without its tag", map[string]any{"ID": id[:]}, newTarget[ids]},
		{"a recursive type", map[string]any{"name": "a", "next": []any{map[string]any{"name": "b"}}}, newTarget[node]},
		{"a type that only writes JSON", map[string]any{"At": nativeTime, "Value": 7}, newTarget[onlyWrites]},
		{"a type that only reads JSON", []any{map[string]any{"At": nativeTime, "Value": 7}}, newTarget[[]onlyReads]},
		{"values the document leaves alone", map[string]any{"Label": "new"}, func() any {
			target := &struct {
				At    time.Time
				Any   any
				Label string
			}{time.Date(2026, 1, 1, 0, 0, 0, 7, time.UTC), int64(5), "old"}
			return target
		}},
		{"a byte array", map[string]any{"Hash": []int{1, 2, 3, 4}}, newTarget[struct{ Hash [4]byte }]},
		{"a pointer to a byte array", map[string]any{"Hash": []int{1, 2, 3}}, newTarget[struct{ Hash *[4]byte }]},
		{"bytes of a type with text", "AQI=", newTarget[[]grade]},
		{"text for a list of byte types", []string{"a", "a"}, newTarget[[]grade]},
		{"numbers for a list of byte types", []int{1, 2}, newTarget[[]grade]},
		{"numbers for an array of byte types", []int{1, 2}, newTarget[[2]grade]},
		{"text for bytes", map[string]any{"Raw": "AQI="}, newTarget[ids]},
		{"a decimal", []string{"1.50"}, newTarget[[]decimal]},
		{"a whole float for an integer", 5.0, newTarget[int]},
		{"a fraction for an integer", 5.5, newTarget[int]},
		{"a number that overflows", 300, newTarget[int8]},
		{"a list for a struct", []int{1}, newTarget[node]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := newCodec(t)
			data, err := wire.Marshal(tt.value)
			require.NoError(t, err)
			text, err := codec.settings.toJSON(codec.document).convert(nil, data, nil)
			want := tt.target()
			if err == nil {
				err = json.Unmarshal(text, want)
			}
			got := tt.target()
			gotErr := codec.Decode(data, got)
			if err != nil {
				assert.Error(t, gotErr)
				return
			}
			require.NoError(t, gotErr)
			assert.Equal(t, want, got)
		})
	}
	for _, tt := range tests {
		t.Run("go peers/"+tt.name, func(t *testing.T) {
			codec := newCodec(t, WithGoPeers())
			data, err := wire.Marshal(tt.value)
			require.NoError(t, err)
			text, err := codec.settings.toJSON(codec.document).convert(nil, data, nil)
			want := tt.target()
			if err == nil {
				err = json.Unmarshal(text, want)
			}
			if tt.name == "an integer beyond float64 in an any" {
				t.Skip("an interface receives it as a *big.Int")
			}
			documents := map[string][]byte{"native": data}
			if text != nil {
				documents["embedded"] = appendEmbedded(nil, text)
				documents["embedded members"] = embedMembers(t, text)
			}
			for form, document := range documents {
				got := tt.target()
				gotErr := codec.Decode(document, got)
				if err != nil {
					require.Error(t, gotErr, form)
					continue
				}
				require.NoError(t, gotErr, form)
				// The numbers behind an interface differ in type, not in value.
				wantText, err := json.Marshal(want)
				require.NoError(t, err)
				gotText, err := json.Marshal(got)
				require.NoError(t, err)
				assert.JSONEq(t, string(wantText), string(gotText), form)
			}
		})
	}
}

// embedMembers returns the document of text with the JSON of each member of its
// object, or of each element of its array, embedded.
func embedMembers(t *testing.T, text []byte) []byte {
	t.Helper()
	embed := func(member json.RawMessage) any {
		tagged := wire.Tag{Number: tagEmbeddedJSON, Content: []byte(member)}
		return tagged
	}
	var value any
	var object map[string]json.RawMessage
	var array []json.RawMessage
	switch {
	case json.Unmarshal(text, &object) == nil && object != nil:
		members := map[string]any{}
		for name, member := range object {
			members[name] = embed(member)
		}
		value = members
	case json.Unmarshal(text, &array) == nil && array != nil:
		elements := []any{}
		for _, element := range array {
			elements = append(elements, embed(element))
		}
		value = elements
	default:
		value = embed(text)
	}
	data, err := wire.Marshal(value)
	require.NoError(t, err)
	return data
}

// A type may write CBOR of its own, with lengths the library does not use.
func TestEncodeAcceptsIndefiniteLengths(t *testing.T) {
	id := uuid.MustParse("0197f1c2-7c5e-7a10-8a7e-0123456789ab")
	chunkedID := wire.RawMessage{0xd8, tagUUID, 0x5f, 0x50}
	chunkedID = append(chunkedID, id[:]...)
	chunkedID = append(chunkedID, breakCode)
	value := []any{wire.RawMessage{0x7f, 0x61, 'a', 0x61, 'b', 0xff}, wire.RawMessage{0x9f, 0x01, 0xff}, chunkedID}
	codec := newCodec(t)
	data, err := codec.Encode(value)
	require.NoError(t, err)
	var got any
	err = codec.Decode(data, &got)
	require.NoError(t, err)
	assert.Equal(t, []any{"ab", []any{1.0}, id.String()}, got)
}

func TestEncodeRefusesWhatJSONRefuses(t *testing.T) {
	for name, value := range map[string]any{
		"NaN":               math.NaN(),
		"infinity":          struct{ F float64 }{math.Inf(1)},
		"channel":           struct{ C chan int }{make(chan int)},
		"function":          func() {},
		"NaN behind an any": map[string]any{"f": math.NaN()},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := json.Marshal(value)
			require.Error(t, err)
			_, err = newCodec(t).Encode(value)
			assert.Error(t, err)
		})
	}
}

// These native forms carry something other than the JSON document does.
func TestNativeFormsThatDiffer(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"zero time", time.Time{}, "null"},
		{"float32", float32(1.1), "1.100000023841858"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := newCodec(t)
			data, err := codec.Encode(tt.value)
			require.NoError(t, err)
			got, err := codec.settings.toJSON(codec.document).convert(nil, data, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}
