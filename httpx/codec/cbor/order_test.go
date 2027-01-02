//go:build unit

package cbor

import (
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeWritesOneBodyForAValue(t *testing.T) {
	type labels map[string]string
	type field struct {
		Members map[string]any `json:"members"`
	}
	with := func(name string, value any) map[string]any {
		members := map[string]any{"a": 1, "b": 2.5, "c": "three", "d": nil, "e": true, "ff": []any{1}, "ggg": 7}
		members[name] = value
		return members
	}
	members := with("h", 8)
	farTime := time.Date(3000, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
	values := []struct {
		name  string
		value any
	}{
		{"map at the top", members},
		{"map in a field", field{Members: members}},
		{"map inside an interface", []any{members}},
		{"map in a map", map[string]any{"x": members, "y": members, "z": members}},
		{"map of text", map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5"}},
		{"map with a type of its own", labels{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5"}},
		{"map of structs", map[string]field{"a": {}, "b": {Members: members}, "c": {}, "d": {}, "e": {}}},
		{"beside a UUID", with("id", uuid.Max)},
		{"beside a UUID with its own zero text", with("id", optionalID{})},
		{"beside a time no float holds", with("at", farTime)},
		{"beside a json.Number", with("n", json.Number("1.25"))},
		{"beside a type with MarshalJSON", with("price", decimal{"1.50"})},
		{"in its JSON form", with("by", map[netip.Addr]int{netip.IPv4Unspecified(): 1, netip.IPv6Unspecified(): 2})},
	}
	options := []struct {
		name string
		opts []Option
	}{
		{"no options", nil},
		{"WithExactNumbers", []Option{WithExactNumbers()}},
		{"WithTextForms", []Option{WithTextForms()}},
		{"WithGoPeers", []Option{WithGoPeers()}},
	}
	for _, set := range options {
		codec := newCodec(t, set.opts...)
		for _, tt := range values {
			t.Run(set.name+"/"+tt.name, func(t *testing.T) {
				want, err := codec.Encode(tt.value)
				require.NoError(t, err)
				for range 100 {
					got, err := codec.Encode(tt.value)
					require.NoError(t, err)
					require.Equal(t, want, got)
				}
			})
		}
	}
}

func TestEncodeOrdersMembersByTheirEncodedNames(t *testing.T) {
	type fields struct {
		Long  int `json:"aa"`
		Later int `json:"b"`
		First int `json:"a"`
	}
	want := []byte{0xa3, 0x61, 'a', 1, 0x61, 'b', 2, 0x62, 'a', 'a', 3}
	codec := newCodec(t)
	for _, value := range []any{
		map[string]any{"aa": 3, "b": 2, "a": 1},
		map[string]int{"aa": 3, "b": 2, "a": 1},
		fields{Long: 3, Later: 2, First: 1},
	} {
		got, err := codec.Encode(value)
		require.NoError(t, err)
		assert.Equal(t, want, got, "%T", value)
	}
}
