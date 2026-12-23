package schema

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
)

// OrdSeg is one step of a walk position: a field's declaration position, an
// element's index, or an entry's key.
type OrdSeg struct {
	N int
	S string
}

// Frame is what a walk position inherits from above it: what makes its keys
// sensitive, the rule Cursor.Sensitive applies — a field or squashed struct
// tagged sensitive, or a credential-like field name or map key above a
// value — and whether an interface holds it, which names its map entries as
// members (keypath.Path.Member).
type Frame struct {
	tagged           bool
	covered          bool
	BeneathInterface bool
}

func (f Frame) Sensitive() bool {
	sensitive := f.tagged || f.covered
	return sensitive
}

func (f Frame) field(fld *NodeField) Frame {
	field := Frame{
		tagged:           f.tagged || fld.tagged,
		covered:          f.covered || fld.named && fld.Node.Kind != NodeBranch,
		BeneathInterface: f.BeneathInterface,
	}
	return field
}

func (f Frame) Entry(name string, typ reflect.Type) Frame {
	if !f.covered {
		f.covered = IsSensitiveName(name) && TextCapable(typ)
	}
	return f
}

// Side is a value as found: present or absent, and when present, nil or not.
type Side struct {
	V       reflect.Value // the dereferenced value; invalid when absent or nil
	Present bool
	IsNil   bool
}

func (s Side) TypeName() string {
	if s.V.IsValid() {
		typeName := gowalker.TypeText(s.V.Type())
		return typeName
	}
	return ""
}

// Resolve dereferences v, a value of some declared type, through pointers and
// interfaces. The bound stops a pointer that points at itself.
func Resolve(v reflect.Value) Side {
	if !v.IsValid() {
		return Side{}
	}
	for range maxPointerDepth {
		matched := v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface
		if matched {
			break
		}
		if v.IsNil() {
			s := Side{Present: true, IsNil: true}
			return s
		}
		v = v.Elem()
	}
	matched := (v.Kind() == reflect.Map || v.Kind() == reflect.Slice) && v.IsNil()
	if matched {
		s := Side{V: v, Present: true, IsNil: true}
		return s
	}
	s := Side{V: v, Present: true}
	return s
}

// fieldOf is f's value in a struct side, or invalid when the side has no
// struct or an embedded pointer on the way is nil.
func fieldOf(s Side, f *NodeField) reflect.Value {
	if !s.V.IsValid() || s.IsNil {
		return reflect.Value{}
	}
	v, err := f.Value(s.V)
	if err != nil {
		return reflect.Value{}
	}
	return v
}

// MapRead is a map side's entries sorted by key, each value copied out once
// into one slice, so reading an entry allocates nothing.
type MapRead struct {
	Keys []MapKey
	vals reflect.Value // a slice of the map's element type
}

// at is the value of the i-th entry in key order.
func (r MapRead) at(i int) reflect.Value {
	index := r.vals.Index(r.Keys[i].i)
	return index
}

type MapKey struct {
	Name string
	i    int // the entry's value in vals
}

func ReadMap(c *KeyCodec, s Side) MapRead {
	matched := !s.V.IsValid() || s.IsNil || s.V.Len() == 0
	if matched {
		return MapRead{}
	}
	n := s.V.Len()
	t := s.V.Type()
	r := MapRead{Keys: make([]MapKey, 0, n), vals: reflect.MakeSlice(reflect.SliceOf(t.Elem()), n, n)}
	k := reflect.New(t.Key()).Elem()
	var it reflect.MapIter
	it.Reset(s.V)
	for i := 0; it.Next(); i++ {
		k.SetIterKey(&it)
		r.vals.Index(i).SetIterValue(&it)
		r.Keys = append(r.Keys, MapKey{Name: entryText(c, k), i: i})
	}
	slices.SortFunc(r.Keys, func(a, b MapKey) int {
		count := strings.Compare(a.Name, b.Name)
		return count
	})
	return r
}

// EntryOfSide is the value of map side s's entry name, read by its key's
// codec c; invalid when there is none.
func EntryOfSide(c *KeyCodec, s Side, name string) reflect.Value {
	matched := !s.V.IsValid() || s.IsNil || s.V.Kind() != reflect.Map
	if matched {
		return reflect.Value{}
	}
	k, err := c.Parse(name)
	if err != nil {
		return reflect.Value{}
	}
	ofSide := s.V.MapIndex(k)
	return ofSide
}

// entryText is key k's text by codec c; one whose MarshalText fails is
// named by how it prints, so the change is still reported.
func entryText(c *KeyCodec, k reflect.Value) string {
	text, err := c.text(k)
	if err == nil {
		return text
	}
	interfaceText := fmt.Sprint(k.Interface())
	return interfaceText
}

var uncomparableTypes sync.Map //nolint:gochecknoglobals // reflect.Type → bool; process-wide cache, bounded by the program's types

// MayHoldUncomparable reports whether a value of type t can hold a func,
// channel or unsafe pointer: one that is, or holds an interface that could.
func MayHoldUncomparable(t reflect.Type) bool {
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

// DerefValue follows pointers and interfaces to the value they hold, stopping
// at a nil one.
func DerefValue(v reflect.Value) reflect.Value {
	v, _ = DerefNoting(v)
	return v
}

// DerefNoting is DerefValue, also reporting whether it passed through an
// interface.
func DerefNoting(v reflect.Value) (out reflect.Value, throughInterface bool) {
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
