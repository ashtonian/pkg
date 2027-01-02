package defaults

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Setter is what a Defaulter has, as this layer calls it.
type Setter interface {
	SetDefaults()
}

var defaulterType = reflect.TypeFor[Setter]() //nolint:gochecknoglobals // immutable reflect type

// TagsName is what an error or a warning calls a type's default tags.
const TagsName = "struct-tag defaults"

// TypeDefaults is what a config type declares as its defaults, in the two
// layers a load merges them in, the lowest first. Each is a tree as a source's
// merges, nil when the type declares none of its kind.
type TypeDefaults struct {
	Tags map[string]any // the default tags' values
	Code map[string]any // what its Defaulters change over them
	// Aliased is the keys a default tag's JSON sets under an alias tag's
	// name.
	Aliased []input.AliasedKey
}

// Of is what t, whose schema is root, declares as its defaults. Its
// Defaulters are handed the tags decoded through hook.
func Of(t reflect.Type, root *schema.Node, hook mapstructure.DecodeHookFunc) (TypeDefaults, error) {
	var declared TypeDefaults
	flat := schema.DefaultsFrom(schema.FieldsOf(t))
	if len(flat) > 0 {
		w := input.KeyWalk{Schema: root}
		tags, err := w.Source(TagsName, t, input.NestDotted(input.SettledMap(flat)))
		if err != nil {
			return TypeDefaults{}, err
		}
		declared.Tags, declared.Aliased = tags, w.Aliased
	}
	v := schema.DerefType(t)
	if !SetsDefaults(v) {
		return declared, nil
	}
	// A copy: a caller's decode hook may change what it is handed.
	tags := map[string]any{}
	input.Merge(declared.Tags, tags)
	code, err := codeDefaults(t, root, tags, hook)
	if err != nil {
		return TypeDefaults{}, err
	}
	if len(code) > 0 {
		declared.Code = schema.TextKeyed(code)
	}
	return declared, nil
}

// codeDefaults is what t's Defaulters change in a value holding tags, t's
// tag defaults: a tree of the values they set, keyed as the fields are, nil
// when t has no Defaulter or they change nothing.
func codeDefaults(t reflect.Type, root *schema.Node, tags map[string]any, hook mapstructure.DecodeHookFunc) (map[string]any, error) {
	t = schema.DerefType(t)
	if !SetsDefaults(t) {
		return nil, nil
	}
	err := checkDefaulters(t)
	if err != nil {
		return nil, err
	}
	before := reflect.New(t)
	_, err = input.Decode(hook, root, tags, before.Interface())
	if err != nil {
		err = fmt.Errorf("decoding the default tags of %s for SetDefaults: %w: %w", gowalker.TypeText(t), cfgerr.ErrValidation, err)
		return nil, err
	}
	after := reflect.New(t)
	after.Elem().Set(deepcopy.Value(before.Elem()))
	run := &defaulterRun{path: map[reflect.Type]bool{}}
	run.run(after.Elem())
	run.release()
	tree, _ := changedDefaults(root, before.Elem(), after.Elem())
	m, _ := tree.(map[string]any)
	return m, nil
}

// SetsDefaults reports whether a value of t sets defaults in code: t is a
// Defaulter, or a struct holding one outside its maps and lists. Element
// types set the defaults of their own entries.
func SetsDefaults(t reflect.Type) bool {
	v, ok := setsDefaultsCache.Load(t)
	if ok {
		matched := v.(bool)
		return matched
	}
	sets := setsDefaultsOf(t, map[reflect.Type]bool{})
	setsDefaultsCache.Store(t, sets)
	return sets
}

// setsDefaultsCache maps a reflect.Type to a bool.
var setsDefaultsCache sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

func setsDefaultsOf(t reflect.Type, walking map[reflect.Type]bool) bool {
	pointerTo := reflect.PointerTo(t)
	if pointerTo.Implements(defaulterType) {
		return true
	}
	kind := t.Kind()
	if kind != reflect.Struct || walking[t] {
		return false
	}
	walking[t] = true
	defer delete(walking, t)
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() && !sf.Anonymous {
			continue
		}
		v := schema.DerefType(sf.Type)
		if setsDefaultsOf(v, walking) {
			return true
		}
	}
	return false
}

// checkDefaulters fails with ErrSchema for a Defaulter that cannot run: a
// SetDefaults with a value receiver, or embedded Defaulters whose methods
// collide, so neither is promoted.
func checkDefaulters(t reflect.Type) error {
	v, ok := checkDefaultersCache.Load(t)
	if ok {
		err, _ := v.(error)
		return err
	}
	err := checkDefaultersOf(t, map[reflect.Type]bool{})
	checkDefaultersCache.Store(t, err)
	return err
}

