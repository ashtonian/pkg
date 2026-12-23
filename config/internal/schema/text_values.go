package schema

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/jsontext"
)

// plainInput hands the built-in hooks after it the values they assert. A
// json.Number — what a source decoding JSON with UseNumber holds — bound for
// a number or a bool is the number config's own JSON parser makes of it (see
// jsontext.Number), so it fits a field exactly when a file's number does (see
// checkedScalar); bound for anything else it stays text. Any other value of a
// named string type bound for a time.Duration is its string: mapstructure's
// duration hook asserts a string and would panic on it.
func plainInput(from, to reflect.Type, data any) (any, error) {
	switch {
	case from == reflect.TypeFor[json.Number]() && scalarKind(to.Kind()):
		input, err := jsontext.Number(data.(json.Number))
		return input, err
	case from.Kind() == reflect.String && from != reflect.TypeFor[string]() && to == DurationType:
		input := reflect.ValueOf(data).String()
		return input, nil
	}
	return data, nil
}

// textBetween hands a struct that reads text the text of a struct of another
// type that marshals to it: a netip.Prefix bound for a type embedding one.
// mapstructure turns one struct into another by its exported fields alone, so
// what either keeps in unexported ones would be zero, with no error.
func textBetween(from, to reflect.Type, data any) (any, error) {
	isPointer := from.Kind() == reflect.Pointer
	if isPointer {
		from = from.Elem()
	}
	matched := from.Kind() == reflect.Struct && to.Kind() == reflect.Struct && from != to &&
		MarshalsText(from) && reflect.PointerTo(to).Implements(textUnmarshaler)
	if !matched {
		return data, nil
	}
	v := DerefValue(reflect.ValueOf(data))
	isNil := v.Kind() != reflect.Struct
	if isNil {
		return data, nil
	}
	m, _ := TextMarshaler(v)
	text, err := m.MarshalText()
	if err != nil {
		return nil, err
	}
	input := string(text)
	return input, nil
}

func numberKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// A default tag or an environment variable holds one string; these read it
// as a list or a map when its field is one, leaving each element or value to
// decode on its own.

// ListElements is the elements a list keeps of parts (see
// config.ListElements).
func ListElements(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitText is s as the elements of a list split on sep (see
// [ListElements]), or with sep "none" as one element, kept as written. An
// empty s is no elements.
func splitText(s, sep string) []string {
	if s == "" {
		return []string{}
	}
	if sep == "none" {
		text := []string{s}
		return text
	}
	text := ListElements(strings.Split(s, sep))
	return text
}

// stringToSlice splits a string bound for a slice on commas: "1, 2" fills a
// []int and "1s,2s" a []time.Duration. A []byte, or a slice type that
// decodes itself, takes the string whole. A field with a sep tag is split
// before decoding instead (see SplitList), so this sees only the others —
// after any WithDecodeHook hook, which can split them its own way.
func stringToSlice(from, to reflect.Type, data any) (any, error) {
	matched := from.Kind() != reflect.String || to.Kind() != reflect.Slice || to.Elem().Kind() == reflect.Uint8 || decodesItself(to)
	if matched {
		return data, nil
	}
	toSlice := splitText(reflect.ValueOf(data).String(), ",")
	return toSlice, nil
}

// stringToMap reads a string bound for a map as key=value entries (see
// [parseMapEntries]): "team=core,tier=1" fills a map[string]string. A map of
// structs, or a map type that decodes itself, takes the string as it is.
func stringToMap(from, to reflect.Type, data any) (any, error) {
	kind := from.Kind()
	if kind != reflect.String || !textMap(to) {
		return data, nil
	}
	toMap, err := parseMapEntries(reflect.ValueOf(data).String())
	return toMap, err
}

// SplitList is s as the elements of a list a sep tag splits it into (see
// splitText), as decoding input.
func SplitList(s, sep string) []any {
	parts := splitText(s, sep)
	out := make([]any, len(parts))
	for i, p := range parts {
		out[i] = p
	}
	return out
}

// tagText is the input the text s of a tag beside tag is: s, the elements a
// sep tag there splits it into, or the value it holds as JSON under
// format:"json".
func tagText(tag reflect.StructTag, s string) (any, error) {
	if JsonFormat(tag) {
		text, err := jsontext.Parse([]byte(s))
		return text, err
	}
	sep, ok := tag.Lookup("sep")
	if ok {
		text := SplitList(s, sep)
		return text, nil
	}
	return s, nil
}

// JsonFormat reports a field whose strings hold JSON: format:"json".
func JsonFormat(tag reflect.StructTag) bool {
	ok := tag.Get("format") == "json"
	return ok
}

// JSONHint is how one string sets a value of n, a struct or a list or map of
// them, which no other text does; "" for any other value.
func JSONHint(n *Node) string {
	var value string
	switch {
	case n.Kind == NodeBranch:
		value = "a struct"
	case n.Kind == NodeList && n.Elem.Kind == NodeBranch:
		value = "a list of structs"
	case n.Kind == NodeMap && n.Elem.Kind == NodeBranch:
		value = "a map of structs"
	default:
		return ""
	}
	hint := value + ` takes one JSON value from a field tagged format:"json"`
	return hint
}

// textMap reports a map one string can fill: string keys, values that are
// not structs, and no decoding of its own.
func textMap(t reflect.Type) bool {
	ok := t.Kind() == reflect.Map && t.Key().Kind() == reflect.String && !IsBranch(DerefType(t.Elem())) && !decodesItself(t)
	return ok
}

// DecodeTag decodes s, the text of a tag of a field of type t whose tags are
// tag, into a new value of type t as a tag default decodes: split by a sep
// tag or parsed as JSON, weakly typed, through the built-in hooks, with every
// key a field's.
func DecodeTag(t reflect.Type, tag reflect.StructTag, s string) (reflect.Value, error) {
	in, err := tagText(tag, s)
	if err != nil {
		return reflect.Value{}, err
	}
	out := reflect.New(t)
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:       BuiltinDecodeHook(),
		WeaklyTypedInput: true,
		ErrorUnused:      true,
		TagName:          "koanf",
		Result:           out.Interface(),
	})
	if err != nil {
		return reflect.Value{}, err
	}
	err = dec.Decode(in)
	if err != nil {
		return reflect.Value{}, err
	}
	elem := out.Elem()
	return elem, nil
}

