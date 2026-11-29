package config

import (
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"
)

// keyWalk rewrites one source's tree so every key naming a struct field is
// spelled as the field is, and every map entry's key as its text (see
// keyCodec). Sources merge key by key, and mapstructure prefers a key
// spelled exactly like the field over one that matches only in letter case;
// without the rewrite, a higher-precedence "Port" would lose to a default
// "port", and an entry written "010" and another written "8" would both
// decode into key 8 in no fixed order. Types are kept unless splitting a
// sep field requires a wider container. Decode hooks are not run, and a
// custom decoder's value — an UnmarshalMapstructure or TextUnmarshaler
// type, or an interface — is left as written, as is a map key the built-in
// decoding cannot read. A key an alias tag names is rewritten to its field's
// key, a string set for a field with a sep tag is split into the list its
// separator makes, and one set for a format:"json" field is parsed and
// walked as the value it holds. It records a source that spells one field
// or entry two ways, every alias it rewrote, and every string that is not
// JSON.
type keyWalk struct {
	schema  *schemaNode
	twice   []string
	aliased []string  // "old.key (now new.key)"
	notJSON []string  // "key (line n)"; never the text
	noText  []keyPath // the keys of structs whose MarshalText failed; never the text
	unknown []UnknownKey
	// unkeyed is the koanf:"-" fields of each typed section the source
	// sets, which its tree cannot hold (see unkeyed.go).
	unkeyed []unkeyedFields
}

// tree rewrites the top level of a source.
func (w *keyWalk) tree(root reflect.Type, data map[string]any) map[string]any {
	out, ok := w.value(root, data, nil).(map[string]any)
	if !ok {
		return data
	}
	return out
}

