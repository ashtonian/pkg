//go:build unit

package exactjson

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type loose any

type node struct {
	Name string  `json:"name"`
	Next *node   `json:"next"`
	Data any     `json:"data"`
	Kids []*node `json:"kids"`
}

type plain struct {
	Name  string            `json:"name"`
	Count int               `json:"count"`
	Ratio float64           `json:"ratio"`
	Tags  map[string]string `json:"tags"`
	At    time.Time         `json:"at"`
}

type mixed struct {
	plain
	Extra any             `json:"extra"`
	Raw   json.RawMessage `json:"raw"`
	Own   ownJSON         `json:"own"`
	Text  ownText         `json:"text"`
}

// ownJSON decodes itself, its number through a decode of its own.
type ownJSON struct{ held any }

func (o *ownJSON) UnmarshalJSON(data []byte) error {
	err := json.Unmarshal(data, &o.held)
	return err
}

type ownText struct{ held string }

func (o *ownText) UnmarshalText(text []byte) error {
	o.held = "text:" + string(text)
	return nil
}

// streamed decodes itself from the decoder it is handed, over a default its
// member holds.
type streamed struct {
	Limit any `json:"limit"`
	Extra any `json:"extra"`
}

func (s *streamed) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type members streamed
	read := members{Limit: new(int)}
	err := jsonv2.UnmarshalDecode(dec, &read)
	if err != nil {
		return err
	}
	*s = streamed(read)
	return nil
}

// A number is a json.Number of its text wherever an interface without
// methods receives it, and the Go number of its type elsewhere.
func TestDecoder_KeepsANumbersDigits(t *testing.T) {
	const wide, long = "9007199254740993", "0.12345678901234567890"
	limit := 5
	for _, tt := range []struct {
		name     string
		document string
		want     any
	}{
		{"an any", wide, new(any(json.Number(wide)))},
		{"an exponent", `1E400`, new(any(json.Number("1E400")))},
		{"negative zero", `-0`, new(any(json.Number("-0")))},
		{"a map", `{"n":` + long + `,"deep":{"list":[` + wide + `]}}`, &map[string]any{
			"n": json.Number(long), "deep": map[string]any{"list": []any{json.Number(wide)}},
		}},
		{"a list", `[` + wide + `,"1",null,[` + long + `]]`, &[]any{json.Number(wide), "1", nil, []any{json.Number(long)}}},
		{"an interface type of another name", `{"n":` + wide + `,"deep":[` + long + `]}`, &map[string]loose{
			"n": json.Number(wide), "deep": []any{json.Number(long)},
		}},
		{"a struct that holds itself", `{"data":` + wide + `,"next":{"data":` + long + `},"kids":[{"data":1}]}`, &node{
			Data: json.Number(wide), Next: &node{Data: json.Number(long)}, Kids: []*node{{Data: json.Number("1")}},
		}},
		{"a typed member beside an any", `{"count":7,"ratio":0.5,"extra":0.50}`, &mixed{
			plain: plain{Count: 7, Ratio: 0.5}, Extra: json.Number("0.50"),
		}},
		{"a type that decodes itself", `{"own":` + wide + `}`, &mixed{Own: ownJSON{held: 9007199254740992.0}}},
		{"a type handed the decoder", `{"limit":5,"extra":` + wide + `}`, &streamed{Limit: &limit, Extra: json.Number(wide)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			typ := reflect.TypeOf(tt.want).Elem()
			for name, decode := range map[string]func(Decoder, []byte, any) error{
				"Unmarshal": Decoder.Unmarshal, "UnmarshalPresent": Decoder.UnmarshalPresent, "UnmarshalStrict": Decoder.UnmarshalStrict,
			} {
				got := reflect.New(typ).Interface()
				require.NoError(t, decode(For(typ), []byte(tt.document), got), name)
				assert.Equal(t, tt.want, got, name)
			}
		})
	}
}

