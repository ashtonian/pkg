package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/gowalker"
)

// Defaulter is a config type that sets defaults in code, for what a default
// tag cannot say: a shared section that each program embedding it sets
// differently, or one type at several paths with different defaults.
//
//	type Brokers struct {
//	    Primary   Broker `koanf:"primary"`
//	    Secondary Broker `koanf:"secondary"`
//	}
//
//	// Only the primary broker has a default host.
//	func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }
//
// A load fills a fresh value with the default tags, then calls SetDefaults
// on every Defaulter in it — the root, its sections and pointer sections,
// and fields of named types — innermost first, so an enclosing struct's
// SetDefaults overrides a section's. What the calls change is the code
// defaults layer: above the tags, below [WithDefaults] and every source. A
// field SetDefaults leaves alone keeps its tag. A map's or list's element
// type that is a Defaulter runs for each entry a source creates, after its
// tags, as element tags apply. A nil pointer section whose type sets defaults
// is allocated for its SetDefaults and kept only if it then holds anything.
//
// An embedded struct's SetDefaults is promoted as Go promotes it: it runs as
// the enclosing struct's, unless the enclosing struct declares its own,
// which calls the embedded one when it should run. Two embedded Defaulters
// whose methods collide promote neither, which fails with [ErrSchema], as
// does SetDefaults with a value receiver, which could change nothing.
//
// SetDefaults is deterministic and does no I/O: it runs at every load and
// reload, and for [Usage], [JSONSchema], [PrintTemplate], [CheckKey] and
// [DecodeKey].
type Defaulter interface {
	SetDefaults()
}

var defaulterType = reflect.TypeFor[Defaulter]()

// tagDefaultsName is what an error or a warning calls a type's default tags.
const tagDefaultsName = "struct-tag defaults"

// typeDefaults is what a config type declares as its defaults, in the two
// layers a load merges them in, the lowest first. Each is a tree as a source's
// merges, nil when the type declares none of its kind.
type typeDefaults struct {
	tags map[string]any // the default tags' values
	code map[string]any // what its Defaulters change over them
	// aliased is the keys a default tag's JSON sets under an alias tag's
	// name.
	aliased []string
}

// defaultsOf is what t, whose schema is schema, declares as its defaults. Its
// Defaulters are handed the tags decoded through hook.
func defaultsOf(t reflect.Type, schema *schemaNode, hook mapstructure.DecodeHookFunc) (typeDefaults, error) {
	var declared typeDefaults
	flat := defaultsFrom(fieldsOf(t))
	if len(flat) > 0 {
		w := keyWalk{schema: schema}
		tags, err := w.source(tagDefaultsName, t, nestDotted(settledMap(flat)))
		if err != nil {
			return typeDefaults{}, err
		}
		declared.tags, declared.aliased = tags, w.aliased
	}
	v := derefType(t)
	if !setsDefaults(v) {
		return declared, nil
	}
	// A copy: a caller's decode hook may change what it is handed.
	tags := map[string]any{}
	mergeTrees(declared.tags, tags)
	code, err := codeDefaults(t, schema, tags, hook)
	if err != nil {
		return typeDefaults{}, err
	}
	if len(code) > 0 {
		declared.code = textKeyed(code)
	}
	return declared, nil
}

// addSchemaDefaults merges the defaults the config type declares, its tags and
// then what its Defaulters change. The Defaulters are handed the tags decoded
// through hook.
func (l *merger) addSchemaDefaults(hook mapstructure.DecodeHookFunc) error {
	declared, err := defaultsOf(l.root, l.schema, hook)
	if err != nil {
		return err
	}
	if declared.tags != nil {
		l.noteAliased(tagDefaultsName, declared.aliased)
		l.merge(tagDefaultsName, declared.tags, constant(Source{Kind: SourceTag}))
	}
	if declared.code != nil {
		l.merge("SetDefaults", declared.code, constant(Source{Kind: SourceCodeDefaults}))
	}
	return nil
}

// codeDefaults is what t's Defaulters change in a value holding tags, t's
// tag defaults: a tree of the values they set, keyed as the fields are, nil
// when t has no Defaulter or they change nothing.
func codeDefaults(t reflect.Type, schema *schemaNode, tags map[string]any, hook mapstructure.DecodeHookFunc) (map[string]any, error) {
	t = derefType(t)
	if !setsDefaults(t) {
		return nil, nil
	}
	err := checkDefaulters(t)
	if err != nil {
		return nil, err
	}
	before := reflect.New(t)
	_, err = decodeInput(hook, schema, tags, before.Interface())
	if err != nil {
		err = fmt.Errorf("decoding the default tags of %s for SetDefaults: %w: %w", gowalker.TypeText(t), ErrValidation, err)
		return nil, err
	}
	after := reflect.New(t)
	after.Elem().Set(deepcopy.Value(before.Elem()))
	run := &defaulterRun{path: map[reflect.Type]bool{}}
	run.run(after.Elem())
	run.release()
	tree, _ := changedDefaults(schema, before.Elem(), after.Elem())
	m, _ := tree.(map[string]any)
	return m, nil
}

