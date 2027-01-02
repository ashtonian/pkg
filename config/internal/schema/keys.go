package schema

import (
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/decode"
)

//nolint:gochecknoglobals // immutable reflect types
var (
	mapstructureUnmarshaler = reflect.TypeFor[mapstructure.Unmarshaler]()
	textUnmarshaler         = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// Opaque reports a type decoding hands its input whole: it decodes itself or
// reads text (see [decode.ReadsText]), or it is an interface.
func Opaque(t reflect.Type) bool {
	kind := t.Kind()
	if kind == reflect.Interface {
		return true
	}
	ok := reflect.PointerTo(t).Implements(mapstructureUnmarshaler) || kind == reflect.Struct && decode.ReadsText(t)
	return ok
}

func IsList(v reflect.Value) bool {
	ok := v.Kind() == reflect.Slice || v.Kind() == reflect.Array
	return ok
}

// KeysAsText reports a map key type whose text, as its KeyCodec writes it,
// decodes back to the key whatever a load's decode hooks: a predeclared
// string or integer type. A source carries a map keyed by any other type
// with its own keys, and it replaces what lies beneath it whole: a caller's
// decode hook may read a named type its own way ("red" for a color whose
// codec writes "1"), which no text the codec writes would survive.
func KeysAsText(t reflect.Type) bool {
	pkgPath := t.PkgPath()
	if pkgPath != "" {
		return false
	}
	kind := t.Kind()
	switch kind {
	case reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// A sep rewrite can turn a typed map's string into a list.
func SetMapValue(out, key, val reflect.Value) reflect.Value {
	valType := val.Type()
	elem := out.Type().Elem()
	if !valType.AssignableTo(elem) {
		wide := reflect.MakeMapWithSize(reflect.MapOf(out.Type().Key(), reflect.TypeFor[any]()), out.Len()+1)
		for it := out.MapRange(); it.Next(); {
			wide.SetMapIndex(it.Key(), it.Value())
		}
		out = wide
	}
	out.SetMapIndex(key, val)
	return out
}

// StringValue is the text v holds, when it holds a string.
func StringValue(v reflect.Value) (string, bool) {
	kind := v.Kind()
	if kind == reflect.Interface {
		v = v.Elem()
	}
	matched := !v.IsValid() || v.Kind() != reflect.String
	if matched {
		return "", false
	}
	vString := v.String()
	return vString, true
}

// AliasNames returns the former keys a field's alias tag lists.
func AliasNames(tag reflect.StructTag) []string {
	v, ok := tag.Lookup("alias")
	if !ok {
		return nil
	}
	names := strings.Split(v, ",")
	return names
}

// ExtensionPrefix begins a top-level key that a source holds for itself, such
// as a YAML anchor's (see AcceptsExtensions).
const ExtensionPrefix = "x-"

// AcceptsExtensions reports whether a load of root n leaves a source's
// top-level keys beginning with ExtensionPrefix alone. A root with a key or
// alias of its own that begins so does not, since one of them misspelt would
// then pass for an extension, nor does one whose remain field collects them.
func (n *Node) AcceptsExtensions() bool {
	if n.AcceptsUnknown {
		return false
	}
	for _, f := range n.Fields {
		names := append(AliasNames(f.StructField.Tag), f.Key)
		own := slices.ContainsFunc(names, func(name string) bool {
			extension := strings.HasPrefix(strings.ToLower(name), ExtensionPrefix)
			return extension
		})
		if own {
			return false
		}
	}
	return true
}

// TextKeyed is data with each map keyed by any (map[any]any), held in a map
// or list of it, keyed by its keys' text, so that it merges as the
// map[string]any it stands for. data is only read; what needs no change is
// shared with it.
func TextKeyed(data map[string]any) map[string]any {
	out, _ := StringKeysIn(data)
	keyed := out.(map[string]any)
	return keyed
}

func StringKeysIn(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		var out map[string]any
		for k, e := range x {
			n, changed := StringKeysIn(e)
			if changed {
				if out == nil {
					out = maps.Clone(x)
				}
				out[k] = n
			}
		}
		if out == nil {
			return x, false
		}
		return out, true
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, _ := StringKeysIn(e)
			out[fmt.Sprintf("%v", k)] = n
		}
		return out, true
	case []any:
		// A list's own maps only: a list inside it is its element's to decode.
		var out []any
		for i, e := range x {
			switch e.(type) {
			case map[string]any, map[any]any:
				n, changed := StringKeysIn(e)
				if changed {
					if out == nil {
						out = slices.Clone(x)
					}
					out[i] = n
				}
			}
		}
		if out == nil {
			return x, false
		}
		return out, true
	}
	return v, false
}
