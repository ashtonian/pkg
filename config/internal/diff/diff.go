package diff

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Value is config.Value, which documents its fields, as this layer builds
// it: the root converts one into the other.
type Value struct {
	Present  bool
	Nil      bool
	Type     string
	Text     string
	Redacted bool
}

// Change is config.Change, which documents its fields, as this layer
// builds it.
type Change struct {
	Key        string
	Structural bool
	Field      schema.Field
	Old        Value
	New        Value
}

// Configs is every key whose value differs between two configs of type T,
// in walk order, each as the caller declares a change (see config.Diff).
func Configs[T, C any](old, next *T, as func(Change) C) ([]C, error) {
	root, err := schema.Root(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	var changes []C
	err = Compare(root, RootValue(old), RootValue(next), func(d *Delta) {
		changes = append(changes, as(d.Change(root)))
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// RootValue is the struct a config points at, or the invalid value for nil:
// a missing config has no keys.
func RootValue[T any](cfg *T) reflect.Value {
	if cfg == nil {
		return reflect.Value{}
	}
	elem := reflect.ValueOf(cfg).Elem()
	return elem
}

func CompareOrd(a, b []schema.OrdSeg) int {
	for i := range min(len(a), len(b)) {
		c := cmp.Compare(a[i].N, b[i].N)
		if c != 0 {
			return c
		}
		c = strings.Compare(a[i].S, b[i].S)
		if c != 0 {
			return c
		}
	}
	ord := cmp.Compare(len(a), len(b))
	return ord
}

// Compare walks a and b, two values of root's type, side by side and calls
// emit for every key whose value differs, in walk order. Nothing is
// allocated for a key that compares equal beyond what reflection needs to
// read a map. The delta emit receives is the walk's own: valid only during
// the call.
func Compare(root *schema.Node, a, b reflect.Value, emit func(*Delta)) error {
	w := &comparer{emit: emit}
	w.node(root, schema.Frame{}, a, b)
	return w.err
}

// CompareFrom compares a and b, the values at key at of two configs: n is
// the node of the key's declared type and f the frame there. A key whose
// node is unknown — its path cannot be followed on the new side — is
// compared whole and redacted.
func CompareFrom(at KeyRef, n *schema.Node, f schema.Frame, a, b schema.Side, emit func(*Delta)) error {
	w := &comparer{emit: emit, path: slices.Clone(at.Path), ord: slices.Clone(at.Ord)}
	if n == nil {
		if !w.checked(a) || !w.checked(b) || SameValue(a, b) {
			return w.err
		}
		w.report(deltaValue, a.Present != b.Present || a.IsNil != b.IsNil, true, true, a, b)
		return w.err
	}
	w.resolved(n, f, a, b)
	return w.err
}

// CompareEvery walks v, a config of root's schema, and calls emit for every
// key it holds, equal to itself: a delta whose two sides are one value, by
// the rules a comparison follows.
func CompareEvery(root *schema.Node, v reflect.Value, emit func(*Delta)) error {
	w := &comparer{emit: emit, every: true}
	w.node(root, schema.Frame{}, v, v)
	return w.err
}

// comparer is one side-by-side walk. Its path and walk position are stacks
// the walk pushes and pops; a delta copies nothing until its receiver does.
type comparer struct {
	emit func(*Delta)
	// every reports every key, equal or not.
	every bool
	path  keypath.Path
	ord   []schema.OrdSeg
	// above holds, per side, the maps, slices and struct pointers the walk
	// is inside, so one met again is compared whole rather than walked
	// forever.
	above [2][]ancestor
	d     Delta
	err   error
}

// ancestor identifies a container by address, type and, for a slice,
// length: a struct and its first field share an address, and two slices
// over one array are different values.
type ancestor struct {
	addr uintptr
	len  int
	typ  reflect.Type
}

func ancestorOf(s schema.Side) (ancestor, bool) {
	if !s.V.IsValid() || s.IsNil {
		return ancestor{}, false
	}
	switch {
	case s.V.Kind() == reflect.Map:
		a := ancestor{addr: s.V.Pointer(), typ: s.V.Type()}
		return a, true
	case s.V.Kind() == reflect.Slice:
		a := ancestor{addr: s.V.Pointer(), len: s.V.Len(), typ: s.V.Type()}
		return a, true
	case s.V.CanAddr():
		a := ancestor{addr: s.V.Addr().Pointer(), typ: s.V.Type()}
		return a, true
	}
	return ancestor{}, false
}

// deltaMode is how a delta's two sides are described.
type deltaMode uint8

const (
	deltaValue deltaMode = iota // a value compared by content: its text
	DeltaShape                  // a struct, map, list or interface: presence and type
	deltaCycle                  // a container met again within itself on a side
)

// Delta is one key whose value differs, as a walk found it. path and ord
// are the walk's buffers; a receiver that keeps them copies them.
type Delta struct {
	Path       keypath.Path
	Ord        []schema.OrdSeg
	Mode       deltaMode
	structural bool
	// Whole reports a key compared whole: nothing beneath it, on either
	// side, is reported.
	Whole     bool
	sensitive bool
	cycle     [2]bool // deltaCycle: which side leads back to itself
	Sides     [2]schema.Side
}

// Value describes side i (0 old, 1 new) of d.
func (d *Delta) Value(i int) Value {
	s := d.Sides[i]
	switch d.Mode {
	case DeltaShape:
		v := Shape(s)
		return v
	case deltaCycle:
		if d.cycle[i] {
			v := cycleSide(s)
			return v
		}
		v := Shape(s)
		return v
	}
	v := Describe(s, d.sensitive || UncheckedValue(d.Sides[0]) || UncheckedValue(d.Sides[1]))
	return v
}

// Change is d as a change of a config whose schema is root.
func (d *Delta) Change(root *schema.Node) Change {
	change := Change{
		Key:        d.Path.String(),
		Structural: d.structural,
		Field:      OwnerOf(root, d.Path),
		Old:        d.Value(0),
		New:        d.Value(1),
	}
	return change
}

// OwnerOf is the declared field that owns key p of a config whose schema is
// root, as config.FieldFor reports it. p is a key a walk found, so it resolves.
func OwnerOf(root *schema.Node, p keypath.Path) schema.Field {
	c, _, err := root.WalkTo(schema.Cursor{}, p)
	if err != nil {
		return schema.Field{}
	}
	return c.Owner
}

func (w *comparer) push(s keypath.Segment, o schema.OrdSeg) {
	w.path = append(w.path, s)
	w.ord = append(w.ord, o)
}

func (w *comparer) pop() {
	w.path = w.path[:len(w.path)-1]
	w.ord = w.ord[:len(w.ord)-1]
}

func (w *comparer) report(mode deltaMode, structural, whole, sensitive bool, sa, sb schema.Side) {
	w.d = Delta{
		Path:       w.path,
		Ord:        w.ord,
		Mode:       mode,
		structural: structural,
		Whole:      whole,
		sensitive:  sensitive,
		Sides:      [2]schema.Side{sa, sb},
	}
	w.emit(&w.d)
}

func (w *comparer) reportCycle(cycle [2]bool, sa, sb schema.Side) {
	w.d = Delta{
		Path:       w.path,
		Ord:        w.ord,
		Mode:       deltaCycle,
		structural: sa.Present != sb.Present || sa.IsNil != sb.IsNil,
		Whole:      true,
		cycle:      cycle,
		Sides:      [2]schema.Side{sa, sb},
	}
	w.emit(&w.d)
}

func (w *comparer) fail(err error) {
	if w.err == nil {
		w.err = err
	}
}

// node compares a and b, two values of n's declared type, at the walk's
// position, which f makes sensitive or not.
func (w *comparer) node(n *schema.Node, f schema.Frame, a, b reflect.Value) {
	w.resolved(n, f, schema.Resolve(a), schema.Resolve(b))
}

func (w *comparer) resolved(n *schema.Node, f schema.Frame, sa, sb schema.Side) {
	if w.err != nil || !sa.Present && !sb.Present {
		return
	}
	switch {
	case n.Kind == schema.NodeLeaf:
		w.leaf(n, f, sa, sb)
	case f.Sensitive() && n.Kind != schema.NodeBranch:
		// A map, list or interface whose keys may be secrets: compared
		// whole, never listed.
		w.whole(sa, sb)
	case n.Kind == schema.NodeDynamic:
		w.dynamic(f, sa, sb)
	default:
		w.container(n, f, sa, sb)
	}
}

// leaf compares two values of n's type, decoded whole.
func (w *comparer) leaf(n *schema.Node, f schema.Frame, sa, sb schema.Side) {
	if n.OpaqueUnsafe && (!w.checked(sa) || !w.checked(sb)) || w.same(sa, sb) {
		return
	}
	w.report(deltaValue, false, false, f.Sensitive(), sa, sb)
}

// Whole compares two sensitive maps, lists or interfaces without listing
// what they hold.
func (w *comparer) whole(sa, sb schema.Side) {
	if !w.checked(sa) || !w.checked(sb) || w.same(sa, sb) {
		return
	}
	w.report(deltaValue, sa.Present != sb.Present || sa.IsNil != sb.IsNil, true, true, sa, sb)
}

// dynamic compares the values two interfaces hold: values of one type key
// by key, anything else whole.
func (w *comparer) dynamic(f schema.Frame, sa, sb schema.Side) {
	var nodes [2]*schema.Node
	for i, s := range [2]schema.Side{sa, sb} {
		if s.V.IsValid() {
			n, err := schema.Of(s.V.Type())
			if err != nil {
				w.fail(err)
				return
			}
			nodes[i] = n
		}
	}
	if nodes[0] != nil && nodes[0] == nodes[1] {
		f.BeneathInterface = true
		w.resolved(nodes[0], f, sa, sb)
		return
	}
	// One side missing or nil, or the two of different types.
	if !w.checked(sa) || !w.checked(sb) || w.same(sa, sb) {
		return
	}
	if !Composite(sa) && !Composite(sb) {
		w.report(deltaValue, false, true, f.Sensitive(), sa, sb)
		return
	}
	w.report(DeltaShape, true, true, false, sa, sb)
}

// container compares two structs, maps or lists of n's type: their shape
// at their key, then the keys beneath them.
func (w *comparer) container(n *schema.Node, f schema.Frame, sa, sb schema.Side) {
	ka, okA := ancestorOf(sa)
	kb, okB := ancestorOf(sb)
	cycle := [2]bool{okA && slices.Contains(w.above[0], ka), okB && slices.Contains(w.above[1], kb)}
	if cycle[0] || cycle[1] {
		if !w.checked(sa) || !w.checked(sb) || w.same(sa, sb) {
			return
		}
		w.reportCycle(cycle, sa, sb)
		return
	}
	if len(w.path) > 0 && (w.every || sa.Present != sb.Present || sa.IsNil != sb.IsNil) {
		w.report(DeltaShape, sa.Present != sb.Present || sa.IsNil != sb.IsNil, false, false, sa, sb)
	}
	if okA {
		w.above[0] = append(w.above[0], ka)
		defer func() { w.above[0] = w.above[0][:len(w.above[0])-1] }()
	}
	if okB {
		w.above[1] = append(w.above[1], kb)
		defer func() { w.above[1] = w.above[1][:len(w.above[1])-1] }()
	}
	switch n.Kind {
	case schema.NodeBranch:
		for m, vals := range n.Members(sa, sb, n.RemainWhole(f.Sensitive())) {
			mn, err := m.Node(schema.Of)
			if err != nil {
				w.fail(err)
				return
			}
			w.push(m.Seg, m.Ord)
			w.node(mn, m.Frame(f), vals[0], vals[1])
			w.pop()
		}
	case schema.NodeMap:
		for name, vals := range schema.JoinEntries(schema.ReadMap(n.Keys, sa), schema.ReadMap(n.Keys, sb)) {
			w.push(keypath.EntrySegment(name, f.BeneathInterface), schema.OrdSeg{S: name})
			w.node(n.Elem, f.Entry(name, n.Type.Elem()), vals[0], vals[1])
			w.pop()
		}
	case schema.NodeList:
		for i := range max(listLen(sa), listLen(sb)) {
			w.push(keypath.Segment{Kind: keypath.SegIndex, Index: i}, schema.OrdSeg{N: i})
			w.node(n.Elem, f, elementOf(sa, i), elementOf(sb, i))
			w.pop()
		}
	}
}

// same reports two sides the walk need not report: equal ones, unless it
// reports every key.
func (w *comparer) same(a, b schema.Side) bool {
	same := !w.every && SameValue(a, b)
	return same
}

// checked reports whether s can be compared by content, recording the
// error when it cannot.
func (w *comparer) checked(s schema.Side) bool {
	if !s.V.IsValid() || s.IsNil {
		return true
	}
	t := uncomparableIn(s.V)
	if t != nil {
		w.fail(fmt.Errorf("%w: %s holds a %s, which cannot be compared", cfgerr.ErrSchema, w.path.OrRoot(), gowalker.TypeText(t)))
		return false
	}
	return true
}

// Locate finds key p in v, a config of root's schema: the value there, the
// node of its declared type, and the frame that makes it sensitive. A key
// beneath a missing or nil container is absent, its node nil when the path
// cannot be followed.
func Locate(root *schema.Node, v reflect.Value, p keypath.Path) (schema.Side, *schema.Node, schema.Frame) {
	n, f, s := root, schema.Frame{}, schema.Resolve(v)
	for _, seg := range p {
		if n.Kind == schema.NodeDynamic {
			if !s.V.IsValid() {
				return schema.Side{}, nil, f
			}
			dn, err := schema.Of(s.V.Type())
			if err != nil {
				return schema.Side{}, nil, f
			}
			n, f.BeneathInterface = dn, true
		}
		switch n.Kind {
		case schema.NodeBranch:
			m, ok := n.MemberAt(seg)
			if !ok {
				return schema.Side{}, nil, f
			}
			mn, err := m.Node(schema.Of)
			if err != nil {
				return schema.Side{}, nil, f
			}
			s, n, f = schema.Resolve(m.In(s)), mn, m.Frame(f)
		case schema.NodeMap:
			s, n, f = schema.Resolve(schema.EntryOfSide(n.Keys, s, seg.Name)), n.Elem, f.Entry(seg.Name, n.Type.Elem())
		case schema.NodeList:
			s, n = schema.Resolve(elementOf(s, seg.Index)), n.Elem
		default:
			return schema.Side{}, nil, f
		}
	}
	return s, n, f
}

func listLen(s schema.Side) int {
	if !s.V.IsValid() || s.IsNil {
		return 0
	}
	v := s.V.Len()
	return v
}

func elementOf(s schema.Side, i int) reflect.Value {
	n := listLen(s)
	if i >= n {
		return reflect.Value{}
	}
	index := s.V.Index(i)
	return index
}

// Composite reports a side holding a struct, map or list.
func Composite(s schema.Side) bool {
	if !s.V.IsValid() {
		return false
	}
	kind := s.V.Kind()
	switch kind {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
		return true
	}
	return false
}

// SameValue reports whether two sides hold equal values: by kind for a
// scalar, by reflect.DeepEqual for anything else.
func SameValue(a, b schema.Side) bool {
	if a.Present != b.Present || a.IsNil != b.IsNil {
		return false
	}
	if !a.V.IsValid() || !b.V.IsValid() {
		ok := a.V.IsValid() == b.V.IsValid()
		return ok
	}
	v := a.V.Type()
	vType := b.V.Type()
	if v != vType {
		return false
	}
	kind := a.V.Kind()
	switch kind {
	case reflect.Bool:
		ok := a.V.Bool() == b.V.Bool()
		return ok
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		ok := a.V.Int() == b.V.Int()
		return ok
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		ok := a.V.Uint() == b.V.Uint()
		return ok
	case reflect.Float32, reflect.Float64:
		ok := a.V.Float() == b.V.Float()
		return ok
	case reflect.Complex64, reflect.Complex128:
		ok := a.V.Complex() == b.V.Complex()
		return ok
	case reflect.String:
		ok := a.V.String() == b.V.String()
		return ok
	}
	deepEqual := reflect.DeepEqual(a.V.Interface(), b.V.Interface())
	return deepEqual
}

// uncomparableIn returns the type of a non-nil func, channel or unsafe
// pointer anywhere in v — reflect.DeepEqual compares those by identity,
// which a config cannot mean — or nil when there is none.
func uncomparableIn(v reflect.Value) reflect.Type {
	vType := v.Type()
	if !schema.MayHoldUncomparable(vType) {
		return nil
	}
	value := (&uncomparableSearch{}).value(v)
	return value
}

// uncomparableSearch looks through one value, each map, slice and pointer
// once, so a cycle ends.
type uncomparableSearch struct {
	seen map[ancestor]bool
}

func (s *uncomparableSearch) value(v reflect.Value) reflect.Type {
	vType := v.Type()
	if !schema.MayHoldUncomparable(vType) {
		return nil
	}
	kind := v.Kind()
	switch kind {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		if v.IsNil() {
			return nil
		}
		vType = v.Type()
		return vType
	case reflect.Interface:
		if v.IsNil() {
			return nil
		}
		value := s.value(v.Elem())
		return value
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() || s.visited(v) {
			return nil
		}
		kind = v.Kind()
		switch kind {
		case reflect.Pointer:
			value := s.value(v.Elem())
			return value
		case reflect.Map:
			for it := v.MapRange(); it.Next(); {
				t := cmp.Or(s.value(it.Key()), s.value(it.Value()))
				if t != nil {
					return t
				}
			}
			return nil
		}
		fallthrough
	case reflect.Array:
		for i := range v.Len() {
			t := s.value(v.Index(i))
			if t != nil {
				return t
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			t := s.value(v.Field(i))
			if t != nil {
				return t
			}
		}
	}
	return nil
}

func (s *uncomparableSearch) visited(v reflect.Value) bool {
	key := ancestor{addr: v.Pointer(), typ: v.Type()}
	kind := v.Kind()
	if kind == reflect.Slice {
		key.len = v.Len()
	}
	if s.seen == nil {
		s.seen = map[ancestor]bool{}
	}
	if s.seen[key] {
		return true
	}
	s.seen[key] = true
	return false
}

// UncheckedValue reports a side whose text would show what the walk did not
// inspect: see schema.UncheckedHolder.
func UncheckedValue(s schema.Side) bool {
	ok := s.V.IsValid() && !s.IsNil && schema.UncheckedHolder(s.V)
	return ok
}

// Shape describes a struct, map, list or interface by presence and type.
func Shape(s schema.Side) Value {
	v := Value{Present: s.Present, Nil: s.IsNil, Type: s.TypeName()}
	if s.Present && !s.IsNil && s.V.IsValid() {
		kind := s.V.Kind()
		switch kind {
		case reflect.Map:
			vLen := s.V.Len()
			if vLen == 0 {
				v.Text = "{}"
			}
		case reflect.Slice, reflect.Array:
			vLen := s.V.Len()
			if vLen == 0 {
				v.Text = "[]"
			}
		}
	}
	return v
}

// cycleSide describes a container compared whole because it leads back to
// one it lies within.
func cycleSide(s schema.Side) Value {
	if !s.Present {
		return Value{}
	}
	v := Value{Present: true, Nil: s.IsNil, Type: s.TypeName(), Text: redact.CyclePlaceholder}
	return v
}

// Describe describes a value, its text withheld when hide.
func Describe(s schema.Side, hide bool) Value {
	v := Value{Present: s.Present, Nil: s.IsNil, Type: s.TypeName()}
	switch {
	case !s.Present, s.IsNil && !s.V.IsValid():
	case hide:
		v.Text, v.Redacted = redact.Placeholder, true
	case s.IsNil:
	default:
		masked, changed := redact.ByteText(s.V)
		if changed {
			v.Text, v.Redacted = masked, true
			break
		}
		v.Text = fmt.Sprintf("%v", s.V.Interface())
		masked = redact.Text(v.Text)
		v.Text, v.Redacted = masked, masked != v.Text
	}
	return v
}
