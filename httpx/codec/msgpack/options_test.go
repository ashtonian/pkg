//go:build unit

package msgpack

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
)

func TestWithBinaryTypes(t *testing.T) {
	id := testID{0x01, 0x98, 0xa3, 0xc2, 0x7a, 0x1e, 0x7c, 0x00, 0x80, 0xff, 1, 2, 3, 4, 5, 6}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.FixedZone("", 3600))
	for _, tt := range []struct {
		name         string
		value        any
		text, binary []byte
	}{
		{"UUID", id, append([]byte{codeString8, 36}, "0198a3c2-7a1e-7c00-80ff-010203040506"...), append([]byte{codeBinary8, 16}, id[:]...)},
		{"UUID pointer", &id, append([]byte{codeString8, 36}, "0198a3c2-7a1e-7c00-80ff-010203040506"...), append([]byte{codeBinary8, 16}, id[:]...)},
		{"time", at, append([]byte{0xa0 | 25}, "2026-03-04T05:06:07+01:00"...), []byte{codeFixExt4, timestampExtension, 0x69, 0xa7, 0xaf, 0xaf}},
		{"time with nanoseconds", time.Unix(1, 2).UTC(), append([]byte{0xa0 | 30}, "1970-01-01T00:00:01.000000002Z"...), []byte{codeFixExt8, timestampExtension, 0, 0, 0, 8, 0, 0, 0, 1}},
		{"time before 1970", time.Unix(-1, 0).UTC(), append([]byte{0xa0 | 20}, "1969-12-31T23:59:59Z"...), []byte{codeExt8, 12, timestampExtension, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"bytes", []byte{1, 2, 3}, append([]byte{0xa4}, "AQID"...), []byte{codeBinary8, 3, 1, 2, 3}},
		{"nil bytes", []byte(nil), []byte{codeNil}, []byte{codeNil}},
		{"empty bytes", []byte{}, []byte{0xa0}, []byte{codeBinary8, 0}},
		// Not a UUID's text, so the bytes alone would say something else.
		{"other 16 bytes", hash{1}, append([]byte{codeString8, 32}, "01000000000000000000000000000000"...), append([]byte{codeString8, 32}, "01000000000000000000000000000000"...)},
		{"nullable UUID", nullableID{ID: id, Valid: true}, append([]byte{codeString8, 36}, "0198a3c2-7a1e-7c00-80ff-010203040506"...), append([]byte{codeBinary8, 16}, id[:]...)},
		{"null UUID", nullableID{}, []byte{codeNil}, []byte{codeNil}},
		{"map key", map[testID]int{id: 1}, append(append([]byte{0x81, codeString8, 36}, "0198a3c2-7a1e-7c00-80ff-010203040506"...), 1), append(append([]byte{0x81, codeString8, 36}, "0198a3c2-7a1e-7c00-80ff-010203040506"...), 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, shape := range []struct {
				codec httpx.Codec
				want  []byte
			}{{Codec, tt.text}, {New(), tt.text}, {New(WithBinaryTypes()), tt.binary}} {
				data, err := shape.codec.Encode(tt.value)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(data, shape.want) {
					t.Fatalf("got %x, want %x", data, shape.want)
				}
				// Either shape decodes with either codec.
				for _, reader := range []httpx.Codec{Codec, New(WithBinaryTypes())} {
					got := reflect.New(reflect.TypeOf(tt.value))
					err = reader.Decode(data, got.Interface())
					if err != nil {
						t.Fatal(err)
					}
					gotTime, isTime := got.Elem().Interface().(time.Time)
					if isTime {
						// The timestamp has no zone.
						got.Elem().Set(reflect.ValueOf(gotTime.In(tt.value.(time.Time).Location())))
					}
					equal := reflect.DeepEqual(got.Elem().Interface(), tt.value)
					if !equal {
						t.Fatalf("decoded %v", got.Elem())
					}
				}
			}
		})
	}
}

// Binary types have JSON's text wherever no Go type says what they are.
func TestBinaryTypesAsText(t *testing.T) {
	value := map[string]any{"blob": []byte{1, 2, 3}, "at": time.Unix(0, 0).UTC()}
	data, err := New(WithBinaryTypes()).Encode(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	err = Codec.Decode(data, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"at":"1970-01-01T00:00:00Z","blob":"AQID"}` {
		t.Fatalf("raw message %s", raw)
	}
	var texts struct{ At, Blob string }
	err = Codec.Decode(data, &texts)
	if err != nil {
		t.Fatal(err)
	}
	if texts.At != "1970-01-01T00:00:00Z" || texts.Blob != "AQID" {
		t.Fatalf("strings %+v", texts)
	}
}

// oddID refuses every UUID but version 7.
type oddID struct{ testID }

func (o *oddID) UnmarshalText(text []byte) error {
	if len(text) < 15 || text[14] != '7' {
		return errText
	}
	err := o.testID.UnmarshalText(text)
	return err
}

// A type that checks its text checks the raw bytes too.
func TestRawUUIDsPassThroughTheTypesMethod(t *testing.T) {
	version4 := testID{6: 0x40}
	version7 := testID{6: 0x70}
	for _, tt := range []struct {
		id      testID
		refused bool
	}{{version4, true}, {version7, false}} {
		data, err := New(WithBinaryTypes()).Encode(tt.id)
		if err != nil {
			t.Fatal(err)
		}
		var got oddID
		err = Codec.Decode(data, &got)
		if errors.Is(err, errText) != tt.refused {
			t.Fatalf("error %v", err)
		}
		if !tt.refused && got.testID != tt.id {
			t.Fatalf("decoded %v", got)
		}
		var nullable nullableID
		err = Codec.Decode(data, &nullable)
		if err != nil || nullable.ID != tt.id {
			t.Fatalf("decoded %v, %v", nullable, err)
		}
	}
}

func TestWithDisallowUnknownFields(t *testing.T) {
	type Item struct {
		Name string `json:"name"`
	}
	type Order struct {
		Items  []Item          `json:"items"`
		ByName map[string]Item `json:"by_name"`
		Extra  any             `json:"extra"`
		Hidden string          `json:"-"`
	}
	strict := New(WithDisallowUnknownFields())
	for _, tt := range []struct {
		document, pointer string
	}{
		{`{"items":[{"name":"a"}],"ITEMS":[],"extra":{"anything":1}}`, ""},
		{`{"colour":1}`, "/colour"},
		{`{"items":[{"name":"a"},{"name":"b"},{"name":"c","colour":1}]}`, "/items/2/colour"},
		{`{"by_name":{"a/b~c":{"size":[1,2]}}}`, "/by_name/a~1b~0c/size"},
		{`{"Hidden":"x"}`, "/Hidden"},
		{`{"":1}`, "/"},
		{`{"items":[],"by_name":{"a":{},"b":{"name":"x","size":1}}}`, "/by_name/b/size"},
	} {
		t.Run(tt.document, func(t *testing.T) {
			data, err := strict.Encode(json.RawMessage(tt.document))
			if err != nil {
				t.Fatal(err)
			}
			var order Order
			err = Codec.Decode(data, &order)
			if err != nil {
				t.Fatalf("lenient: %v", err)
			}
			err = strict.Decode(data, &order)
			if tt.pointer == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var unknown *UnknownFieldError
			if !errors.Is(err, ErrUnknownField) || !errors.As(err, &unknown) || unknown.Pointer != tt.pointer {
				t.Fatalf("error %v, want pointer %s", err, tt.pointer)
			}
		})
	}
}
