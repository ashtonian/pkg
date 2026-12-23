package config

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Value is one side of a [Change]: whether a value is there, and its text
// when it may be shown.
type Value struct {
	// Present is false when the key does not exist on this side: an entry
	// not in the map, an element past the list's end, a field beneath a nil
	// struct pointer.
	Present bool `json:"present"`
	// Nil reports a nil pointer, map, slice or interface.
	Nil bool `json:"nil,omitempty"`
	// Type is the value's Go type, with struct tags omitted: the dynamic
	// type for an interface.
	Type string `json:"type,omitempty"`
	// Text is the value's %v text. It is empty for a structural change, and
	// "[REDACTED]" when withheld whole, or text with recognized credentials
	// replaced when Redacted reports partial shape-based redaction.
	Text string `json:"text,omitempty"`
	// Redacted reports a value PrintRedacted would redact.
	Redacted bool `json:"redacted,omitempty"`
}

// Change is one key whose value differs between two configs.
type Change struct {
	// Key is the runtime key (db.host, items[0].port, named["primary"].port).
	// One kind of change holds a pattern: section[*], the keys a sensitive
	// koanf:",remain" field collects, compared whole. It is the remain
	// field's own Field.Path; ParseKey reads it, and it is Within section,
	// but CanonicalKey refuses it as not concrete, since it names no one
	// key. A remain field that is not sensitive has a change per key it
	// collects (plugins.foo), with no pattern.
	Key string `json:"key"`
	// Structural reports a change to a struct, map, list or interface itself
	// rather than to a value inside it: it appeared, disappeared, became nil
	// or non-nil, or an interface's value changed to or from a struct, map or
	// list of another type. Old and New then describe presence and type
	// only; the keys beneath it that changed are changes of their own.
	Structural bool `json:"structural,omitempty"`
	// Field is the declared field Key belongs to, as [FieldFor] reports it.
	// Its Tag is metadata for code, not for output.
	Field Field `json:"-"`
	Old   Value `json:"old"`
	New   Value `json:"new"`
}