// But for those numbers, Unmarshal decodes as json.Unmarshal does: the same
// value, or the same error.
func TestDecoder_DecodesAsEncodingJSON(t *testing.T) {
	documents := []string{
		`null`, `true`, `"text"`, `12.5`, `[]`, `{}`, `[1,"a",null,{"b":[2.5]}]`,
		`{"extra":{"x":1},"extra":{"y":2}}`, `{"data":1,"data":"two"}`, `{"data":"one","data":2}`,
		`{"NAME":"folded","Count":3,"Extra":4,"DATA":5}`,
		`{"name":null,"count":null,"extra":null,"raw":null,"own":null,"text":null,"tags":null,"next":null}`,
		`{"raw":{"n": 9007199254740993},"extra":[1]}`,
		`{"own":{"n":1.5},"text":"t","at":"2026-01-02T03:04:05Z"}`,
		"{\"name\":\"\xff\",\"extra\":\"\xff\",\"\xff\":1}", `{"name":"\ud800"}`,
		`{"unknown":1,"extra":"<&>"}`,
		`{"count":"3","extra":1}`, `{"count":1.5}`, `{"count":99999999999999999999,"extra":1}`,
		`{"text":5}`, `{"at":"yesterday","extra":1}`, `{"tags":{"a":1},"extra":2}`,
		``, ` `, `{`, `{"extra":1`, `{"extra":01}`, `{"extra":-}`, `{"extra":1.}`, `[1 2]`, `1 2`, `{"a":1}}`, `nul`,
		strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001),
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[any](), reflect.TypeFor[loose](), reflect.TypeFor[map[string]any](), reflect.TypeFor[map[string]loose](),
		reflect.TypeFor[[]any](), reflect.TypeFor[plain](), reflect.TypeFor[mixed](), reflect.TypeFor[*node](),
		reflect.TypeFor[streamed](), reflect.TypeFor[json.RawMessage](), reflect.TypeFor[ownJSON](), reflect.TypeFor[int](),
		reflect.TypeFor[error](), reflect.TypeFor[map[string]error](),
	} {
		t.Run(typ.String(), func(t *testing.T) {
			for _, document := range documents {
				want, got := reflect.New(typ), reflect.New(typ)
				wantErr := json.Unmarshal([]byte(document), want.Interface())
				err := For(typ).Unmarshal([]byte(document), got.Interface())
				assert.Equal(t, wantErr, err, "%.80s", document)
				if wantErr == nil {
					assert.Equal(t, want.Interface(), rounded(got).Interface(), "%.80s", document)
				}
			}
		})
	}
}

// rounded is a copy of v, a pointer to a decoded value, with each
// json.Number an interface in it holds as the float64 encoding/json reads.
func rounded(v reflect.Value) reflect.Value {
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		number, ok := v.Interface().(json.Number)
		if ok {
			f, err := number.Float64()
			if err == nil {
				out.Set(reflect.ValueOf(f))
				return out
			}
		}
		out.Set(rounded(v.Elem()))
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(rounded(v.Elem()))
		return out
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMap(v.Type())
		for key, elem := range v.Seq2() {
			out.SetMapIndex(key, rounded(elem))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(rounded(v.Index(i)))
		}
		return out
	case reflect.Struct:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		for i := range v.NumField() {
			field := out.Field(i)
			if field.CanSet() {
				field.Set(rounded(v.Field(i)))
			}
		}
		return out
	}
	return v
}

// A stored document that decodes to no Go value is refused, and a document
// that names a member twice, or is no valid UTF-8, is under UnmarshalStrict
// alone.
func TestDecoder_Refusals(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[any](), reflect.TypeFor[map[string]any](), reflect.TypeFor[[]any](), reflect.TypeFor[*node](),
	} {
		err := For(typ).UnmarshalPresent([]byte(`null`), reflect.New(typ).Interface())
		require.ErrorContains(t, err, "JSON document decodes to nil", typ)
	}
	var raw json.RawMessage
	require.NoError(t, For(reflect.TypeFor[json.RawMessage]()).UnmarshalPresent([]byte(`null`), &raw))
	assert.JSONEq(t, `null`, string(raw))

	for _, document := range []string{`{"a":1,"a":2}`, "{\"a\":\"\xff\"}"} {
		var members map[string]any
		decoder := For(reflect.TypeFor[map[string]any]())
		require.NoError(t, decoder.UnmarshalPresent([]byte(document), &members), document)
		require.Error(t, decoder.UnmarshalStrict([]byte(document), &members), document)
	}

	var invalid *json.InvalidUnmarshalError
	assert.ErrorAs(t, For(nil).Unmarshal([]byte(`1`), nil), &invalid)
}

// A type no document reaches an interface in decodes under encoding/json's
// own options, and only a named interface type costs the wider unmarshaler.
func TestFor_CompilesWhatATypeReaches(t *testing.T) {
	for _, tt := range []struct {
		typ        reflect.Type
		any, named bool
	}{
		{typ: reflect.TypeFor[plain]()},
		{typ: reflect.TypeFor[map[string][]*plain]()},
		{typ: reflect.TypeFor[json.RawMessage]()},
		{typ: reflect.TypeFor[ownJSON]()},
		{typ: reflect.TypeFor[*node](), any: true},
		{typ: reflect.TypeFor[map[string][]any](), any: true},
		{typ: reflect.TypeFor[*streamed](), any: true},
		{typ: reflect.TypeFor[[2]loose](), named: true},
		{typ: reflect.TypeFor[struct {
			A any
			B loose
		}](), any: true, named: true},
	} {
		reached := interfaces{seen: map[reflect.Type]bool{}}
		reached.walk(tt.typ)
		assert.Equal(t, []bool{tt.any, tt.named}, []bool{reached.any, reached.named}, tt.typ)
	}
}