// checkDefaultersCache maps a reflect.Type to an error, nil included.
var checkDefaultersCache sync.Map //nolint:gochecknoglobals // process-wide cache of immutable per-type data, bounded by the program's types

func checkDefaultersOf(t reflect.Type, walking map[reflect.Type]bool) error {
	if walking[t] {
		return nil
	}
	walking[t] = true
	defer delete(walking, t)
	embedded := embeddedDefaulters(t)
	switch {
	case t.Kind() != reflect.Interface && t.Implements(defaulterType) && len(embedded) == 0:
		err := fmt.Errorf("%w: %s.SetDefaults has a value receiver, so it cannot change the config; declare it on *%s", cfgerr.ErrSchema, gowalker.TypeText(t), gowalker.TypeText(t))
		return err
	case t.Kind() == reflect.Struct && len(embedded) > 0 && !reflect.PointerTo(t).Implements(defaulterType):
		err := fmt.Errorf("%w: %s embeds %s, whose SetDefaults methods collide, so none runs; declare %s.SetDefaults calling each", cfgerr.ErrSchema, gowalker.TypeText(t), strings.Join(embedded, " and "), gowalker.TypeText(t))
		return err
	}
	kind := t.Kind()
	if kind != reflect.Struct {
		return nil
	}
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() && !sf.Anonymous {
			continue
		}
		err := checkDefaultersOf(schema.DerefType(sf.Type), walking)
		if err != nil {
			return err
		}
	}
	return nil
}

// embeddedDefaulters names the embedded fields of t, a struct, that set
// defaults through a method t would be promoted: Defaulters, or embedded
// structs that promote one of their own.
func embeddedDefaulters(t reflect.Type) []string {
	kind := t.Kind()
	if kind != reflect.Struct {
		return nil
	}
	var names []string
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.Anonymous {
			continue
		}
		et := schema.DerefType(sf.Type)
		matched := et.Kind() == reflect.Interface && et.Implements(defaulterType) ||
			reflect.PointerTo(et).Implements(defaulterType) || len(embeddedDefaulters(et)) > 0
		if matched {
			names = append(names, gowalker.TypeText(et))
		}
	}
	return names
}

// defaulterRun calls the SetDefaults methods of a config value.
type defaulterRun struct {
	path map[reflect.Type]bool // the structs on the current path: a recursive type stops
	// allocated are the nil pointer sections allocated for a SetDefaults,
	// in the order allocated: each is kept only if it holds something once
	// every SetDefaults has run, since an enclosing one may set it.
	allocated []reflect.Value
}

// run calls the SetDefaults of v, an addressable value, after those of
// everything v holds outside maps and lists.
func (r *defaulterRun) run(v reflect.Value) {
	t := v.Type()
	kind := t.Kind()
	if kind == reflect.Struct {
		if r.path[t] {
			return
		}
		r.path[t] = true
		defer delete(r.path, t)
		r.fields(v)
	}
	matched := v.CanAddr() && reflect.PointerTo(t).Implements(defaulterType) && v.Addr().CanInterface()
	if matched {
		v.Addr().Interface().(Setter).SetDefaults()
	}
}

// fields runs the Defaulters v's fields hold. An embedded struct's own
// SetDefaults is promoted to v's, so only what it holds runs here.
func (r *defaulterRun) fields(v reflect.Value) {
	t := v.Type()
	for i := range t.NumField() {
		sf, f := t.Field(i), v.Field(i)
		if !sf.IsExported() && !sf.Anonymous {
			continue
		}
		embedded := sf.Anonymous && schema.DerefType(sf.Type).Kind() == reflect.Struct
		kind := f.Kind()
		if kind == reflect.Pointer {
			elem := f.Type().Elem()
			if f.IsNil() {
				if !f.CanSet() || r.path[elem] || !SetsDefaults(elem) {
					continue
				}
				f.Set(reflect.New(elem))
				r.allocated = append(r.allocated, f)
			}
			f = f.Elem()
		}
		if embedded {
			r.fields(f)
			continue
		}
		r.run(f)
	}
}

// release sets back to nil each allocated section that still holds
// nothing, the innermost first, so one emptied that way can empty the
// section around it.
func (r *defaulterRun) release() {
	for _, p := range slices.Backward(r.allocated) {
		elem := p.Elem()
		if elem.IsZero() {
			p.Set(reflect.Zero(p.Type()))
		}
	}
}

