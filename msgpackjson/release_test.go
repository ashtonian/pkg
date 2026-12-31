//go:build go1.27 && goexperiment.jsonv2

package msgpackjson

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"testing"
)

// streamed writes and reads itself through the methods encoding/json calls by
// default from Go 1.27 on.
type streamed struct{ N int }

func (s streamed) MarshalJSONTo(encoder *jsontext.Encoder) error {
	err := encoder.WriteToken(jsontext.String("streamed"))
	return err
}

func (s *streamed) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	var document struct{ Size int }
	value, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	err = json.Unmarshal(value, &document)
	s.N = document.Size
	return err
}

func TestStreamingMethods(t *testing.T) {
	value := map[string]any{"field": struct{ S streamed }{}, "list": []streamed{{}, {}}, "pointer": &streamed{}}
	want, err := marshalThroughText(value)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("document\n got %x\nwant %x", got, want)
	}
	data, err := Marshal(map[string]any{"S": map[string]int{"Size": 3}})
	if err != nil {
		t.Fatal(err)
	}
	var target struct{ S streamed }
	err = Unmarshal(data, &target)
	if err != nil || target.S.N != 3 {
		t.Fatalf("decoded %+v, %v", target, err)
	}
	data, err = Marshal(map[string]any{"S": map[string]any{"Size": "three"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, codec := range []*Codec{New(), New(WithDisallowUnknownFields())} {
		err = codec.Unmarshal(data, &target)
		if err == nil || errors.Is(err, ErrUnknownField) {
			t.Fatalf("%+v: error %v", codec.options, err)
		}
	}
}
