//go:build goexperiment.jsonv2

package gowalker_test

import (
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

// streamStampA and streamStampB write themselves through encoding/json/v2's
// MarshalJSONTo, which encoding/json calls too, and streamStampC reads
// itself through UnmarshalJSONFrom. A struct embedding all three under tag
// names inherits no MarshalJSONTo, the two colliding, and encoding/json
// drops all three members.
type streamStampA struct{ At int }

func (streamStampA) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String("a"))
	return err
}

type streamStampB struct{ At int }

func (streamStampB) MarshalJSONTo(enc *jsontext.Encoder) error {
	err := enc.WriteToken(jsontext.String("b"))
	return err
}

type streamStampC struct{ At int }

func (*streamStampC) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	err := dec.SkipValue()
	return err
}

type jsonStreamedPrivately struct {
	streamStampA `json:"a"`
	streamStampB `json:"b"`
	streamStampC `json:"c"`
	N            int `json:"n"`
}

func TestJSONNaming_PrivateEmbedsWithStreamingMethods(t *testing.T) {
	for _, nested := range []bool{false, true} {
		var options []gowalker.TagOption
		if nested {
			options = append(options, gowalker.NestedFields())
		}
		label := fmt.Sprintf("nested=%t", nested)
		checkJSONMembers(t, engine(t, gowalker.WithJSONFields("json", options...)), label, jsonStreamedPrivately{N: 7})
	}
}

func TestWithJSONFields_EmbedJSONText(t *testing.T) {
	type object struct {
		Rest jsontext.Value `json:",embed"`
	}
	checkJSONMembers(t, engine(t, gowalker.WithJSONFields("json")), "embed", object{Rest: jsontext.Value(`{}`)})
}

// An embedded map has no member name, so KeepHidden keeps it for a library
// that reads it under another tag.
func TestKeepHidden_EmbeddedFallbacks(t *testing.T) {
	type row struct {
		Rest map[string]any `json:",embed" db:"rest"`
		Raw  jsontext.Value `json:",embed" db:"raw"`
	}
	value := row{Rest: map[string]any{"x": 1}, Raw: jsontext.Value(`{"y":2}`)}
	want := []any{value.Rest, value.Raw}
	schema := schemaFor[row](t, engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden())))
	for i, declaration := range schema.Root().Declarations() {
		if declaration.State != gowalker.Unnamed {
			t.Errorf("%s is %v, want unnamed", declaration.GoField.Name, declaration.State)
			continue
		}
		accessor, err := schema.AccessField(declaration.Field)
		if err != nil {
			t.Fatal(err)
		}
		got, err := accessor.Get(value)
		if err != nil {
			t.Fatal(err)
		}
		read := got.Interface()
		if !reflect.DeepEqual(read, want[i]) {
			t.Errorf("%s reads %v, want %v", declaration.GoField.Name, got, want[i])
		}
	}
	fields := schema.Root().Fields()
	if len(fields) != 0 {
		t.Errorf("fields %v, want none", fields)
	}
}