var (
	mapstructureUnmarshaler = reflect.TypeFor[mapstructure.Unmarshaler]()
	textUnmarshaler         = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// opaque reports a type decoding hands its input whole: it decodes itself,
// or it is an interface.
func opaque(t reflect.Type) bool {
	kind := t.Kind()
	if kind == reflect.Interface {
		return true
	}
	p := reflect.PointerTo(t)
	ok := p.Implements(mapstructureUnmarshaler) || t.Kind() == reflect.Struct && p.Implements(textUnmarshaler)
	return ok
}

func (w *keyWalk) value(t reflect.Type, data any, path keyPath) any {
	if data == nil {
		return nil
	}
	t = derefType(t)
	if opaque(t) {
		whole := w.whole(t, data, path)
		return whole
	}
	v := reflect.ValueOf(data)
	switch {
	case t.Kind() == reflect.Struct && v.Kind() == reflect.Map:
		structMap := w.structMap(t, v, path)
		return structMap
	case isBranch(t) && derefValue(v).Kind() == reflect.Struct && derefValue(v).Type() == t:
		section := w.section(t, v, path)
		return section
	case t.Kind() == reflect.Map && v.Kind() == reflect.Map:
		mapValues := w.mapValues(t, v, path)
		return mapValues
	case t.Kind() == reflect.Map && isList(v):
		elements := w.elements(t, v, path) // mapstructure merges a list of maps into one map
		return elements
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && isList(v):
		elements := w.elements(t.Elem(), v, path)
		return elements
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && v.Kind() == reflect.Map:
		value := w.value(t.Elem(), data, path.index(0)) // weakly typed: a map is a one-element slice
		return value
	}
	return data
}

// whole is data for a value of type t that decodes whole, as the merge
// carries it (see merge_input.go): where t decodes from text, a struct whose
// state the merge's copy would lose, such as netip.Addr, is its text; where t
// is an interface, so is each such struct data holds.
func (w *keyWalk) whole(t reflect.Type, data any, path keyPath) any {
	kind := t.Kind()
	if kind == reflect.Interface {
		whole := dynamicInput(data, path, w.failText)
		return whole
	}
	matched := t.Kind() != reflect.Struct || !reflect.PointerTo(t).Implements(textUnmarshaler)
	if matched {
		return data
	}
	text, ok, err := mergeText(reflect.ValueOf(data))
	switch {
	case !ok:
		return data
	case err != nil:
		w.failText(path)
		return data
	}
	return text
}

func (w *keyWalk) failText(at keyPath) {
	w.noText = append(w.noText, diagnosticPath(w.schema, at))
}

// section is v, a typed value of section t, as the merge carries it: its
// fields by key, and the keys its remain field holds, in a wholeMap, so it
// replaces the section beneath as the typed value does, and a higher source
// sets one key of it as it sets one key of a nested map. Its koanf:"-"
// fields are recorded in w.unkeyed.
func (w *keyWalk) section(t reflect.Type, v reflect.Value, path keyPath) any {
	n, err := schemaOf(t)
	if err != nil {
		section := v.Interface()
		return section
	}
	v = derefValue(v)
	if len(n.unkeyed) > 0 {
		w.unkeyed = append(w.unkeyed, recordUnkeyed(path, v, n.unkeyed))
	}
	out := make(map[string]any, len(n.fields))
	for m, vals := range n.members(side{v: v, present: true}, side{}, false) {
		if vals[0].IsValid() {
			out[m.seg.name] = w.elem(anyType, m.declared(), vals[0], path.child(m.seg)).Interface()
		}
	}
	section := wholeMap(out)
	return section
}

func isList(v reflect.Value) bool {
	ok := v.Kind() == reflect.Slice || v.Kind() == reflect.Array
	return ok
}

// structMap rewrites the keys of map v, decoded into struct type t. A map
// keyed by anything but strings is keyed by their text, as koanf keys it.
func (w *keyWalk) structMap(t reflect.Type, v reflect.Value, path keyPath) any {
	n, err := schemaOf(t)
	if err != nil {
		structMap := v.Interface()
		return structMap
	}
	out := reflect.MakeMapWithSize(mapStringAnyType, v.Len())
	written := make(map[string]reflect.Value, v.Len())
	for _, k := range v.MapKeys() {
		written[fmt.Sprint(k.Interface())] = v.MapIndex(k)
	}
	claimed := make(map[string]string, len(written)) // field key → the key written
	for _, k := range slices.Sorted(maps.Keys(written)) {
		f, alias := n.lookup(k)
		if f == nil {
			value := written[k]
			r := n.remain
			if r != nil {
				// The remain field collects it: a value of its element
				// type, rewritten as a field of that type would be.
				value = w.elem(out.Type().Elem(), r.sf.Type.Elem(), value, path.member(k))
			} else {
				at := path.member(k)
				u := UnknownKey{Key: diagnosticPath(w.schema, at).String()}
				atString := at.String()
				if u.Key == atString {
					field := closestField(n, k)
					if field != "" {
						u.Suggestion = path.field(field).String()
					}
				}
				w.unknown = append(w.unknown, u)
			}
			out.SetMapIndex(reflect.ValueOf(k).Convert(out.Type().Key()), value)
			continue
		}
		key, ft, tag := f.key, f.sf.Type, f.sf.Tag
		prev, dup := claimed[key]
		if dup {
			w.spelledTwice(path.field(key), prev, k)
			continue
		}
		claimed[key] = k
		if alias {
			at := path.field(key)
			safe := diagnosticPath(w.schema, at)
			if len(safe) < len(at) {
				w.aliased = append(w.aliased, safe.String()+" (sensitive contents)")
			} else {
				w.aliased = append(w.aliased, fmt.Sprintf("%s (now %s)", path.field(k), at))
			}
		}
		raw := written[k]
		s, ok := stringValue(raw)
		if ok && jsonFormat(tag) {
			parsed, err := parseJSON([]byte(s))
			if err != nil {
				w.notJSON = append(w.notJSON, w.jsonProblem(path.field(key), s, err))
				out.SetMapIndex(reflect.ValueOf(key).Convert(out.Type().Key()), raw)
				continue
			}
			raw = reflect.ValueOf(&parsed).Elem() // JSON null stays an explicit null
		}
		val := w.elem(out.Type().Elem(), ft, raw, path.field(key))
		sep, ok := tag.Lookup("sep")
		matched := ok && val.Kind() == reflect.String
		if matched {
			val = reflect.ValueOf(splitList(val.String(), sep))
		}
		out = setMapValue(out, reflect.ValueOf(key).Convert(out.Type().Key()), val)
	}
	structMap := keepWhole(v, out)
	return structMap
}

// mapValues follows the values of map v, set for a map of type declared,
// into its element type, each entry's path naming it by its key's text (see
// keyCodec). A typed map whose keys' text decodes back to them becomes a
// wholeMap keyed by that text (see textKeyedMap), as a map[string]any from
// a file is keyed, so a higher source can set one entry, or one key within
// an entry. A source's map[string]any is keyed by the same text: each key
// the built-in decoding reads is rewritten to its key's text, so every
// source names an entry one way and precedence holds across spellings;
// one the decoding cannot read stays as written, for a decode hook to read
// or the decoder to refuse.
func (w *keyWalk) mapValues(declared reflect.Type, v reflect.Value, path keyPath) any {
	if v.IsNil() {
		mapValues := v.Interface()
		return mapValues
	}
	elem := declared.Elem()
	t := v.Type()
	source := t == mapStringAnyType || t == reflect.TypeFor[wholeMap]()
	if !source {
		m, ok := textKeyedMap(v, func(k string, e reflect.Value) any {
			entry := w.elem(t.Elem(), elem, e, path.key(k)).Interface()
			return entry
		})
		if ok {
			return m
		}
	}
	codec := keyCodecOf(declared.Key())
	if !source || codec == nil || codec.plain {
		// Typed keys, or source text that is already the key's.
		out := reflect.MakeMapWithSize(t, v.Len())
		for _, k := range v.MapKeys() {
			out = setMapValue(out, k, w.elem(t.Elem(), elem, v.MapIndex(k), path.key(entryName(k))))
		}
		mapValues := keepWhole(v, out)
		return mapValues
	}
	written := make(map[string]string, v.Len()) // an entry's text → the key it was written as
	out := reflect.MakeMapWithSize(t, v.Len())
	for _, k := range slices.SortedFunc(slices.Values(v.MapKeys()), func(a, b reflect.Value) int {
		cmp := strings.Compare(a.String(), b.String())
		return cmp
	}) {
		name := k.String()
		text, err := codec.canonical(name)
		if err == nil {
			name = text
		}
		prev, dup := written[name]
		if dup {
			w.spelledTwice(path.key(name), prev, k.String())
			continue
		}
		written[name] = k.String()
		out = setMapValue(out, reflect.ValueOf(name).Convert(t.Key()), w.elem(t.Elem(), elem, v.MapIndex(k), path.key(name)))
	}
	mapValues := keepWhole(v, out)
	return mapValues
}

// spelledTwice records that a source set the key at under two spellings.
func (w *keyWalk) spelledTwice(at keyPath, first, second string) {
	safe := diagnosticPath(w.schema, at)
	if len(safe) < len(at) {
		w.twice = append(w.twice, safe.String()+" (sensitive contents)")
		return
	}
	w.twice = append(w.twice, fmt.Sprintf("%s (as %q and %q)", at, first, second))
}

// textKeyedMap is typed map v in its merge shape when its keys' text
// decodes back to them (keysAsText): a wholeMap keyed by that text, holding
// entry(key text, value) for each entry. ok is false for any other key
// type, a named one included; a source carries such a map with its own
// keys, and it replaces what lies beneath it whole. Its entries are still
// named, and found, by their keys' text (see keyCodec).
func textKeyedMap(v reflect.Value, entry func(key string, value reflect.Value) any) (m wholeMap, ok bool) {
	key := v.Type().Key()
	if !keysAsText(key) {
		return nil, false
	}
	m = make(wholeMap, v.Len())
	for it := v.MapRange(); it.Next(); {
		k := entryName(it.Key())
		m[k] = entry(k, it.Value())
	}
	return m, true
}

// keysAsText reports a map key type whose text, as its keyCodec writes it,
// decodes back to the key whatever a load's decode hooks: a predeclared
// string or integer type. A source carries a map keyed by any other type
// with its own keys, and it replaces what lies beneath it whole: a caller's
// decode hook may read a named type its own way ("red" for a color whose
// codec writes "1"), which no text the codec writes would survive.
func keysAsText(t reflect.Type) bool {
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

// elements follows each element of list v into type elem. A nil slice stays
// nil.
func (w *keyWalk) elements(elem reflect.Type, v reflect.Value, path keyPath) any {
	kind := v.Kind()
	if kind == reflect.Slice && v.IsNil() {
		elements := v.Interface()
		return elements
	}
	out := reflect.New(v.Type()).Elem()
	kind = v.Kind()
	if kind == reflect.Slice {
		out = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
	}
	for i := range v.Len() {
		val := w.elem(v.Type().Elem(), elem, v.Index(i), path.index(i))
		valType := val.Type()
		typeElem := out.Type().Elem()
		if !valType.AssignableTo(typeElem) {
			wide := reflect.MakeSlice(reflect.TypeFor[[]any](), v.Len(), v.Len())
			for j := range i {
				wide.Index(j).Set(out.Index(j))
			}
			out = wide
		}
		out.Index(i).Set(val)
	}
	elements := out.Interface()
	return elements
}

// elem rewrites one held value, decoded into t, and returns it as a value
// ready for its container, widened if the rewrite changed its type.
func (w *keyWalk) elem(held, t reflect.Type, v reflect.Value, path keyPath) reflect.Value {
	kind := v.Kind()
	if kind == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		elem := reflect.Zero(held)
		return elem
	}
	r := reflect.ValueOf(w.value(t, v.Interface(), path))
	if !r.IsValid() {
		elem := reflect.Zero(held)
		return elem
	}
	return r
}

// A sep rewrite can turn a typed map's string into a list.
func setMapValue(out, key, val reflect.Value) reflect.Value {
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

// stringValue is the text v holds, when it holds a string.
func stringValue(v reflect.Value) (string, bool) {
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

// jsonProblem names a key whose string is not JSON, by the line the parser
// stopped on; the parser's message, which can quote the text, is left out.
func (w *keyWalk) jsonProblem(at keyPath, s string, err error) string {
	shown := diagnosticPath(w.schema, at).orRoot()
	line := parserLine(err, []byte(s))
	if line > 0 {
		jsonProblem := fmt.Sprintf("%s (line %d)", shown, line)
		return jsonProblem
	}
	return shown
}

// aliasNames returns the former keys a field's alias tag lists.
func aliasNames(tag reflect.StructTag) []string {
	v, ok := tag.Lookup("alias")
	if !ok {
		return nil
	}
	names := strings.Split(v, ",")
	return names
}

// textKeyed is data with each map keyed by anything but strings, held in
// a map or list of it, keyed by its keys' text — koanf's normalization of a
// source before it merges, applied to a copy so both the merge and the
// origins see one tree. What needs no change is shared.
func textKeyed(data map[string]any) map[string]any {
	out, _ := stringKeysIn(data)
	keyed := out.(map[string]any)
	return keyed
}

func stringKeysIn(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		var out map[string]any
		for k, e := range x {
			n, changed := stringKeysIn(e)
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
			n, _ := stringKeysIn(e)
			out[fmt.Sprintf("%v", k)] = n
		}
		return out, true
	case []any:
		// koanf looks at a list's maps only, not at lists inside it.
		var out []any
		for i, e := range x {
			switch e.(type) {
			case map[string]any, map[any]any:
				n, changed := stringKeysIn(e)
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
