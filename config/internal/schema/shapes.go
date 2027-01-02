package schema

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/decode"
)

// plans holds how each type a load meets is decoded.
var plans = decode.NewPlans(structShapes{}) //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

// PlanOf is how a value of type t is decoded.
func PlanOf(t reflect.Type) *decode.Plan {
	p := plans.Of(t)
	return p
}

// structShapes reads config tags for the decoder.
type structShapes struct{}

// Section is the fields of t that are keys, those of the structs it squashes
// among them. It reads the struct itself and not its node, which a schema is
// still building when it decodes a tag's value; [checkTags] is what refuses a
// tag that means nothing.
func (structShapes) Section(t reflect.Type) decode.Section {
	var s decode.Section
	var depths []int
	walking := map[reflect.Type]bool{}
	var walk func(t reflect.Type, index []int)
	walk = func(t reflect.Type, index []int) {
		if walking[t] {
			return // a struct that squashes itself, which no schema accepts
		}
		walking[t] = true
		defer delete(walking, t)
		for i := range t.NumField() {
			f := t.Field(i)
			at := append(slices.Clone(index), i)
			key, skip := FieldKey(f)
			switch {
			case f.IsExported() && f.Type.Kind() == reflect.Map && ConfigTag(f).Has("remain"):
				s.Remain = &decode.Field{Index: at, Type: f.Type}
			case skip, unexportedSquashedPointer(f):
			case key != "":
				s.Fields = append(s.Fields, decode.Field{Key: key, Index: at, Type: f.Type})
				depths = append(depths, len(at))
			case f.Type.Kind() == reflect.Struct:
				walk(f.Type, at)
			case f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct:
				s.Squashed = append(s.Squashed, at)
				walk(f.Type.Elem(), at)
			}
		}
	}
	walk(t, nil)
	spellAlike(s.Fields, depths)
	return s
}

// spellAlike gives fields whose keys differ only in letter case the key of the
// outermost, which is the one a source's keys are written to (see
// input.KeyWalk). One key sets them all.
func spellAlike(fields []decode.Field, depths []int) {
	outermost := make(map[string]int, len(fields))
	for i, f := range fields {
		folded := strings.ToLower(f.Key)
		other, ok := outermost[folded]
		if !ok || depths[i] < depths[other] {
			outermost[folded] = i
		}
	}
	for i := range fields {
		folded := strings.ToLower(fields[i].Key)
		fields[i].Key = fields[outermost[folded]].Key
	}
}

// Entries is the exported fields of v by key, as a source writing them would
// hold them: those of squashed structs and what its remain field collects
// among them, and without those an omitempty or omitzero option leaves out.
func (s structShapes) Entries(v reflect.Value) map[string]any {
	entries := map[string]any{}
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		tag := ConfigTag(f)
		if !f.IsExported() || tag.Name == "-" {
			continue
		}
		value := v.Field(i)
		omitted := tag.Has("omitempty") && isEmpty(value) || tag.Has("omitzero") && value.IsZero()
		if omitted {
			continue
		}
		switch {
		case tag.Has("squash"):
			squashed := DerefValue(value)
			kind := squashed.Kind()
			if kind != reflect.Struct {
				continue
			}
			maps.Copy(entries, s.Entries(squashed))
		case tag.Has("remain") && value.Kind() == reflect.Map:
			for it := value.MapRange(); it.Next(); {
				key := EntryName(it.Key())
				entries[key] = it.Value().Interface()
			}
		case tag.Name == "":
			entries[f.Name] = value.Interface()
		default:
			entries[tag.Name] = value.Interface()
		}
	}
	return entries
}

// isEmpty is encoding/json's omitempty rule.
func isEmpty(v reflect.Value) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		ok := v.Len() == 0
		return ok
	case reflect.Struct:
		return false
	}
	ok := v.IsZero()
	return ok
}

// Whole reports a type whose node is a leaf.
func (structShapes) Whole(t reflect.Type) bool {
	ok := nodeKind(t) == NodeLeaf
	return ok
}

func (structShapes) EntryName(k reflect.Value) string {
	name := EntryName(k)
	return name
}
