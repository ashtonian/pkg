// Package exactjson decodes JSON as encoding/json does, but for a number
// that lands in an `any`: a json.Number of its text, which keeps every
// digit, where encoding/json reads the nearest float64. A request's
// documents (core.StdlibJSON), a stored document's read (the row scan), a
// patch applied in Go and a page's projection share the rule, so a row, a
// patch and a filter hold one number alike.
package exactjson

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
)

var (
	// numbers reads a number into an `any` as a json.Number of its text. An
	// `any` already holding a pointer decodes through it, as encoding/json
	// does.
	numbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(readNumber)) //nolint:gochecknoglobals // an immutable option, built once
	// namedNumbers is numbers for every interface type without methods, a
	// `type Extra any` too. The decoder calls its function for each value of
	// every type, where numbers' is called for an `any` alone, so only a
	// type that holds such an interface decodes under it (For).
	namedNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(readNamedNumber)) //nolint:gochecknoglobals // an immutable option, built once
)

func readNumber(dec *jsontext.Decoder, v *any) error {
	number, err := nextNumber(dec, *v)
	if err != nil {
		return err
	}
	*v = number
	return nil
}

func readNamedNumber(dec *jsontext.Decoder, v any) error {
	into := reflect.ValueOf(v).Elem()
	kind := into.Kind()
	if kind != reflect.Interface {
		return errors.ErrUnsupported
	}
	methods := into.NumMethod()
	if methods != 0 {
		return errors.ErrUnsupported
	}
	number, err := nextNumber(dec, into.Interface())
	if err != nil {
		return err
	}
	into.Set(reflect.ValueOf(number))
	return nil
}

// nextNumber reads the number next in dec for an interface holding held. It
// is errors.ErrUnsupported, which leaves the value to the decoder, for
// another value and for a held pointer.
func nextNumber(dec *jsontext.Decoder, held any) (json.Number, error) {
	kind := dec.PeekKind()
	if kind != '0' {
		return "", errors.ErrUnsupported
	}
	rv := reflect.ValueOf(held)
	holds := rv.Kind()
	if holds == reflect.Pointer && !rv.IsNil() {
		return "", errors.ErrUnsupported
	}
	text, err := dec.ReadValue()
	if err != nil {
		return "", err
	}
	number := json.Number(text)
	return number, nil
}

// Decoder decodes documents into values of one type (For).
type Decoder struct {
	// options are encoding/json's and the number rule; strict are options
	// with a member named twice and invalid UTF-8 refused.
	options, strict jsonv2.Options
}

// For is the Decoder of documents decoded into a t or a pointer to one,
// compiled once per type; a nil t's refuses every document, as encoding/json
// refuses a nil destination. A type no document reaches an interface in
// decodes under encoding/json's own options: a decoder with an unmarshaler
// of its own looks up every type it meets.
func For(t reflect.Type) Decoder {
	held, ok := decoders.Load(t)
	if ok {
		decoder := held.(Decoder)
		return decoder
	}
	reached := interfaces{seen: map[reflect.Type]bool{}}
	if t != nil {
		reached.walk(t)
	}
	options := json.DefaultOptionsV1()
	switch {
	case reached.named:
		options = jsonv2.JoinOptions(options, namedNumbers)
	case reached.any:
		options = jsonv2.JoinOptions(options, numbers)
	}
	decoder := Decoder{
		options: options,
		strict:  jsonv2.JoinOptions(options, jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false)),
	}
	decoders.Store(t, decoder)
	return decoder
}

// decoders holds every type's Decoder: types are finite and never unloaded.
var decoders sync.Map //nolint:gochecknoglobals // the process-wide compiled decoder of every document type

// Unmarshal decodes data into v, a pointer to a value of the decoder's type.
func (d Decoder) Unmarshal(data []byte, v any) error {
	err := jsonv2.Unmarshal(data, v, d.options)
	return err
}

// UnmarshalStrict is Unmarshal of a document that says one thing: a member
// named twice at any depth, or invalid UTF-8, is an error.
func (d Decoder) UnmarshalStrict(data []byte, v any) error {
	err := jsonv2.Unmarshal(data, v, d.strict)
	return err
}

// UnmarshalPresent is Unmarshal of a document a column holds, refusing one
// that leaves v, a pointer to a zero value, pointing to a nil map, slice,
// pointer or interface: the row would read as holding NULL.
func (d Decoder) UnmarshalPresent(data []byte, v any) error {
	err := d.Unmarshal(data, v)
	if err != nil {
		return err
	}
	value := reflect.ValueOf(v).Elem()
	kind := value.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			err = fmt.Errorf("JSON document decodes to nil %s; use json.RawMessage to preserve JSON null", gowalker.TypeText(value.Type()))
			return err
		}
	}
	return nil
}

// interfaces are the interface types a document decoded into a type reaches
// under the decoder's options.
type interfaces struct {
	// any is whether it reaches an `any`, named another interface type
	// without methods.
	any, named bool
	// seen holds the types met, so a type that holds itself ends.
	seen map[reflect.Type]bool
}

// walk adds the interface types a t reaches. A type's UnmarshalJSON or
// UnmarshalText decodes with options of its own, so nothing is reached
// through it; its UnmarshalJSONFrom is handed the decoder, so it may reach an
// `any` whatever its fields are.
func (in *interfaces) walk(t reflect.Type) {
	if in.seen[t] {
		return
	}
	in.seen[t] = true
	pointer := reflect.PointerTo(t)
	switch {
	case pointer.Implements(reflect.TypeFor[jsonv2.UnmarshalerFrom]()):
		in.any = true
	case pointer.Implements(reflect.TypeFor[json.Unmarshaler]()), pointer.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()):
		return
	}
	kind := t.Kind()
	switch kind {
	case reflect.Interface:
		empty := reflect.TypeFor[any]()
		methods := t.NumMethod()
		switch {
		case t == empty:
			in.any = true
		case methods == 0:
			in.named = true
		}
	case reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
		in.walk(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			in.walk(t.Field(i).Type)
		}
	}
}
