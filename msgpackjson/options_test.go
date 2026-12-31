package msgpackjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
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
				codec *Codec
				want  []byte
			}{{New(), tt.text}, {New(WithBinaryTypes()), tt.binary}} {
				data, err := shape.codec.Marshal(tt.value)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(data, shape.want) {
					t.Fatalf("got %x, want %x", data, shape.want)
				}
				// Either shape decodes with either codec.
				for _, reader := range []*Codec{New(), New(WithBinaryTypes())} {
					got := reflect.New(reflect.TypeOf(tt.value))
					err = reader.Unmarshal(data, got.Interface())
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
	data, err := New(WithBinaryTypes()).Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	err = Unmarshal(data, &raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"at":"1970-01-01T00:00:00Z","blob":"AQID"}` {
		t.Fatalf("raw message %s", raw)
	}
	var texts struct{ At, Blob string }
	err = Unmarshal(data, &texts)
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
		data, err := New(WithBinaryTypes()).Marshal(tt.id)
		if err != nil {
			t.Fatal(err)
		}
		var got oddID
		err = Unmarshal(data, &got)
		if errors.Is(err, errText) != tt.refused {
			t.Fatalf("error %v", err)
		}
		if !tt.refused && got.testID != tt.id {
			t.Fatalf("decoded %v", got)
		}
		var nullable nullableID
		err = Unmarshal(data, &nullable)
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
			data, err := strict.Marshal(json.RawMessage(tt.document))
			if err != nil {
				t.Fatal(err)
			}
			var order Order
			err = Unmarshal(data, &order)
			if err != nil {
				t.Fatalf("lenient: %v", err)
			}
			err = strict.Unmarshal(data, &order)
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

// Numbers keep the type the sender gave them.
func TestWithNumberTypes(t *testing.T) {
	typed := New(WithNumberTypes())
	value := map[string]any{"big": int64(9007199254740993), "float": 1000.0, "huge": uint64(math.MaxUint64), "list": []any{int64(-1), 2.5}, "single": float32(3)}
	data, err := typed.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var got any
	err = typed.Unmarshal(data, &got)
	if err != nil {
		t.Fatal(err)
	}
	value["single"] = 3.0 // a float32 is written as the float64 with its text
	if !reflect.DeepEqual(got, any(value)) {
		t.Fatalf("decoded %#v", got)
	}
	// Without the option an any holds what JSON gives it.
	err = Unmarshal(data, &got)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"big": float64(9007199254740992), "float": 1000.0, "huge": float64(math.MaxUint64), "list": []any{-1.0, 2.5}, "single": 3.0}
	if !reflect.DeepEqual(got, any(want)) {
		t.Fatalf("decoded %#v", got)
	}
	// A whole float reaches an integer only from a sender that writes it as one.
	for _, tt := range []struct {
		codec   *Codec
		refused bool
	}{{New(), false}, {typed, true}} {
		data, err = tt.codec.Marshal(1000.0)
		if err != nil {
			t.Fatal(err)
		}
		var count int
		err = Unmarshal(data, &count)
		if (err != nil) != tt.refused || (!tt.refused && count != 1000) {
			t.Fatalf("%+v: decoded %d, %v", tt.codec.options, count, err)
		}
	}
}
