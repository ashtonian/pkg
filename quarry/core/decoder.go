package core

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// JSONDecoder decodes request documents, JSON text: filters, patches, and
// list, create and replace bodies. StdlibJSON is the default;
// WithJSONDecoder selects another implementation of JSON, not another
// encoding, which is a binding's (quarryhttp.WithCodec). Decode reads one
// document into v as encoding/json does, and as CheckJSONDecoder holds it
// to: it keeps every number's digits and refuses a document that says two
// things. It must be safe for concurrent use.
type JSONDecoder interface {
	Decode(data []byte, v any) error
}

// StdlibJSON is the default JSONDecoder: the standard library's JSON, with
// encoding/json's data model (field names, durations as nanoseconds), so a
// document reads back the way responses are written. Decode is stricter
// than encoding/json's Unmarshal: a duplicate object member name, invalid
// UTF-8 or data after the value is an error, so a request cannot say a
// field twice and have one value win. It preserves numbers exactly: a
// number landing in an `any` becomes a json.Number rather than a float64,
// so integers beyond ±2^53 reach validation intact.
type StdlibJSON struct{}

func (StdlibJSON) Decode(data []byte, v any) error {
	err := jsonv2.Unmarshal(data, v, requestJSON)
	return err
}

// requestJSON is how StdlibJSON decodes: encoding/json's options with
// duplicate names and invalid UTF-8 refused, and numbers in an `any` kept
// as their literal.
var requestJSON = jsonv2.JoinOptions( //nolint:gochecknoglobals // immutable options, built once
	json.DefaultOptionsV1(),
	jsontext.AllowDuplicateNames(false),
	jsontext.AllowInvalidUTF8(false),
	jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, v *any) error {
		peekKind := dec.PeekKind()
		if peekKind != '0' {
			return errors.ErrUnsupported
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		*v = json.Number(raw)
		return nil
	})),
)

// CheckJSONDecoder holds d to what the parsers rely on their decoder for,
// so that a filter selects the rows its client named and a patch writes the
// values it sent. It decodes short documents and returns what d does with
// them that a JSONDecoder may not, every breach in one error:
//
//   - accept a document that names a member twice, at any depth;
//   - change a number: one in an any is a json.Number of its text, so
//     9007199254740993 does not become 9007199254740992;
//   - store an integer other than the one sent, as 1 for 1.5 or a wrapped
//     value for one out of the type's range;
//   - accept invalid UTF-8, or an escape that is half a surrogate pair;
//   - accept text after the value;
//   - read a document into an any or a json.RawMessage otherwise than
//     encoding/json does, one nested as deeply as a column stores included;
//   - read one nested past encoding/json's limit, 10,000 arrays and
//     objects: a decoder without a limit recurses as deeply as a request
//     asks it to, and Go ends a process whose stack overflows.
//
// Define runs it on the decoder WithJSONDecoder gives, so a decoder that
// fails it is refused before any request. A program that reads requests
// with a decoder of its own can run it as it starts.
func CheckJSONDecoder(d JSONDecoder) error {
	if d == nil {
		err := errors.New("no JSON decoder to check")
		return err
	}
	var breaches []string
	for _, rule := range decoderRules() {
		breach := rule.breach(d)
		if breach != "" {
			breaches = append(breaches, breach)
		}
	}
	if len(breaches) == 0 {
		return nil
	}
	err := fmt.Errorf("JSON decoder %s: %s", gowalker.TypeText(reflect.TypeOf(d)), strings.Join(breaches, "; "))
	return err
}

// requestDocumentDepth is the most arrays and objects a request document
// nests, as encoding/json bounds them.
const requestDocumentDepth = 10_000

// decoderRule is one thing CheckJSONDecoder holds a decoder to, shown by
// documents.
type decoderRule struct {
	// broken is what a decoder that breaks the rule does, as an error says
	// it.
	broken string
	probes []decoderProbe
}

// decoderProbe is a document, and what a decoder reads it into.
type decoderProbe struct {
	document string
	// into is the type the document is decoded into, which decides which of
	// a decoder's paths reads it.
	into reflect.Type
	// want is the value read, of type into; nil for a document that is
	// refused.
	want any
}

