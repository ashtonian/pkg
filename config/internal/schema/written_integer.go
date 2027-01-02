package schema

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/decode"
)

// WrittenInteger is an integer a YAML file holds as a number, with its text:
// YAML reads 010 as 8 whatever the field, and a field's type reads the same
// text in quotes as 10, or as mode 0010. It lasts from the parser to the walk
// of the file's tree (see input.KeyWalk), which knows the field and puts a
// plain value in its place.
type WrittenInteger struct {
	Text  string // as the file writes it
	Value any    // the number YAML makes of it
}

// In is w for a value of type t, no pointer. An integer, a float, a file mode
// and a list of them, which a lone number is one element of, read the text as
// they read it in quotes (see scalarText), except that YAML lets underscores
// stand anywhere in it. Any other type takes YAML's number: a time.Duration
// and a string refuse one, and a type that decodes itself reads it its own way.
func (w WrittenInteger) In(t reflect.Type) any {
	for IsListType(t) && !decodesItself(t) {
		t = DerefType(t.Elem())
	}
	kind := t.Kind()
	if !decode.IsNumber(kind) || t == decode.DurationType || decodesItself(t) {
		return w.Value
	}
	text := strings.ReplaceAll(w.Text, "_", "")
	if t == decode.FileModeType {
		octal := decode.OctalText(text)
		mode, err := strconv.ParseUint(octal, 0, t.Bits())
		if err != nil {
			return w.Text // no mode, as 800 is none; the decode refuses the text
		}
		value := int(mode)
		return value
	}
	decimal := decode.DecimalText(text)
	signed, err := strconv.ParseInt(decimal, 0, strconv.IntSize)
	if err == nil {
		value := int(signed)
		return value
	}
	unsigned, err := strconv.ParseUint(decimal, 0, 64)
	if err == nil {
		return unsigned
	}
	return w.Value // too large for any integer; the decode judges the number
}

// IsListType reports a slice or an array type.
func IsListType(t reflect.Type) bool {
	kind := t.Kind()
	ok := kind == reflect.Slice || kind == reflect.Array
	return ok
}

// YAMLNumbers is v, a value no typed field reads, with each [WrittenInteger] in
// it as the number YAML makes of it. v is only read; what holds none is shared
// with it.
func YAMLNumbers(v any) any {
	numbers, _ := yamlNumbersIn(v)
	return numbers
}

func yamlNumbersIn(v any) (any, bool) {
	switch x := v.(type) {
	case WrittenInteger:
		return x.Value, true
	case map[string]any:
		var out map[string]any
		for k, e := range x {
			n, changed := yamlNumbersIn(e)
			if !changed {
				continue
			}
			if out == nil {
				out = maps.Clone(x)
			}
			out[k] = n
		}
		if out != nil {
			return out, true
		}
	case []any:
		var out []any
		for i, e := range x {
			n, changed := yamlNumbersIn(e)
			if !changed {
				continue
			}
			if out == nil {
				out = slices.Clone(x)
			}
			out[i] = n
		}
		if out != nil {
			return out, true
		}
	}
	return v, false
}
