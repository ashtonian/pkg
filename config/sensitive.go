package config

import (
	"reflect"
)

// uncheckedHolder reports a value printed whole that could hold a sensitive
// value the walk did not inspect: a struct decoded from text or by its own
// decoder, or a slice of them, whose %v text would show every field. An
// empty container shows nothing.
func uncheckedHolder(v reflect.Value) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Array:
		vLen := v.Len()
		if vLen == 0 {
			return false
		}
	}
	ok := mayHoldSensitive(v.Type(), map[reflect.Type]bool{})
	return ok
}

// taggedSensitive reports a field its tag makes sensitive: sensitive:"true",
// or a secret:"<ref>" tag naming where its value comes from. Any sensitive
// value but "false" counts, so a misspelled one still redacts; loading
// refuses it (see checkTags).
func taggedSensitive(tag reflect.StructTag) bool {
	secret := tag.Get("secret")
	v, ok := tag.Lookup("sensitive")
	matched := ok && v != "false" || secret != "" && secret != "-"
	return matched
}

// nameSensitive reports a field its name makes sensitive: one named like a
// credential that does not opt out with sensitive:"false".
func nameSensitive(f reflect.StructField) bool {
	ok := f.Tag.Get("sensitive") != "false" && isSensitiveName(f.Name) && textCapable(f.Type)
	return ok
}

// textCapable limits credential-name inference to types that can contain text.
func textCapable(t reflect.Type) bool {
	ok := textCapableType(t, map[reflect.Type]bool{})
	return ok
}

func textCapableType(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = derefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	pointerTo := reflect.PointerTo(t)
	if pointerTo.Implements(textUnmarshaler) {
		return true
	}
	kind := t.Kind()
	switch kind {
	case reflect.String, reflect.Map, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		ok := t.Elem().Kind() == reflect.Uint8 || textCapableType(t.Elem(), seen)
		return ok
	case reflect.Struct:
		for f := range t.Fields() {
			if f.IsExported() && textCapableType(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

// mayHoldSensitive reports whether a value of type t could hold a sensitive
// value beneath it: a struct field tagged sensitive:"true" or named like a
// credential, or a map or interface, whose keys are only known per value.
// Every exported field counts — of a struct decoded from text as much as of
// any other, and a koanf:",remain" field's map — because a custom decoder
// may fill any of them. A type already being inspected adds nothing.
func mayHoldSensitive(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = derefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	kind := t.Kind()
	switch kind {
	case reflect.Map, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		ok := mayHoldSensitive(t.Elem(), seen)
		return ok
	case reflect.Struct:
		view, err := compileView(t)
		if err != nil {
			return true // diagnostics withhold a value whose structure is invalid
		}
		for _, f := range view.Root().DeclaredFields() {
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			if taggedSensitive(f.Tag) || nameSensitive(f) || mayHoldSensitive(f.Type, seen) {
				return true
			}
		}
	}
	return false
}
