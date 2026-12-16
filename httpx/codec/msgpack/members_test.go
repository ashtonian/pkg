//go:build unit

package msgpack

import (
	"encoding/json"
	"errors"
	"iter"
	"testing"
)

// listed writes the members it lists, not the fields it has.
type listed struct {
	Unseen string
	values []any
	absent bool
}

func (l *listed) JSONMembers() iter.Seq2[string, any] {
	if l.absent {
		return nil
	}
	members := func(yield func(string, any) bool) {
		for i := range l.values {
			name := string(rune('a' + i))
			wantsMore := yield(name, &l.values[i])
			if !wantsMore {
				return
			}
		}
	}
	return members
}

func (l *listed) MarshalJSON() ([]byte, error) {
	document := []byte(`"through JSON"`)
	return document, nil
}

func TestCodecWritesListedMembers(t *testing.T) {
	many := make([]any, 20)
	for i := range many {
		many[i] = i
	}
	for _, tt := range []struct {
		name  string
		value any
		want  string
	}{
		{"pointer", &listed{values: []any{1, "x", nil}}, `{"a":1,"b":"x","c":null}`},
		{"value", listed{values: []any{1}}, `{"a":1}`},
		{"nested", map[string]any{"v": []listed{{values: []any{&listed{}}}}}, `{"v":[{"a":{}}]}`},
		{"nil pointer", (*listed)(nil), `null`},
		{"no members", &listed{}, `{}`},
		{"more than a short head holds", &listed{values: many}, `{"a":0,"b":1,"c":2,"d":3,"e":4,"f":5,"g":6,"h":7,"i":8,"j":9,"k":10,"l":11,"m":12,"n":13,"o":14,"p":15,"q":16,"r":17,"s":18,"t":19}`},
		{"declined", &listed{absent: true}, `"through JSON"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := Codec.Encode(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			var raw json.RawMessage
			err = Codec.Decode(data, &raw)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tt.want {
				t.Fatalf("got %s, want %s", raw, tt.want)
			}
		})
	}
	_, err := Codec.Encode(&listed{values: []any{1, make(chan int), 2}})
	_, ok := errors.AsType[*json.UnsupportedTypeError](err)
	if !ok {
		t.Fatalf("error %v", err)
	}
}
