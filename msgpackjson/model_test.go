package msgpackjson

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	wire "github.com/vmihailenco/msgpack/v5"
)

type embeddedFields struct {
	Name string `json:"name"`
	Hide string `json:"-"`
}

type orderedJSONDocument string

func (v orderedJSONDocument) MarshalJSON() ([]byte, error) {
	data := []byte(v)
	return data, nil
}

// A field JSON hides is never written, whatever else its tags say.
func TestHiddenFieldsStayHidden(t *testing.T) {
	value := struct {
		embeddedFields
		Secret string `json:"-" msgpack:"secret"`
	}{embeddedFields: embeddedFields{Name: "visible", Hide: "private-marker"}, Secret: "private-marker"}
	data, err := Marshal(map[string]any{"rows": []any{value, &value}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("private-marker")) {
		t.Fatal("hidden field reached the wire")
	}
	want, err := marshalThroughText(map[string]any{"rows": []any{value, &value}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("got %x, want %x", data, want)
	}
	peer, err := wire.Marshal(map[string]any{"secret": "x", "Secret": "x", "name": "sent"})
	if err != nil {
		t.Fatal(err)
	}
	got := value
	err = Unmarshal(peer, &got)
	if err != nil || got.Secret != "private-marker" || got.Name != "sent" {
		t.Fatalf("decoded %+v, %v", got, err)
	}
}

// A dash with a comma after it is a name. The type is built here because
// linters take the tag for a mistake.
func TestFieldNamedDash(t *testing.T) {
	dashed := reflect.StructOf([]reflect.StructField{{Name: "Dash", Type: reflect.TypeFor[string](), Tag: `json:"-,"`}})
	value := reflect.New(dashed)
	value.Elem().Field(0).SetString("x")
	data, err := Marshal(value.Interface())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, []byte{codeFixMap | 1, 0xa1, '-', 0xa1, 'x'}) {
		t.Fatalf("got %x", data)
	}
	got := reflect.New(dashed)
	err = Unmarshal(data, got.Interface())
	held := got.Elem().Field(0).String()
	if err != nil || held != "x" {
		t.Fatalf("decoded %q, %v", held, err)
	}
}

// Of two embedded fields with one name JSON takes neither.
func TestAmbiguousEmbeddedFields(t *testing.T) {
	type Left struct {
		Shared string `json:"shared"`
	}
	type Right struct {
		Shared string `json:"shared"`
	}
	ambiguous := reflect.New(reflect.StructOf([]reflect.StructField{
		{Name: "Left", Type: reflect.TypeFor[Left](), Anonymous: true},
		{Name: "Right", Type: reflect.TypeFor[Right](), Anonymous: true},
	})).Elem()
	ambiguous.Field(0).Set(reflect.ValueOf(Left{"a"}))
	ambiguous.Field(1).Set(reflect.ValueOf(Right{"b"}))
	data, err := Marshal(ambiguous.Interface())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, []byte{codeFixMap}) {
		t.Fatalf("got %x", data)
	}
}

// What another MessagePack library writes for bytes and times has JSON's text
// where no Go type says what they are.
func TestUnmarshalFromAnotherLibrary(t *testing.T) {
	at := time.Date(2026, 10, 19, 1, 2, 3, 0, time.UTC)
	data, err := wire.Marshal(map[string]any{"blob": []byte{1, 2, 3}, "time": at, "count": uint64(math.MaxUint64), "single": float32(0.5)})
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	err = Unmarshal(data, &got)
	if err != nil {
		t.Fatal(err)
	}
	err = unmarshalThroughText(data, &want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || got["blob"] != "AQID" || got["time"] != "2026-10-19T01:02:03Z" {
		t.Fatalf("got %v, want %v", got, want)
	}
	var typed struct {
		Blob  []byte    `json:"blob"`
		Time  time.Time `json:"time"`
		Count uint64    `json:"count"`
	}
	err = Unmarshal(data, &typed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(typed.Blob, []byte{1, 2, 3}) || !typed.Time.Equal(at) || typed.Count != math.MaxUint64 {
		t.Fatalf("decoded %+v", typed)
	}
}

// Goroutines that meet a recursive type for the first time together all get
// a finished plan.
func TestPlansAreSafeToShare(t *testing.T) {
	type Node struct {
		Value    int             `json:"value"`
		Children []*Node         `json:"children"`
		Named    map[string]Node `json:"named"`
	}
	want := Node{Value: 1, Children: []*Node{{Value: 2}}, Named: map[string]Node{"x": {Value: 3}}}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			data, err := Marshal(want)
			if err != nil {
				t.Error(err)
				return
			}
			var got Node
			err = Unmarshal(data, &got)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("decoded %+v, %v", got, err)
			}
		})
	}
	group.Wait()
}

// A type that keeps what UnmarshalJSON was given doesn't see later documents.
type keepsText struct{ document []byte }

func (k *keepsText) UnmarshalJSON(document []byte) error {
	k.document = document
	return nil
}

func TestDecodedTextIsTheCallersOwn(t *testing.T) {
	first, err := Marshal([]string{"first"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Marshal([]string{"other"})
	if err != nil {
		t.Fatal(err)
	}
	var kept keepsText
	var raw json.RawMessage
	var blob []byte
	binary := []byte{codeBinary8, 2, 1, 2}
	for target, data := range map[any][]byte{&kept: first, &raw: first, &blob: binary} {
		err = Unmarshal(data, target)
		if err != nil {
			t.Fatal(err)
		}
	}
	clear(first)
	clear(binary)
	var later keepsText
	err = Unmarshal(second, &later)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept.document) != `["first"]` || string(raw) != `["first"]` || !bytes.Equal(blob, []byte{1, 2}) {
		t.Fatalf("kept %s, raw %s, blob %v", kept.document, raw, blob)
	}
}
