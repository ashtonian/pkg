package config

import (
	"maps"
	"reflect"
	"slices"

	kmaps "github.com/knadh/koanf/maps"
)

// Every source's tree is deep-copied as it merges (koanf's maps.Copy). The
// copy keeps a struct only through its exported fields unless it knows the
// type, as it knows time.Time, so a netip.Addr would come out zero. A value
// whose state the copy would lose therefore enters the merge as its
// MarshalText output, and every container the rewrite widens to hold it
// keeps the merge semantics of the typed value it came from.

// A source's tree says two things about each map: its entries, and whether
// it is the source's whole statement of that map. A map[string]any — what a
// file, the environment or a nested provider sets — merges into the map
// beneath key by key. A typed map or section — map[string]Server, a Server
// value, a struct a Defaulter set — arrives as a wholeMap: it replaces what
// the layers beneath set there, as its typed value would. Once merged, every
// map is a map[string]any again, so a higher source sets one key of it as it
// sets one key of any other: mergeTrees is that rule, and the origins, the
// shadowed inputs and key edits follow it.

// wholeMap is a map that replaces the map beneath it rather than merging
// into it by key: a typed map or section of a source, keyed as the merge
// keys it.
type wholeMap map[string]any

var mapStringAnyType = reflect.TypeFor[map[string]any]()

// keepWhole is out, the rewrite of map v: a wholeMap unless v merges by key.
func keepWhole(v, out reflect.Value) any {
	m, ok := out.Interface().(map[string]any)
	switch {
	case !ok:
		whole := out.Interface()
		return whole
	case v.Type() == mapStringAnyType:
		return m
	}
	whole := wholeMap(m)
	return whole
}

// mergeTrees merges src, a source's rewritten tree, into dest, the merge so
// far: a map[string]any into a map key by key, a listEdit into a list
// element by element, anything else in place of what dest holds.
func mergeTrees(src, dest map[string]any) {
	for k, v := range src {
		dest[k] = mergeValue(dest[k], v)
	}
}

// mergeStep is how a value merges over what lies beneath it.
type mergeStep int

const (
	// stepReplace: the value, settled, takes the place of what is there.
	stepReplace mergeStep = iota
	// stepKeys: the value, a map[string]any, sets the keys of the map there
	// one by one, each merged over what that key holds.
	stepKeys
	// stepElements: the value, a listEdit, sets elements of the list there
	// one by one (of an empty list when none is), each merged over what
	// that element holds.
	stepElements
)

// mergeStepOf is how v merges over a value of the merge, overMap reporting
// whether that value is a map a map merges into. It is the merge rule
// itself: mergeValue applies it to the merge, within to one source's edits
// and the judge's spine to what a judgement merges along one key.
func mergeStepOf(overMap bool, v any) mergeStep {
	switch v.(type) {
	case map[string]any:
		if overMap {
			return stepKeys
		}
	case listEdit:
		return stepElements
	}
	return stepReplace
}

// mergeValue is v merged over dest, which it may change. dest is the merge
// so far, every map of which is a map[string]any once settled.
func mergeValue(dest, v any) any {
	into, overMap := dest.(map[string]any)
	step := mergeStepOf(overMap, v)
	switch step {
	case stepKeys:
		mergeTrees(v.(map[string]any), into)
		return into
	case stepElements:
		applyTo := v.(listEdit).applyTo(dest)
		return applyTo
	}
	value := settled(v)
	return value
}

// listEdit sets elements of the list beneath it by index, each merged into
// the element there as mergeValue merges; an index at the list's end
// appends. Only key edits make one, and editTree checks its indexes against
// the list it merges over: those past the end follow one another.
type listEdit map[int]any

// applyTo is the list dest holds with e applied, a fresh list.
func (e listEdit) applyTo(dest any) []any {
	list := elementsOf(dest)
	for _, i := range slices.Sorted(maps.Keys(e)) {
		if i < len(list) {
			list[i] = mergeValue(list[i], e[i])
		} else {
			list = append(list, mergeValue(nil, e[i]))
		}
	}
	return list
}

// settled is v as the merge holds it: every wholeMap within it a
// map[string]any, so a later source merges into it by key, and every
// listEdit the list it makes.
func settled(v any) any {
	m, ok := mergedMap(v)
	if ok {
		entries := settledMap(m)
		return entries
	}
	switch x := v.(type) {
	case listEdit:
		applyTo := x.applyTo(nil)
		return applyTo
	case []any:
		for i, e := range x {
			x[i] = settled(e)
		}
		return x
	}
	return v
}