// changedDefaults is what b, the value of node n after SetDefaults, sets
// that a, the value before, did not: the tree to merge above the tags,
// and false when they are equal. A struct is its changed fields, so the tags
// of the rest stay beneath; a map entry or list element of a struct type is
// the fields its SetDefaults left set, so the element's own defaults fill the
// rest; an absent a compares b with nothing.
func changedDefaults(n *schema.Node, a, b reflect.Value) (any, bool) {
	a, b = schema.DerefValue(a), schema.DerefValue(b)
	if absent(b) {
		ok := !absent(a)
		return nil, ok
	}
	matched := !absent(a) && schema.SameWhole(a, b)
	if matched {
		return nil, false
	}
	switch n.Kind {
	case schema.NodeBranch:
		if n.Keyless() {
			in := b.Interface()
			return in, true
		}
		if absent(a) {
			a = reflect.New(n.Type).Elem()
		}
		out := map[string]any{}
		for _, f := range n.Fields {
			fa, _ := f.Value(a)
			fb, _ := f.Value(b)
			child, ok := changedDefaults(f.Node, fa, fb)
			if ok {
				out[f.Key] = child
			}
		}
		return out, true // an empty one still makes the section present
	case schema.NodeMap:
		if b.IsNil() {
			ok := !absent(a) && !a.IsNil()
			return nil, ok
		}
		kt := n.Type.Key()
		kind := kt.Kind()
		if kind != reflect.String && !schema.KeysAsText(kt) {
			in := defaultInput(n, b) // carried with its own keys, as a source carries it
			return in, true
		}
		if !absent(a) {
			for it := a.MapRange(); it.Next(); {
				mapIndex := b.MapIndex(it.Key())
				if !mapIndex.IsValid() {
					in := defaultInput(n, b) // an entry removed: the whole map replaces the tags'
					return in, true
				}
			}
		}
		out := map[string]any{}
		for it := b.MapRange(); it.Next(); {
			var was reflect.Value
			if !absent(a) {
				was = a.MapIndex(it.Key())
			}
			k := schema.EntryName(it.Key())
			child, ok := changedDefaults(n.Elem, was, it.Value())
			if ok || !was.IsValid() {
				out[k] = child
			}
		}
		return out, true
	case schema.NodeList:
		kind := b.Kind()
		if kind == reflect.Slice && b.IsNil() {
			ok := !absent(a) && !a.IsNil()
			return nil, ok
		}
		if n.Elem.Kind != schema.NodeBranch {
			in := defaultInput(n, b)
			return in, true
		}
		out := make([]any, b.Len())
		for i := range b.Len() {
			out[i], _ = changedDefaults(n.Elem, reflect.Value{}, b.Index(i))
		}
		return out, true
	}
	in := defaultInput(n, b)
	return in, true
}

func absent(v reflect.Value) bool {
	ok := !v.IsValid() || (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil()
	return ok
}

// defaultInput is v, a value of node n, as the merge carries it. A list
// becomes a []any; a map with elements of its own, the input.WholeMap input.TextKeyedMap
// makes of it, as a source's typed map is carried, or a map[K]any when its
// keys' text would not decode back; a section, its fields by key; a
// location, its pointer, which time.Local and time.UTC are known by. Anything
// else, a map that decodes itself or a section without keys included, is v
// itself.
func defaultInput(n *schema.Node, v reflect.Value) any {
	v = schema.DerefValue(v)
	if absent(v) {
		return nil
	}
	matched := (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.IsNil()
	if matched {
		in := v.Interface() // nothing inside to lose; nil stays nil
		return in
	}
	switch {
	case n.Kind == schema.NodeBranch && !n.Keyless():
		out := make(map[string]any, len(n.Fields))
		for _, f := range n.Fields {
			fv, err := f.Value(v)
			if err == nil {
				out[f.Key] = defaultInput(f.Node, fv)
			}
		}
		return out
	case n.Kind == schema.NodeList:
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = defaultInput(n.Elem, v.Index(i))
		}
		return out
	case v.Kind() == reflect.Map && n.Elem != nil:
		m, ok := input.TextKeyedMap(v, func(_ string, e reflect.Value) any {
			entry := defaultInput(n.Elem, e)
			return entry
		})
		if ok {
			return m
		}
		out := reflect.MakeMapWithSize(reflect.MapOf(v.Type().Key(), reflect.TypeFor[any]()), v.Len())
		for it := v.MapRange(); it.Next(); {
			e := defaultInput(n.Elem, it.Value())
			out.SetMapIndex(it.Key(), reflect.ValueOf(&e).Elem())
		}
		in := out.Interface()
		return in
	case v.Type() == decode.LocationType && v.CanAddr():
		in := v.Addr().Interface()
		return in
	}
	in := v.Interface()
	return in
}