// Diff compares two configs of type T, a struct, and returns every key whose
// value differs, in walk order: fields as declared, map entries by their
// keys' sorted text (ports["80"], levels["WARN"]), list elements by index.
// Keys are spelled as CanonicalKey spells them, a key beneath an interface
// as a field wherever it can be one (extra.x). A nil config has no keys. It
// compares decoded values, never their text, and neither input is changed.
//
//   - Lists compare by index: removing the first of three elements changes
//     the first two and removes the third. Map entries compare by key; an
//     added or removed entry is a change of every key beneath it.
//   - A struct, map, list or interface that appears, disappears or turns
//     nil, or a nil collection becoming empty, is a Structural change at its
//     key, followed by the keys beneath it that changed. An interface whose
//     value changes type, or turns nil, is compared whole: one change at its
//     key, Structural when either value is a struct, map or list.
//   - Values decoded whole — scalars, self-decoding structs, maps whose
//     keys have no text — compare with reflect.DeepEqual: no Equal or String
//     method decides, so two time.Time values for one instant in different
//     locations differ, and NaN never equals itself.
//   - A value PrintRedacted would redact is redacted on both sides; a
//     sensitive map, list or interface is compared whole, so the keys it
//     holds, which may themselves be secrets, are never listed.
//   - A pointer, map or slice that leads back to one it lies within, on
//     either side, is compared whole there, so a cycle ends.
//   - A key a koanf:",remain" field collects is a key of its struct
//     (plugins.foo), after the struct's fields and by name, whose Field is
//     the remain field. A sensitive remain field is compared whole, as a
//     sensitive map is: one change at section[*], redacted, there while the
//     field collects a key, so an empty one and a nil one are alike. Its
//     Key is the one that holds a pattern, so [CanonicalKey] refuses it as
//     not concrete; ParseKey reads it.
//
// A T that is not a struct, a struct whose keys cannot be told apart, an
// interface holding such a struct, and a non-nil func, channel or unsafe
// pointer anywhere in either config — inside a value compared whole
// included — are ErrSchema errors.
func Diff[T any](old, next *T) ([]Change, error) {
	root, err := schema.Root(reflect.TypeFor[T]())
	if err != nil {
		return nil, err
	}
	var changes []Change
	err = compare(root, rootValue(old), rootValue(next), func(d *delta) {
		changes = append(changes, d.change(root))
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}

// rootValue is the struct a config points at, or the invalid value for nil:
// a missing config has no keys.
func rootValue[T any](cfg *T) reflect.Value {
	if cfg == nil {
		return reflect.Value{}
	}
	elem := reflect.ValueOf(cfg).Elem()
	return elem
}

func compareOrd(a, b []schema.OrdSeg) int {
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

// compare walks a and b, two values of root's type, side by side and calls
// emit for every key whose value differs, in walk order. Nothing is
// allocated for a key that compares equal beyond what reflection needs to
// read a map. The delta emit receives is the walk's own: valid only during
// the call.
func compare(root *schema.Node, a, b reflect.Value, emit func(*delta)) error {
	w := &comparer{emit: emit}
	w.node(root, schema.Frame{}, a, b)
	return w.err
}

// compareFrom compares a and b, the values at key at of two configs: n is
// the node of the key's declared type and f the frame there. A key whose
// node is unknown — its path cannot be followed on the new side — is
// compared whole and redacted.
func compareFrom(at keyRef, n *schema.Node, f schema.Frame, a, b schema.Side, emit func(*delta)) error {
	w := &comparer{emit: emit, path: slices.Clone(at.path), ord: slices.Clone(at.ord)}
	if n == nil {
		if !w.checked(a) || !w.checked(b) || sameValue(a, b) {
			return w.err
		}
		w.report(deltaValue, a.Present != b.Present || a.IsNil != b.IsNil, true, true, a, b)
		return w.err
	}
	w.resolved(n, f, a, b)
	return w.err
}

// compareEvery walks v, a config of root's schema, and calls emit for every
// key it holds, equal to itself: a delta whose two sides are one value, by
// the rules a comparison follows.
func compareEvery(root *schema.Node, v reflect.Value, emit func(*delta)) error {
	w := &comparer{emit: emit, every: true}
	w.node(root, schema.Frame{}, v, v)
	return w.err
}

// comparer is one side-by-side walk. Its path and walk position are stacks
// the walk pushes and pops; a delta copies nothing until its receiver does.
type comparer struct {
	emit func(*delta)
	// every reports every key, equal or not.
	every bool
	path  keypath.Path
	ord   []schema.OrdSeg
	// above holds, per side, the maps, slices and struct pointers the walk
	// is inside, so one met again is compared whole rather than walked
	// forever.
	above [2][]ancestor
	d     delta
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
	deltaShape                  // a struct, map, list or interface: presence and type
	deltaCycle                  // a container met again within itself on a side
)

// delta is one key whose value differs, as a walk found it. path and ord
// are the walk's buffers; a receiver that keeps them copies them.
type delta struct {
	path       keypath.Path
	ord        []schema.OrdSeg
	mode       deltaMode
	structural bool
	// whole reports a key compared whole: nothing beneath it, on either
	// side, is reported.
	whole     bool
	sensitive bool
	cycle     [2]bool // deltaCycle: which side leads back to itself
	sides     [2]schema.Side
}

// value describes side i (0 old, 1 new) of d.
func (d *delta) value(i int) Value {
	s := d.sides[i]
	switch d.mode {
	case deltaShape:
		v := shape(s)
		return v
	case deltaCycle:
		if d.cycle[i] {
			v := cycleSide(s)
			return v
		}
		v := shape(s)
		return v
	}
	v := describe(s, d.sensitive || uncheckedValue(d.sides[0]) || uncheckedValue(d.sides[1]))
	return v
}

// change is d as a [Change] of a config whose schema is root.
func (d *delta) change(root *schema.Node) Change {
	change := Change{
		Key:        d.path.String(),
		Structural: d.structural,
		Field:      ownerOf(root, d.path),
		Old:        d.value(0),
		New:        d.value(1),
	}
	return change
}

// ownerOf is the declared field that owns key p of a config whose schema is
// root, as [FieldFor] reports it. p is a key a walk found, so it resolves.
func ownerOf(root *schema.Node, p keypath.Path) Field {
	c, _, err := root.WalkTo(schema.Cursor{}, p)
	if err != nil {
		return Field{}
	}
	owner := Field(c.Owner)
	return owner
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
	w.d = delta{
		path:       w.path,
		ord:        w.ord,
		mode:       mode,
		structural: structural,
		whole:      whole,
		sensitive:  sensitive,
		sides:      [2]schema.Side{sa, sb},
	}
	w.emit(&w.d)
}

func (w *comparer) reportCycle(cycle [2]bool, sa, sb schema.Side) {
	w.d = delta{
		path:       w.path,
		ord:        w.ord,
		mode:       deltaCycle,
		structural: sa.Present != sb.Present || sa.IsNil != sb.IsNil,
		whole:      true,
		cycle:      cycle,
		sides:      [2]schema.Side{sa, sb},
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

// whole compares two sensitive maps, lists or interfaces without listing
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
	if !composite(sa) && !composite(sb) {
		w.report(deltaValue, false, true, f.Sensitive(), sa, sb)
		return
	}
	w.report(deltaShape, true, true, false, sa, sb)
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
		w.report(deltaShape, sa.Present != sb.Present || sa.IsNil != sb.IsNil, false, false, sa, sb)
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
	same := !w.every && sameValue(a, b)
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
		w.fail(fmt.Errorf("%w: %s holds a %s, which cannot be compared", ErrSchema, w.path.OrRoot(), gowalker.TypeText(t)))
		return false
	}
	return true
}

// locate finds key p in v, a config of root's schema: the value there, the
// node of its declared type, and the frame that makes it sensitive. A key
// beneath a missing or nil container is absent, its node nil when the path
// cannot be followed.
func locate(root *schema.Node, v reflect.Value, p keypath.Path) (schema.Side, *schema.Node, schema.Frame) {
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

// composite reports a side holding a struct, map or list.
func composite(s schema.Side) bool {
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

// sameValue reports whether two sides hold equal values: by kind for a
// scalar, by reflect.DeepEqual for anything else.
func sameValue(a, b schema.Side) bool {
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

// uncheckedValue reports a side whose text would show what the walk did not
// inspect: see schema.UncheckedHolder.
func uncheckedValue(s schema.Side) bool {
	ok := s.V.IsValid() && !s.IsNil && schema.UncheckedHolder(s.V)
	return ok
}

// shape describes a struct, map, list or interface by presence and type.
func shape(s schema.Side) Value {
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

// describe describes a value, its text withheld when hide.
func describe(s schema.Side, hide bool) Value {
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
