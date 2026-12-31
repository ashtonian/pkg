//go:build goexperiment.jsonv2

package gowalker

import (
	"encoding/json/jsontext"
	"reflect"
)

// jsonEmbedRule follows encoding/json/v2's embed option. A fallback
// accepts names from the value, so it has no field name to register.
func jsonEmbedRule(t reflect.Type) (FieldRule, bool) {
	pointer := t.Kind() == reflect.Pointer && t.Name() == ""
	if pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.Struct:
		inline := FieldRule{Inline: true, InlineLeaf: true}
		return inline, true
	case t == reflect.TypeFor[jsontext.Value](),
		t.Kind() == reflect.Map && t.Key().Kind() == reflect.String && !jsonCodesItself(t.Key()):
		skip := FieldRule{Skip: true}
		return skip, true
	}
	return FieldRule{}, false
}