// setsDefaults reports whether a value of t sets defaults in code: t is a
// Defaulter, or a struct holding one outside its maps and lists. Element
// types set the defaults of their own entries.
func setsDefaults(t reflect.Type) bool {
	v, ok := setsDefaultsCache.Load(t)
	if ok {
		matched := v.(bool)
		return matched
	}
	sets := setsDefaultsOf(t, map[reflect.Type]bool{})
	setsDefaultsCache.Store(t, sets)
	return sets
}

var setsDefaultsCache sync.Map // reflect.Type → bool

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
		v := derefType(sf.Type)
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

var checkDefaultersCache sync.Map // reflect.Type → error, nil included

func checkDefaultersOf(t reflect.Type, walking map[reflect.Type]bool) error {
	if walking[t] {
		return nil
	}
	walking[t] = true
	defer delete(walking, t)
	embedded := embeddedDefaulters(t)
	switch {
	case t.Kind() != reflect.Interface && t.Implements(defaulterType) && len(embedded) == 0:
		err := fmt.Errorf("%w: %s.SetDefaults has a value receiver, so it cannot change the config; declare it on *%s", ErrSchema, gowalker.TypeText(t), gowalker.TypeText(t))
		return err
	case t.Kind() == reflect.Struct && len(embedded) > 0 && !reflect.PointerTo(t).Implements(defaulterType):
		err := fmt.Errorf("%w: %s embeds %s, whose SetDefaults methods collide, so none runs; declare %s.SetDefaults calling each", ErrSchema, gowalker.TypeText(t), strings.Join(embedded, " and "), gowalker.TypeText(t))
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
		err := checkDefaultersOf(derefType(sf.Type), walking)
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
		et := derefType(sf.Type)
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
		v.Addr().Interface().(Defaulter).SetDefaults()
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
		embedded := sf.Anonymous && derefType(sf.Type).Kind() == reflect.Struct
		kind := f.Kind()
		if kind == reflect.Pointer {
			elem := f.Type().Elem()
			if f.IsNil() {
				if !f.CanSet() || r.path[elem] || !setsDefaults(elem) {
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
func changedDefaults(n *schemaNode, a, b reflect.Value) (any, bool) {
	a, b = derefValue(a), derefValue(b)
	if absent(b) {
		ok := !absent(a)
		return nil, ok
	}
	matched := !absent(a) && reflect.DeepEqual(a.Interface(), b.Interface())
	if matched {
		return nil, false
	}
	switch n.kind {
	case nodeBranch:
		if n.keyless() {
			input := b.Interface()
			return input, true
		}
		if absent(a) {
			a = reflect.New(n.typ).Elem()
		}
		out := map[string]any{}
		for _, f := range n.fields {
			fa, _ := f.value(a)
			fb, _ := f.value(b)
			child, ok := changedDefaults(f.node, fa, fb)
			if ok {
				out[f.key] = child
			}
		}
		return out, true // an empty one still makes the section present
	case nodeMap:
		if b.IsNil() {
			ok := !absent(a) && !a.IsNil()
			return nil, ok
		}
		kt := n.typ.Key()
		kind := kt.Kind()
		if kind != reflect.String && !keysAsText(kt) {
			input := defaultInput(n, b) // carried with its own keys, as a source carries it
			return input, true
		}
		if !absent(a) {
			for it := a.MapRange(); it.Next(); {
				mapIndex := b.MapIndex(it.Key())
				if !mapIndex.IsValid() {
					input := defaultInput(n, b) // an entry removed: the whole map replaces the tags'
					return input, true
				}
			}
		}
		out := map[string]any{}
		for it := b.MapRange(); it.Next(); {
			var was reflect.Value
			if !absent(a) {
				was = a.MapIndex(it.Key())
			}
			k := entryName(it.Key())
			child, ok := changedDefaults(n.elem, was, it.Value())
			if ok || !was.IsValid() {
				out[k] = child
			}
		}
		return out, true
	case nodeList:
		kind := b.Kind()
		if kind == reflect.Slice && b.IsNil() {
			ok := !absent(a) && !a.IsNil()
			return nil, ok
		}
		if n.elem.kind != nodeBranch {
			input := defaultInput(n, b)
			return input, true
		}
		out := make([]any, b.Len())
		for i := range b.Len() {
			out[i], _ = changedDefaults(n.elem, reflect.Value{}, b.Index(i))
		}
		return out, true
	}
	input := defaultInput(n, b)
	return input, true
}

func absent(v reflect.Value) bool {
	ok := !v.IsValid() || (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil()
	return ok
}

// defaultInput is v, a value of node n, as the merge carries it. A list
// becomes a []any; a map with elements of its own, the wholeMap textKeyedMap
// makes of it, as a source's typed map is carried, or a map[K]any when its
// keys' text would not decode back; a section, its fields by key. Anything
// else, a map that decodes itself or a section without keys included, is v
// itself.
func defaultInput(n *schemaNode, v reflect.Value) any {
	v = derefValue(v)
	if absent(v) {
		return nil
	}
	matched := (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.IsNil()
	if matched {
		input := v.Interface() // nothing inside to lose; nil stays nil
		return input
	}
	switch {
	case n.kind == nodeBranch && !n.keyless():
		out := make(map[string]any, len(n.fields))
		for _, f := range n.fields {
			fv, err := f.value(v)
			if err == nil {
				out[f.key] = defaultInput(f.node, fv)
			}
		}
		return out
	case n.kind == nodeList:
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = defaultInput(n.elem, v.Index(i))
		}
		return out
	case v.Kind() == reflect.Map && n.elem != nil:
		m, ok := textKeyedMap(v, func(_ string, e reflect.Value) any {
			entry := defaultInput(n.elem, e)
			return entry
		})
		if ok {
			return m
		}
		out := reflect.MakeMapWithSize(reflect.MapOf(v.Type().Key(), reflect.TypeFor[any]()), v.Len())
		for it := v.MapRange(); it.Next(); {
			e := defaultInput(n.elem, it.Value())
			out.SetMapIndex(it.Key(), reflect.ValueOf(&e).Elem())
		}
		input := out.Interface()
		return input
	}
	input := v.Interface()
	return input
}

type declaredDefaults struct {
	root  *schemaNode
	value reflect.Value
	tree  map[string]any
	// code is the layer t's Defaulters set; nil when they set nothing.
	code map[string]any
}

// readDefaults is t's defaults decoded, without the decode hooks a load may
// add: the tags, what its Defaulters change, and its collections' element
// defaults.
func readDefaults(t reflect.Type) (declaredDefaults, error) {
	t = derefType(t)
	root, err := rootSchema(t)
	if err != nil {
		return declaredDefaults{}, err
	}
	hook := builtinDecodeHook()
	declared, err := defaultsOf(t, root, hook)
	if err != nil {
		return declaredDefaults{}, err
	}
	tree := map[string]any{}
	mergeTrees(declared.tags, tree)
	mergeTrees(declared.code, tree)
	err = newElementDefaults(hook, false).fill(t, tree)
	if err != nil {
		return declaredDefaults{}, err
	}
	v, err := decodeDefaultTree(hook, t, root, tree)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrValidation, err)
	}
	defaults := declaredDefaults{root: root, value: v, tree: tree, code: declared.code}
	return defaults, err
}

func decodeDefaultTree(hook mapstructure.DecodeHookFunc, t reflect.Type, root *schemaNode, tree map[string]any) (reflect.Value, error) {
	out := reflect.New(derefType(t))
	md, err := decodeInput(hook, root, tree, out.Interface())
	if err != nil {
		err = fmt.Errorf("decoding defaults of %s: %w", gowalker.TypeText(t), err)
		return reflect.Value{}, err
	}
	if len(md.Unused) > 0 {
		unknown := &UnknownKeysError{Type: t}
		for _, name := range md.Unused {
			unknown.Keys = append(unknown.Keys, unusedKey(root, tree, name))
		}
		err = fmt.Errorf("defaults of %s: %w: %w", gowalker.TypeText(t), ErrSchema, unknown)
		return reflect.Value{}, err
	}
	defaultTree := out.Elem()
	return defaultTree, nil
}

func (d declaredDefaults) has(path keyPath) bool {
	var value any = d.tree
	for _, s := range path {
		if s.kind != segField && s.kind != segKey {
			return false
		}
		m, ok := value.(map[string]any)
		if !ok {
			v := derefValue(reflect.ValueOf(value))
			matched := v.IsValid() && v.Kind() == reflect.Struct && d.field(d.root, path).IsValid()
			return matched
		}
		value, ok = m[s.name]
		if !ok {
			return false
		}
	}
	return true
}

// fromCode reports whether the Defaulters' layer sets path, or a key above
// it, so that what path holds is theirs rather than its tag's.
func (d declaredDefaults) fromCode(path keyPath) bool {
	var value any = d.code
	if d.code == nil {
		return false
	}
	for _, s := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return true // set whole above path
		}
		if s.kind != segField && s.kind != segKey {
			return false
		}
		value, ok = m[s.name]
		if !ok {
			return false
		}
	}
	return true
}

func (d declaredDefaults) field(root *schemaNode, path keyPath) reflect.Value {
	v := d.value
	for _, s := range path {
		v = derefValue(v)
		if !v.IsValid() || s.kind != segField || root.kind != nodeBranch {
			return reflect.Value{}
		}
		f := root.byKey[s.name]
		if f == nil {
			return reflect.Value{}
		}
		v, _ = f.value(v)
		root = f.node
	}
	return v
}

func defaultText(v reflect.Value) (string, bool, error) {
	w := &valueTree{visiting: map[visit]bool{}}
	n := w.value(v, site{})
	if w.err != nil {
		return "", false, w.err
	}
	if n.hasRedaction() {
		return "", true, nil
	}
	if n.kind == outScalar {
		text := scalarText(n.scalar)
		return text, false, nil
	}
	b, err := json.Marshal(n.plain())
	s := string(b)
	return s, false, err
}
