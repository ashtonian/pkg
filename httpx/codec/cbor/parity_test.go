//go:build unit

package cbor

import (
	"encoding/json"
	"math"
	"math/big"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

type pointerJSON struct{ N int }

func (*pointerJSON) MarshalJSON() ([]byte, error) { return []byte(`"pointer method"`), nil }

type pointerText struct{ N int }

func (*pointerText) MarshalText() ([]byte, error) { return []byte("pointer method"), nil }

type valueJSON struct{ N int }

func (valueJSON) MarshalJSON() ([]byte, error) {
	return []byte(`{"z":1,"a":[1.5,null,true,12345678901234567890123]}`), nil
}

type textKey string

func (k textKey) MarshalText() ([]byte, error) { return []byte("key " + string(k)), nil }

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
	zeroable struct{ N int }
)

func (z zeroable) IsZero() bool { return z.N == 42 }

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
			B int `json:"-,"`
			C int `json:",omitempty"`
			D int `json:"d e"`
			E int `json:"bad\"name"`
			F int `json:"naïve"`
			g int
		}{1, 2, 3, 4, 5, 6, 7}},
		{"string option", struct {
			N int64 `json:"n,string"`
			B bool  `json:"b,string"`
		}{1 << 60, true}},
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
		{"a big integer by value", struct{ V big.Int }{*big.NewInt(5)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, err := json.Marshal(tt.value)
			assert.NoError(t, err)
			codec := newCodec(t)
			data, err := codec.Encode(tt.value)
			assert.NoError(t, err)
			got, err := toJSON(codec.document, data)
			assert.NoError(t, err)
			assert.JSONEq(t, string(want), string(got))
		})
	}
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
			assert.Error(t, err)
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
			assert.NoError(t, err)
			got, err := toJSON(codec.document, data)
			assert.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}
