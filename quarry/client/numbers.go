package client

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"sync"
)

// Unmarshal decodes data into v as encoding/json does, but a number an any
// receives, at any depth of a map[string]any, a []any or a struct's member,
// is a json.Number of the digits sent, not the nearest float64. The answers
// this package names decode so under encoding/json itself; it is for the
// rest: a type defined over one of them, which has none of its methods, and
// rows an application reads as JSON text.
func Unmarshal(data []byte, v any) error {
	err := jsonv2.Unmarshal(data, v, json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(ExactNumbers(reflect.TypeOf(v))))
	return err
}

// ExactNumbers are the unmarshalers Unmarshal reads numbers with, for
// encoding/json/v2's WithUnmarshalers and documents decoded into a t or a
// pointer to one: nil for a type no document reaches an interface in, which
// decodes as it would without them and at no cost. Quarry's server decodes
// its rows and requests with them, so a row reads alike on both sides.
func ExactNumbers(t reflect.Type) *jsonv2.Unmarshalers {
	held, ok := exactNumbers.Load(t)
	if ok {
		compiled := held.(*jsonv2.Unmarshalers)
		return compiled
	}
	reached := interfaces{seen: map[reflect.Type]bool{}}
	if t != nil {
		reached.walk(t)
	}
	var unmarshalers *jsonv2.Unmarshalers
	switch {
	case reached.named:
		unmarshalers = namedNumbers
	case reached.any:
		unmarshalers = numbers
	}
	exactNumbers.Store(t, unmarshalers)
	return unmarshalers
}

// exactNumbers holds every type's ExactNumbers: types are finite and never
// unloaded.
var exactNumbers sync.Map //nolint:gochecknoglobals // what each document type reaches, compiled once for the process

// unmarshalAnswer decodes the next value of dec, an answer, into v, its type
// without its methods, under the options dec was given and the rule for
// numbers (ExactNumbers), the caller's own unmarshalers ahead of it.
func unmarshalAnswer(dec *jsontext.Decoder, v any) error {
	unmarshalers := ExactNumbers(reflect.TypeOf(v))
	own, ok := jsonv2.GetOption(dec.Options(), jsonv2.WithUnmarshalers)
	if ok {
		unmarshalers = jsonv2.JoinUnmarshalers(own, unmarshalers)
	}
	err := jsonv2.UnmarshalDecode(dec, v, jsonv2.WithUnmarshalers(unmarshalers))
	return err
}

var (
	// numbers reads a number into an any as a json.Number of its text. An
	// any already holding a pointer decodes through it, as encoding/json
	// does.
	numbers = jsonv2.UnmarshalFromFunc(readNumber) //nolint:gochecknoglobals // an immutable unmarshaler, built once
	// namedNumbers is numbers for every interface type without methods, a
	// `type Extra any` too. The decoder calls its function for each value of
	// every type, where numbers' is called for an any alone, so only a type
	// that holds such an interface decodes under it (ExactNumbers).
	namedNumbers = jsonv2.UnmarshalFromFunc(readNamedNumber) //nolint:gochecknoglobals // an immutable unmarshaler, built once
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