// mergedMap is v when the merge holds it as a map whose keys are inputs of
// their own: any map of a source's tree, whole or not.
func mergedMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case wholeMap:
		return m, true
	case map[string]any:
		return m, true
	}
	return nil, false
}

func settledMap(m map[string]any) map[string]any {
	for k, e := range m {
		m[k] = settled(e)
	}
	return m
}

// mergeText is the text v enters the merge as when v, or what pointer v
// points at, is a struct that marshals to text and that the merge's copy
// would not keep whole; ok is false when v can enter as it is.
func mergeText(v reflect.Value) (text string, ok bool, err error) {
	v = derefValue(v)
	matched := v.Kind() != reflect.Struct || !marshalsText(v.Type()) || copiedWhole(v)
	if matched {
		return "", false, nil
	}
	m, _ := textMarshaler(v)
	b, err := m.MarshalText()
	text = string(b)
	return text, true, err
}

// copiedWhole reports whether the merge's copy keeps v whole.
func copiedWhole(v reflect.Value) bool {
	in := v.Interface()
	deepEqual := reflect.DeepEqual(kmaps.Copy(map[string]any{"v": in})["v"], in)
	return deepEqual
}

// dynamicInput is data, held by a field of interface type at path, as the
// merge carries it: data itself, except that each struct whose state the
// merge's copy would lose, there or inside a map, list or pointer, is its
// text. failed is called with the path of each whose MarshalText fails.
func dynamicInput(data any, path keyPath, failed func(keyPath)) any {
	out, _ := dynamicValue(reflect.ValueOf(data), path, failed)
	return out
}

// dynamicValue is v as dynamicInput carries it; changed reports a
// replacement within it.
func dynamicValue(v reflect.Value, path keyPath, failed func(keyPath)) (out any, changed bool) {
	if !v.IsValid() {
		return nil, false
	}
	vType := v.Type()
	if !mayHoldText(vType) {
		out = v.Interface()
		return out, false
	}
	kind := v.Kind()
	switch kind {
	case reflect.Interface:
		if v.IsNil() {
			out = v.Interface()
			return out, false
		}
		out, changed = dynamicValue(v.Elem(), path, failed)
		return out, changed
	case reflect.Pointer, reflect.Struct:
		text, ok, err := mergeText(v)
		switch {
		case !ok:
			out = v.Interface()
			return out, false
		case err != nil:
			failed(path)
			out = v.Interface()
			return out, false
		}
		return text, true
	case reflect.Slice, reflect.Array:
		kind = v.Kind()
		if kind == reflect.Slice && v.IsNil() {
			out = v.Interface()
			return out, false
		}
		var list []any
		for i := range v.Len() {
			e, ok := dynamicValue(v.Index(i), path.index(i), failed)
			if ok && list == nil {
				list = make([]any, v.Len())
				for j := range i {
					list[j] = v.Index(j).Interface()
				}
			}
			if list != nil {
				list[i] = e
			}
		}
		if list == nil {
			out = v.Interface()
			return out, false
		}
		return list, true
	case reflect.Map:
		var m reflect.Value
		for it := v.MapRange(); it.Next(); {
			e, ok := dynamicValue(it.Value(), path.member(entryName(it.Key())), failed)
			if ok && !m.IsValid() {
				m = reflect.MakeMapWithSize(reflect.MapOf(v.Type().Key(), reflect.TypeFor[any]()), v.Len())
				for prev := v.MapRange(); prev.Next(); {
					m.SetMapIndex(prev.Key(), prev.Value())
				}
			}
			if m.IsValid() {
				m.SetMapIndex(it.Key(), reflect.ValueOf(&e).Elem())
			}
		}
		if !m.IsValid() {
			out = v.Interface()
			return out, false
		}
		out = keepWhole(v, m)
		return out, true
	}
	out = v.Interface()
	return out, false
}

// mayHoldText reports whether a value of t can hold a struct: anything else
// passes through the copy whole.
func mayHoldText(t reflect.Type) bool {
	for seen := map[reflect.Type]bool{}; !seen[t]; t = t.Elem() {
		seen[t] = true
		kind := t.Kind()
		switch kind {
		case reflect.Interface, reflect.Struct:
			return true
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		default:
			return false
		}
	}
	return false // a type built of itself, such as type T []T, holds no struct
}
