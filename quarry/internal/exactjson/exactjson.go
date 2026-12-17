// Package exactjson decodes the JSON quarry's server reads: as encoding/json
// does, but for a number that lands in an `any`, a json.Number of its text,
// which keeps every digit, where encoding/json reads the nearest float64. A
// request's documents (core.StdlibJSON), a stored document's read (the row
// scan), a patch applied in Go and a page's projection share it, so a row, a
// patch and a filter hold one number alike. The rule for numbers is
// quarry/client's (client.ExactNumbers), which its answers decode by too.
package exactjson

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/client"
)

// Decoder decodes documents into values of one type (For).
type Decoder struct {
	// options are encoding/json's and the number rule; strict are options
	// with a member named twice and invalid UTF-8 refused.
	options, strict jsonv2.Options
}

// For is the Decoder of documents decoded into a t or a pointer to one,
// compiled once per type; a nil t's refuses every document, as encoding/json
// refuses a nil destination.
func For(t reflect.Type) Decoder {
	held, ok := decoders.Load(t)
	if ok {
		decoder := held.(Decoder)
		return decoder
	}
	options := jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(client.ExactNumbers(t)))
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
