package config

import (
	"maps"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// The merge is a plain map the load owns. Merging copies what it takes from a
// source's tree (see settled), so the tree stays as it was read — the origins,
// the shadowed inputs and the entry judge read it after it merged — and no
// map, list or exported field in the merge, or in the config decoded from it,
// is the source's. What a value keeps behind unexported fields is shared (see
// internal/deepcopy).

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
// element by element, anything else in place of what dest holds. src is only
// read, and dest shares nothing with it.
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
		if into == nil { // a source set the map to a typed nil
			into = map[string]any{}
		}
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

// settled is a copy of v as the merge holds it: every wholeMap within it a
// map[string]any, so a later source merges into it by key, and every listEdit
// the list it makes. A map or list v holds in two places is copied for each,
// so a source that sets a key of one leaves the other alone.
func settled(v any) any {
	m, ok := mergedMap(v)
	if ok {
		entries := settledMap(m)
		return entries
	}
	switch x := v.(type) {
	case nil, string, bool, int, int64, float64:
		return v // a parser's scalars, which hold nothing to copy
	case listEdit:
		applyTo := x.applyTo(nil)
		return applyTo
	case []any:
		if x == nil {
			return v
		}
		list := make([]any, len(x))
		for i, e := range x {
			list[i] = settled(e)
		}
		return list
	}
	value := copyInput(v)
	return value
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

// settledMap is settled for a map; a nil one stays nil.
func settledMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, e := range m {
		out[k] = settled(e)
	}
	return out
}

func copyInput(v any) any {
	if v == nil {
		return nil
	}
	input := deepcopy.Value(reflect.ValueOf(v)).Interface()
	return input
}

// inputLen is v's length, when v is a list.
func inputLen(v any) int {
	l := reflect.ValueOf(v)
	if !l.IsValid() || !schema.IsList(l) {
		return 0
	}
	lLen := l.Len()
	return lLen
}

// elementsOf is a fresh list of v's elements, when v is a list.
func elementsOf(v any) []any {
	out := make([]any, inputLen(v))
	l := reflect.ValueOf(v)
	for i := range out {
		out[i] = l.Index(i).Interface()
	}
	return out
}

// mapEntry is what v, a map of a tree, holds at the entry text names: an
// entry of a map[string]any or wholeMap by its key as written, one of a
// typed map by its key's codec.
func mapEntry(v any, text string) (e any, ok bool) {
	tree, isMap := mergedMap(v)
	if isMap {
		e, ok = tree[text]
		return e, ok
	}
	m := reflect.ValueOf(v)
	kind := m.Kind()
	if kind != reflect.Map {
		return nil, false
	}
	k, ok := schema.EntryKey(m, text)
	if !ok {
		return nil, false
	}
	e = m.MapIndex(k).Interface()
	return e, true
}

// mapEntryNames is the text naming each of v's entries, v a map of a tree.
func mapEntryNames(v any) []string {
	tree, isMap := mergedMap(v)
	if isMap {
		entryNames := slices.Collect(maps.Keys(tree))
		return entryNames
	}
	m := reflect.ValueOf(v)
	kind := m.Kind()
	if kind != reflect.Map {
		return nil
	}
	names := make([]string, 0, m.Len())
	for it := m.MapRange(); it.Next(); {
		names = append(names, schema.EntryName(it.Key()))
	}
	return names
}
