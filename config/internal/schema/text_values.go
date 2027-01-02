package schema

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/jsontext"
)

// FileModeText is the text an fs.FileMode is read back from: "0644".
func FileModeText(mode uint64) string {
	text := fmt.Sprintf("%#o", mode)
	return text
}

func floatKind(k reflect.Kind) bool {
	matched := k == reflect.Float32 || k == reflect.Float64
	return matched
}

// NonFinite reports v, or what it points to, as a NaN or an infinity bound
// for a float of type t.
func NonFinite(t reflect.Type, v reflect.Value) bool {
	v = DerefValue(v)
	bothFloats := floatKind(t.Kind()) && floatKind(v.Kind())
	if !bothFloats {
		return false
	}
	nonFinite := !decode.Finite(v.Float())
	return nonFinite
}

// splitText is s as the elements of a list split on sep (see
// [decode.ListElements]), or with sep "none" as one element, kept as written. An
// empty s is no elements.
func splitText(s, sep string) []string {
	if s == "" {
		return []string{}
	}
	if sep == "none" {
		text := []string{s}
		return text
	}
	text := decode.ListElements(strings.Split(s, sep))
	return text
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
	hint := value + takesJSON
	return hint
}

const takesJSON = ` takes one JSON value from a field tagged format:"json"`

// DecodeTag decodes s, the text of a tag of a field of type t whose tags are
// tag, into a new value of type t as a tag default decodes: split by a sep
// tag or parsed as JSON, with every key a field's.
func DecodeTag(t reflect.Type, tag reflect.StructTag, s string) (reflect.Value, error) {
	in, err := tagText(tag, s)
	if err != nil {
		return reflect.Value{}, err
	}
	v, err := PlanOf(t).New(in)
	return v, err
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
		ok := PlanOf(t).ReadsEntries()
		return ok
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		ok := !IsBranch(DerefType(t.Elem()))
		return ok
	}
	return true
}

func decodesItself(t reflect.Type) bool {
	ok := decode.ReadsText(t) || decode.DecodesItself(t)
	return ok
}