// decoderRules are the rules CheckJSONDecoder holds a decoder to.
func decoderRules() []decoderRule {
	anyMembers := reflect.TypeFor[map[string]any]()
	rawMembers := reflect.TypeFor[map[string]json.RawMessage]()
	stored, storedValue := nestedArrays(storedDocumentDepth)
	tooDeep, _ := nestedArrays(requestDocumentDepth)
	rules := []decoderRule{
		{broken: "accepts a member named twice", probes: []decoderProbe{
			{document: `{"id":1,"id":2}`, into: anyMembers},
			{document: `{"and":[{"id":1,"id":2}]}`, into: anyMembers},
			{document: `[{"op":"test","op":"add"}]`, into: reflect.TypeFor[[]map[string]any]()},
			{document: `{"filter":{},"filter":{"id":1}}`, into: rawMembers},
		}},
		{broken: "changes a number", probes: []decoderProbe{
			{document: `{"id":9007199254740993}`, into: anyMembers, want: map[string]any{"id": json.Number("9007199254740993")}},
			{document: `{"id":0.1234567890123456789}`, into: anyMembers, want: map[string]any{"id": json.Number("0.1234567890123456789")}},
		}},
		{broken: "stores another integer than the one sent", probes: []decoderProbe{
			{document: `1.5`, into: reflect.TypeFor[int]()},
			{document: `9223372036854775808`, into: reflect.TypeFor[int64]()},
			{document: `300`, into: reflect.TypeFor[int8]()},
			{document: `-1`, into: reflect.TypeFor[uint]()},
		}},
		{broken: "accepts invalid UTF-8", probes: []decoderProbe{
			{document: "{\"name\":\"\xff\"}", into: anyMembers},
			{document: "{\"\xff\":1}", into: anyMembers},
			{document: `{"name":"\ud800"}`, into: anyMembers},
		}},
		{broken: "accepts text after the value", probes: []decoderProbe{
			{document: `{"id":1} {"id":2}`, into: anyMembers},
			{document: `{"id":1}]`, into: anyMembers},
		}},
		{broken: "reads another document than the one sent", probes: []decoderProbe{
			{document: `{"in":[null,true,"\u00e9\n",{},[]]}`, into: anyMembers, want: map[string]any{
				"in": []any{nil, true, "\u00e9\n", map[string]any{}, []any{}},
			}},
			{document: `{"filter":{"id":9007199254740993},"sort":null}`, into: rawMembers, want: map[string]json.RawMessage{
				"filter": json.RawMessage(`{"id":9007199254740993}`), "sort": json.RawMessage(`null`),
			}},
			{document: `{"value":` + stored + `}`, into: anyMembers, want: map[string]any{"value": storedValue}},
		}},
		{broken: "reads a document nested without limit", probes: []decoderProbe{
			{document: `{"value":` + tooDeep + `}`, into: anyMembers},
			{document: `{"filter":` + tooDeep + `}`, into: rawMembers},
		}},
	}
	return rules
}

// nestedArrays is depth arrays, each the one element of the one around it, as
// JSON text and as it decodes.
func nestedArrays(depth int) (text string, value any) {
	text = strings.Repeat("[", depth) + strings.Repeat("]", depth)
	value = []any{}
	for range depth - 1 {
		value = []any{value}
	}
	return text, value
}

// breach is how d breaks r, with the first document that shows it; "" when
// it keeps to r.
func (r decoderRule) breach(d JSONDecoder) string {
	for _, probe := range r.probes {
		into := reflect.New(probe.into)
		err := d.Decode([]byte(probe.document), into.Interface())
		read := into.Elem().Interface()
		switch {
		case err != nil && probe.want == nil:
			continue
		case err != nil:
			breach := fmt.Sprintf("refuses %#q: %v", shortened(probe.document), err)
			return breach
		case probe.want != nil && reflect.DeepEqual(read, probe.want):
			continue
		}
		breach := fmt.Sprintf("%s: %#q read as %s", r.broken, shortened(probe.document), shortened(readAs(read)))
		return breach
	}
	return ""
}

// shortened is text as an error quotes it: the start of one that nests
// thousands deep, which says no more at length.
func shortened(text string) string {
	const longest, start = 1000, 40
	if len(text) <= longest {
		return text
	}
	cut := fmt.Sprintf("%s… (%d bytes)", text[:start], len(text))
	return cut
}

// readAs is v, a decoded document, as an error shows it: in Go's syntax, so
// a float64 keeps the digits that tell it from the number sent, but for a
// json.RawMessage, shown as its text.
func readAs(v any) string {
	raw, isRaw := v.(map[string]json.RawMessage)
	if !isRaw {
		text := fmt.Sprintf("%#v", v)
		return text
	}
	members := make(map[string]string, len(raw))
	for name, value := range raw {
		members[name] = string(value)
	}
	text := fmt.Sprintf("%q", members)
	return text
}
