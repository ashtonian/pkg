package input

import (
	"bytes"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/jsontext"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// AliasedKey is a key written under a former name, one its field's alias tag
// lists.
type AliasedKey struct {
	Key    string // the key now, or the sensitive field it lies inside
	Former string // the key as written, empty inside a sensitive field
}

// KeyWalk rewrites one source's tree so every key naming a struct field is
// spelled as the field is, and every map entry's key as its text (see
// schema.KeyCodec). Sources merge key by key, and mapstructure prefers a key
// spelled exactly like the field over one that matches only in letter case;
// without the rewrite, a higher-precedence "Port" would lose to a default
// "port", and an entry written "010" and another written "10" would both
// decode into key 10 in no fixed order. Types are kept unless splitting a
// sep field requires a wider container. Decode hooks are not run, and a
// custom decoder's value — an UnmarshalMapstructure or TextUnmarshaler
// type, or an interface — is left as written, as is a map key the built-in
// decoding cannot read. A key an alias tag names is rewritten to its field's
// key, a string set for a field with a sep tag is split into the list its
// separator makes, and one set for a format:"json" field is parsed and
// walked as the value it holds. An integer a YAML file holds with its text (see
// schema.WrittenInteger) becomes the number its field reads, or YAML's where no
// typed field reads it, so the rewritten tree holds none. It records a source
// that spells one field or entry two ways, every alias it rewrote, every string
// that is not JSON, and every float that is not finite.
type KeyWalk struct {
	Schema  *schema.Node
	Twice   []string
	Aliased []AliasedKey
	NotJSON []string // "key (line n)"; never the text
	// NotFinite is the keys of floats set to NaN or an infinity, as YAML's
	// .nan and .inf are; their text is the decode's to refuse. A source's
	// alone: a value the program's own code set is its own.
	NotFinite []string
	Unknown   []UnknownKey
	// Unkeyed is the config:"-" fields of each typed section the source
	// sets, which its tree cannot hold (see UnkeyedSections).
	Unkeyed []UnkeyedFields
}

// Source is data, what the source called name sets, as it merges: maps keyed
// by anything but strings keyed by their text, and every key naming a field
// spelled as the field is. One key set under two spellings, JSON that is
// not, or a float that is not finite fails.
func (w *KeyWalk) Source(name string, root reflect.Type, data map[string]any) (map[string]any, error) {
	tree := w.Tree(root, schema.TextKeyed(data))
	if len(w.Twice) > 0 {
		err := fmt.Errorf("loading %s: %w: keys spelled two ways set one key: %s", name, cfgerr.ErrValidation, strings.Join(w.Twice, ", "))
		return nil, err
	}
	if len(w.NotJSON) > 0 {
		err := fmt.Errorf("loading %s: %w: format:\"json\" values that are not JSON: %s", name, cfgerr.ErrValidation, strings.Join(w.NotJSON, ", "))
		return nil, err
	}
	if len(w.NotFinite) > 0 {
		err := fmt.Errorf("loading %s: %w: floats that are not finite numbers: %s", name, cfgerr.ErrValidation, strings.Join(w.NotFinite, ", "))
		return nil, err
	}
	return tree, nil
}

// Tree rewrites the top level of a source.
func (w *KeyWalk) Tree(root reflect.Type, data map[string]any) map[string]any {
	out, ok := w.Value(root, data, nil).(map[string]any)
	if !ok {
		return data
	}
	return out
}

func (w *KeyWalk) Value(t reflect.Type, data any, path keypath.Path) any {
	if data == nil {
		return nil
	}
	t = schema.DerefType(t)
	integer, written := data.(schema.WrittenInteger)
	if written {
		value := integer.In(t)
		return value
	}
	if schema.Opaque(t) {
		value := schema.YAMLNumbers(data)
		return value
	}
	v := reflect.ValueOf(data)
	switch {
	case t.Kind() == reflect.Struct && v.Kind() == reflect.Map:
		structMap := w.StructMap(t, v, path)
		return structMap
	case schema.IsBranch(t) && schema.DerefValue(v).Kind() == reflect.Struct && schema.DerefValue(v).Type() == t:
		section := w.Section(t, v, path)
		return section
	case t.Kind() == reflect.Map && v.Kind() == reflect.Map:
		mapValues := w.mapValues(t, v, path)
		return mapValues
	case t.Kind() == reflect.Map && schema.IsList(v):
		elements := w.elements(t, v, path) // mapstructure merges a list of maps into one map
		return elements
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && schema.IsList(v):
		elements := w.elements(t.Elem(), v, path)
		return elements
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && v.Kind() == reflect.Map:
		value := w.Value(t.Elem(), data, path.Index(0)) // weakly typed: a map is a one-element slice
		return value
	case schema.NonFinite(t, v):
		w.NotFinite = append(w.NotFinite, schema.DiagnosticPath(w.Schema, path).OrRoot())
	}
	value := schema.YAMLNumbers(data)
	return value
}

// Section is v, a typed value of section t, as the merge carries it: its
// fields by key, and the keys its remain field holds, in a WholeMap, so it
// replaces the section beneath as the typed value does, and a higher source
// sets one key of it as it sets one key of a nested map. Its config:"-"
// fields are recorded in w.unkeyed.
func (w *KeyWalk) Section(t reflect.Type, v reflect.Value, path keypath.Path) any {
	n, err := schema.Of(t)
	if err != nil {
		section := v.Interface()
		return section
	}
	v = schema.DerefValue(v)
	if n.Keyless() {
		section := v.Interface()
		return section
	}
	if len(n.Unkeyed) > 0 {
		w.Unkeyed = append(w.Unkeyed, recordUnkeyed(path, v, n.Unkeyed))
	}
	out := make(map[string]any, len(n.Fields))
	for m, vals := range n.Members(schema.Side{V: v, Present: true}, schema.Side{}, false) {
		if vals[0].IsValid() {
			out[m.Seg.Name] = w.elem(schema.AnyType, m.Declared(), vals[0], path.Child(m.Seg)).Interface()
		}
	}
	section := WholeMap(out)
	return section
}

// StructMap rewrites the keys of map v, decoded into struct type t. A map
// keyed by anything but strings is keyed by their text.
func (w *KeyWalk) StructMap(t reflect.Type, v reflect.Value, path keypath.Path) any {
	n, err := schema.Of(t)
	if err != nil {
		structMap := v.Interface()
		return structMap
	}
	out := reflect.MakeMapWithSize(mapStringAnyType, v.Len())
	written := make(map[string]reflect.Value, v.Len())
	names := make([]string, 0, v.Len())
	plain := v.Type().Key() == reflect.TypeFor[string]()
	entryKey := reflect.New(v.Type().Key()).Elem() // each entry's key in turn: a copy of each would allocate
	for it := v.MapRange(); it.Next(); {
		entryKey.SetIterKey(it)
		var name string
		if plain {
			name = entryKey.String()
		} else {
			name = fmt.Sprint(entryKey.Interface())
		}
		_, twice := written[name]
		if !twice {
			names = append(names, name)
		}
		written[name] = it.Value()
	}
	slices.Sort(names)
	outKey := reflect.New(out.Type().Key()).Elem()   // each field's key in turn
	claimed := make(map[string]string, len(written)) // field key → the key written
	for _, k := range names {
		f, alias := n.Lookup(k)
		if f == nil {
			value := written[k]
			r := n.Remain
			if r != nil {
				// The remain field collects it: a value of its element
				// type, rewritten as a field of that type would be.
				value = w.elem(out.Type().Elem(), r.StructField.Type.Elem(), value, path.Member(k))
			} else {
				at := path.Member(k)
				u := UnknownKey{Key: schema.DiagnosticPath(w.Schema, at).String()}
				atString := at.String()
				if u.Key == atString {
					field := ClosestField(n, k)
					if field != "" {
						u.Suggestion = path.Field(field).String()
					}
				}
				w.Unknown = append(w.Unknown, u)
				value = w.elem(out.Type().Elem(), schema.AnyType, value, at)
			}
			outKey.SetString(k)
			out.SetMapIndex(outKey, value)
			continue
		}
		key, ft, tag := f.Key, f.StructField.Type, f.StructField.Tag
		prev, dup := claimed[key]
		if dup {
			w.spelledTwice(path.Field(key), prev, k)
			continue
		}
		claimed[key] = k
		if alias {
			at := path.Field(key)
			safe := schema.DiagnosticPath(w.Schema, at)
			if len(safe) < len(at) {
				w.Aliased = append(w.Aliased, AliasedKey{Key: safe.String()})
			} else {
				w.Aliased = append(w.Aliased, AliasedKey{Key: at.String(), Former: path.Field(k).String()})
			}
		}
		raw := written[k]
		s, ok := schema.StringValue(raw)
		if ok && schema.JsonFormat(tag) {
			parsed, err := jsontext.Parse([]byte(s))
			if err != nil {
				w.NotJSON = append(w.NotJSON, w.jsonProblem(path.Field(key), s, err))
				outKey.SetString(key)
				out.SetMapIndex(outKey, raw)
				continue
			}
			raw = reflect.ValueOf(&parsed).Elem() // JSON null stays an explicit null
		}
		val := w.elem(out.Type().Elem(), ft, raw, path.Field(key))
		sep, ok := tag.Lookup("sep")
		matched := ok && val.Kind() == reflect.String
		if matched {
			val = reflect.ValueOf(schema.SplitList(val.String(), sep))
		}
		outKey.SetString(key)
		out = schema.SetMapValue(out, outKey, val)
	}
	structMap := keepWhole(v, out)
	return structMap
}

// mapValues follows the values of map v, set for a map of type declared,
// into its element type, each entry's path naming it by its key's text (see
// schema.KeyCodec). A typed map whose keys' text decodes back to them becomes a
// WholeMap keyed by that text (see TextKeyedMap), as a map[string]any from
// a file is keyed, so a higher source can set one entry, or one key within
// an entry. A source's map[string]any is keyed by the same text: each key
// the built-in decoding reads is rewritten to its key's text, so every
// source names an entry one way and precedence holds across spellings;
// one the decoding cannot read stays as written, for a decode hook to read
// or the decoder to refuse.
func (w *KeyWalk) mapValues(declared reflect.Type, v reflect.Value, path keypath.Path) any {
	if v.IsNil() {
		mapValues := v.Interface()
		return mapValues
	}
	elem := declared.Elem()
	t := v.Type()
	source := t == mapStringAnyType || t == reflect.TypeFor[WholeMap]()
	if !source {
		m, ok := TextKeyedMap(v, func(k string, e reflect.Value) any {
			entry := w.elem(t.Elem(), elem, e, path.Key(k)).Interface()
			return entry
		})
		if ok {
			return m
		}
	}
	codec := schema.KeyCodecOf(declared.Key())
	if !source || codec == nil || codec.Plain {
		// Typed keys, or source text that is already the key's.
		out := reflect.MakeMapWithSize(t, v.Len())
		for it := v.MapRange(); it.Next(); {
			k := it.Key()
			out = schema.SetMapValue(out, k, w.elem(t.Elem(), elem, it.Value(), path.Key(schema.EntryName(k))))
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
		text, err := codec.Canonical(name)
		if err == nil {
			name = text
		}
		prev, dup := written[name]
		if dup {
			w.spelledTwice(path.Key(name), prev, k.String())
			continue
		}
		written[name] = k.String()
		out = schema.SetMapValue(out, reflect.ValueOf(name).Convert(t.Key()), w.elem(t.Elem(), elem, v.MapIndex(k), path.Key(name)))
	}
	mapValues := keepWhole(v, out)
	return mapValues
}

// spelledTwice records that a source set the key at under two spellings.
func (w *KeyWalk) spelledTwice(at keypath.Path, first, second string) {
	safe := schema.DiagnosticPath(w.Schema, at)
	if len(safe) < len(at) {
		w.Twice = append(w.Twice, safe.String()+" (sensitive contents)")
		return
	}
	w.Twice = append(w.Twice, fmt.Sprintf("%s (as %q and %q)", at, first, second))
}

// elements follows each element of list v into type elem. A nil slice stays
// nil.
func (w *KeyWalk) elements(elem reflect.Type, v reflect.Value, path keypath.Path) any {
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
		val := w.elem(v.Type().Elem(), elem, v.Index(i), path.Index(i))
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
func (w *KeyWalk) elem(held, t reflect.Type, v reflect.Value, path keypath.Path) reflect.Value {
	kind := v.Kind()
	if kind == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		elem := reflect.Zero(held)
		return elem
	}
	r := reflect.ValueOf(w.Value(t, v.Interface(), path))
	if !r.IsValid() {
		elem := reflect.Zero(held)
		return elem
	}
	return r
}

// jsonProblem names a key whose string is not JSON, by the line the parser
// stopped on; the parser's message, which can quote the text, is left out.
func (w *KeyWalk) jsonProblem(at keypath.Path, s string, err error) string {
	shown := schema.DiagnosticPath(w.Schema, at).OrRoot()
	line := ParserLine(err, []byte(s))
	if line > 0 {
		jsonProblem := fmt.Sprintf("%s (line %d)", shown, line)
		return jsonProblem
	}
	return shown
}

// TextKeyedMap is typed map v in its merge shape when its keys' text
// decodes back to them (schema.KeysAsText): a WholeMap keyed by that text, holding
// entry(key text, value) for each entry. ok is false for any other key
// type, a named one included; a source carries such a map with its own
// keys, and it replaces what lies beneath it whole. Its entries are still
// named, and found, by their keys' text (see schema.KeyCodec).
func TextKeyedMap(v reflect.Value, entry func(key string, value reflect.Value) any) (m WholeMap, ok bool) {
	key := v.Type().Key()
	if !schema.KeysAsText(key) {
		return nil, false
	}
	m = make(WholeMap, v.Len())
	for it := v.MapRange(); it.Next(); {
		k := schema.EntryName(it.Key())
		m[k] = entry(k, it.Value())
	}
	return m, true
}

// ParserLine is the line a parser's message names where the message itself
// says where it is — "yaml: line 3: ...", or "line 3: ..." opening one of its
// lines — and the source has that many lines; otherwise 0. A number the
// parser quoted from the source sits elsewhere in the message and is not
// taken for a location.
func ParserLine(err error, source []byte) int {
	m := lineInMessage.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	n, convErr := strconv.Atoi(m[1])
	failed := convErr != nil || n < 1 || n > bytes.Count(source, []byte("\n"))+1
	if failed {
		return 0
	}
	return n
}

var lineInMessage = regexp.MustCompile(`(?m)^\s*(?:[a-z]+: )?line (\d+):`)

// NestDotted nests a map keyed by dotted paths. Keys nest in order, so one
// that is another's prefix comes first: the longer key sets an entry of the
// map[string]any it holds, in place, or replaces any other value.
func NestDotted(flat map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range slices.Sorted(maps.Keys(flat)) {
		m := out
		segs := strings.Split(k, ".")
		for _, seg := range segs[:len(segs)-1] {
			next, ok := m[seg].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[seg] = next
			}
			m = next
		}
		m[segs[len(segs)-1]] = flat[k]
	}
	return out
}
