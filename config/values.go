package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
)

// ordSeg is one step of a walk position: a field's declaration position, an
// element's index, or an entry's key.
type ordSeg struct {
	n int
	s string
}

// frame is what a walk position inherits from above it: what makes its keys
// sensitive, the rule cursor.sensitive applies — a field or squashed struct
// tagged sensitive, or a credential-like field name or map key above a
// value — and whether an interface holds it, which names its map entries as
// members (keypath.Path.Member).
type frame struct {
	tagged           bool
	covered          bool
	beneathInterface bool
}

func (f frame) sensitive() bool {
	sensitive := f.tagged || f.covered
	return sensitive
}

func (f frame) field(fld *schemaField) frame {
	field := frame{
		tagged:           f.tagged || fld.tagged,
		covered:          f.covered || fld.named && fld.node.kind != nodeBranch,
		beneathInterface: f.beneathInterface,
	}
	return field
}

func (f frame) entry(name string, typ reflect.Type) frame {
	if !f.covered {
		f.covered = isSensitiveName(name) && textCapable(typ)
	}
	return f
}

// side is a value as found: present or absent, and when present, nil or not.
type side struct {
	v       reflect.Value // the dereferenced value; invalid when absent or nil
	present bool
	isNil   bool
}

func (s side) typeName() string {
	if s.v.IsValid() {
		typeName := gowalker.TypeText(s.v.Type())
		return typeName
	}
	return ""
}

// resolve dereferences v, a value of some declared type, through pointers and
// interfaces. The bound stops a pointer that points at itself.
func resolve(v reflect.Value) side {
	if !v.IsValid() {
		return side{}
	}
	for range maxPointerDepth {
		matched := v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface
		if matched {
			break
		}
		if v.IsNil() {
			s := side{present: true, isNil: true}
			return s
		}
		v = v.Elem()
	}
	matched := (v.Kind() == reflect.Map || v.Kind() == reflect.Slice) && v.IsNil()
	if matched {
		s := side{v: v, present: true, isNil: true}
		return s
	}
	s := side{v: v, present: true}
	return s
}

// fieldOf is f's value in a struct side, or invalid when the side has no
// struct or an embedded pointer on the way is nil.
func fieldOf(s side, f *schemaField) reflect.Value {
	if !s.v.IsValid() || s.isNil {
		return reflect.Value{}
	}
	v, err := f.value(s.v)
	if err != nil {
		return reflect.Value{}
	}
	return v
}

// mapRead is a map side's entries sorted by key, each value copied out once
// into one slice, so reading an entry allocates nothing.
type mapRead struct {
	keys []mapKey
	vals reflect.Value // a slice of the map's element type
}

// at is the value of the i-th entry in key order.
func (r mapRead) at(i int) reflect.Value {
	index := r.vals.Index(r.keys[i].i)
	return index
}

type mapKey struct {
	name string
	i    int // the entry's value in vals
}

func readMap(c *keyCodec, s side) mapRead {
	matched := !s.v.IsValid() || s.isNil || s.v.Len() == 0
	if matched {
		return mapRead{}
	}
	n := s.v.Len()
	t := s.v.Type()
	r := mapRead{keys: make([]mapKey, 0, n), vals: reflect.MakeSlice(reflect.SliceOf(t.Elem()), n, n)}
	k := reflect.New(t.Key()).Elem()
	var it reflect.MapIter
	it.Reset(s.v)
	for i := 0; it.Next(); i++ {
		k.SetIterKey(&it)
		r.vals.Index(i).SetIterValue(&it)
		r.keys = append(r.keys, mapKey{name: entryText(c, k), i: i})
	}
	slices.SortFunc(r.keys, func(a, b mapKey) int {
		count := strings.Compare(a.name, b.name)
		return count
	})
	return r
}

// entryOfSide is the value of map side s's entry name, read by its key's
// codec c; invalid when there is none.
func entryOfSide(c *keyCodec, s side, name string) reflect.Value {
	matched := !s.v.IsValid() || s.isNil || s.v.Kind() != reflect.Map
	if matched {
		return reflect.Value{}
	}
	k, err := c.parse(name)
	if err != nil {
		return reflect.Value{}
	}
	ofSide := s.v.MapIndex(k)
	return ofSide
}

// entryText is key k's text by codec c; one whose MarshalText fails is
// named by how it prints, so the change is still reported.
func entryText(c *keyCodec, k reflect.Value) string {
	text, err := c.text(k)
	if err == nil {
		return text
	}
	interfaceText := fmt.Sprint(k.Interface())
	return interfaceText
}

var uncomparableTypes sync.Map //nolint:gochecknoglobals // reflect.Type → bool; process-wide cache, bounded by the program's types

// mayHoldUncomparable reports whether a value of type t can hold a func,
// channel or unsafe pointer: one that is, or holds an interface that could.
func mayHoldUncomparable(t reflect.Type) bool {
	v, ok := uncomparableTypes.Load(t)
	if ok {
		matched := v.(bool)
		return matched
	}
	may := typeMayHoldUncomparable(t, map[reflect.Type]bool{})
	uncomparableTypes.Store(t, may)
	return may
}

func typeMayHoldUncomparable(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if visiting[t] {
		return false // whatever the type holds is judged where it was first met
	}
	visiting[t] = true
	kind := t.Kind()
	switch kind {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Interface:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array:
		ok := typeMayHoldUncomparable(t.Elem(), visiting)
		return ok
	case reflect.Map:
		ok := typeMayHoldUncomparable(t.Key(), visiting) || typeMayHoldUncomparable(t.Elem(), visiting)
		return ok
	case reflect.Struct:
		for i := range t.NumField() {
			field := t.Field(i)
			if typeMayHoldUncomparable(field.Type, visiting) {
				return true
			}
		}
	}
	return false
}

// derefValue follows pointers and interfaces to the value they hold, stopping
// at a nil one.
func derefValue(v reflect.Value) reflect.Value {
	v, _ = derefNoting(v)
	return v
}

// derefNoting is derefValue, also reporting whether it passed through an
// interface.
func derefNoting(v reflect.Value) (out reflect.Value, throughInterface bool) {
	for range maxPointerDepth {
		matched := (v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface) || v.IsNil()
		if matched {
			break
		}
		throughInterface = throughInterface || v.Kind() == reflect.Interface
		v = v.Elem()
	}
	return v, throughInterface
}
