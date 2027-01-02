package schema

import (
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/config/internal/credname"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// UncheckedHolder reports a value printed whole that could hold a sensitive
// value the walk did not inspect: a struct decoded from text or by its own
// decoder, or a slice of them, whose %v text would show every field. An
// empty container shows nothing.
func UncheckedHolder(v reflect.Value) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Array:
		vLen := v.Len()
		if vLen == 0 {
			return false
		}
	}
	ok := MayHoldSensitive(v.Type(), map[reflect.Type]bool{})
	return ok
}

// RedactedText is what a printer or a diff shows for v, a value nothing marks
// sensitive: its text (see [DisplayText]) without the credentials redact.Text
// recognises, and whether there were any.
func RedactedText(v reflect.Value) (string, bool) {
	masked, changed := redact.ByteText(v)
	if changed {
		return masked, true
	}
	text := DisplayText(v)
	masked = redact.Text(text)
	changed = masked != text
	return masked, changed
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

// IsSensitiveName reports whether name, a Go field name or a map key, names a
// credential, by the words of credname.IsSensitiveName.
func IsSensitiveName(name string) bool {
	ok := credname.IsSensitiveName(name)
	return ok
}

// nameSensitive reports a field one of its names makes sensitive: one named
// like a credential (see credentialNamed), of a type that can hold text, that
// does not opt out with sensitive:"false".
func nameSensitive(f reflect.StructField) bool {
	optedOut := f.Tag.Get("sensitive") == "false"
	if optedOut {
		return false
	}
	ok := credentialNamed(f) && TextCapable(f.Type)
	return ok
}

// credentialNamed reports whether one of the names f is known by is a
// credential's: its Go name, its key, a former key its alias tag lists, or a
// variable its env tag lists. A printout shows the key and the variable, not
// the Go name behind them.
func credentialNamed(f reflect.StructField) bool {
	if IsSensitiveName(f.Name) {
		return true
	}
	key := ConfigTag(f).Name
	if IsSensitiveName(key) {
		return true
	}
	for _, listTag := range [...]string{"alias", "env"} {
		names := f.Tag.Get(listTag)
		for name := range strings.SplitSeq(names, ",") {
			if IsSensitiveName(name) {
				return true
			}
		}
	}
	return false
}

// TextCapable limits credential-name inference to types that can contain text.
func TextCapable(t reflect.Type) bool {
	ok := textCapableType(t, map[reflect.Type]bool{})
	return ok
}

func textCapableType(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = DerefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	if decode.ReadsText(t) {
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

// MayHoldSensitive reports whether a value of type t could hold a sensitive
// value beneath it: a struct field tagged sensitive:"true" or named like a
// credential, or a map or interface, whose keys are only known per value.
// Every exported field counts — of a struct decoded from text as much as of
// any other, and a config:",remain" field's map — because a custom decoder
// may fill any of them. A type already being inspected adds nothing.
func MayHoldSensitive(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = DerefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	kind := t.Kind()
	switch kind {
	case reflect.Map, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		ok := MayHoldSensitive(t.Elem(), seen)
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
			if taggedSensitive(f.Tag) || nameSensitive(f) || MayHoldSensitive(f.Type, seen) {
				return true
			}
		}
	}
	return false
}