// VariableSetsField reports a field one environment variable can set whole:
// any field whose strings are JSON, else as variableSets says.
func VariableSetsField(tag reflect.StructTag, t reflect.Type) bool {
	ok := JsonFormat(tag) || variableSets(t)
	return ok
}

// variableSets reports a value one environment variable can set whole: not
// a section, a list of sections, or a map a string cannot fill.
func variableSets(t reflect.Type) bool {
	t = DerefType(t)
	switch {
	case decodesItself(t):
		return true
	case IsBranch(t):
		return false
	case t.Kind() == reflect.Map:
		ok := textMap(t)
		return ok
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		ok := !IsBranch(DerefType(t.Elem()))
		return ok
	}
	return true
}

func decodesItself(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	ok := p.Implements(textUnmarshaler) || p.Implements(mapstructureUnmarshaler)
	return ok
}

// parseMapEntries reads comma-separated key=value entries, a value running to
// the next comma and keeping any "=" after the first. Entries are list
// elements (see [ListElements]): "team=core, tier=1," is two. An empty string
// is an empty map. Errors name an entry by position, never by its text, which
// may hold a credential.
func parseMapEntries(s string) (map[string]any, error) {
	out := map[string]any{}
	for i, entry := range splitText(s, ",") {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			err := fmt.Errorf("map entry %d is not key=value", i+1)
			return nil, err
		}
		_, dup := out[k]
		if dup {
			err := fmt.Errorf("map entry %d repeats a key", i+1)
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

var DurationType = reflect.TypeFor[time.Duration]() //nolint:gochecknoglobals // immutable reflect type

func TextMarshaler(v reflect.Value) (encoding.TextMarshaler, bool) {
	m, ok := v.Interface().(encoding.TextMarshaler)
	if ok {
		return m, true
	}
	pointerTo := reflect.PointerTo(v.Type())
	typeFor := reflect.TypeFor[encoding.TextMarshaler]()
	if pointerTo.Implements(typeFor) {
		// Map values are not addressable; use a copy for pointer-receiver methods.
		p := reflect.New(v.Type())
		p.Elem().Set(deepcopy.Value(v))
		marshaler := p.Interface().(encoding.TextMarshaler)
		return marshaler, true
	}
	return nil, false
}

var textMarshalerTyp = reflect.TypeFor[encoding.TextMarshaler]() //nolint:gochecknoglobals // immutable reflect type

// MarshalsText reports a type that is, or whose pointer is, a
// TextMarshaler: only a type with methods can be, so a parser's scalars are
// never boxed to ask.
func MarshalsText(t reflect.Type) bool {
	if t.Implements(textMarshalerTyp) {
		return true
	}
	ok := t.Kind() != reflect.Interface && reflect.PointerTo(t).Implements(textMarshalerTyp)
	return ok
}
