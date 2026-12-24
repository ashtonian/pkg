package schema

import (
	"iter"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/config/internal/keypath"
)

// A branch's keys are its members: its declared fields, then the keys its
// config:",remain" field collects, each directly beneath the branch
// (plugins.foo) and owned by the remain field. Every walk steps beneath a
// branch through its members, so each sees the same keys, owned and made
// sensitive the same way. A sensitive remain field is one member,
// section[*], compared and shown whole: the keys it collects may
// themselves be secrets, as a sensitive map's may.

// MemberKind is how a branch holds a member.
type MemberKind uint8

const (
	MemberField     MemberKind = iota // a declared field
	MemberCollected                   // one key the remain field collects
	MemberRemain                      // every key the remain field collects, as one value, named [*]
)

// Member is one key directly beneath a branch.
type Member struct {
	Kind   MemberKind
	Seg    keypath.Segment
	Ord    OrdSeg     // its walk position; set by members alone
	field  *NodeField // MemberField
	branch *Node      // the branch whose remain field holds it: MemberCollected, MemberRemain
}

// MemberAt is the member of n, a branch, that s names in a key Diff
// reports: a field by its key, a key the remain field collects, or [*],
// which a key holds only for a remain field compared whole.
func (n *Node) MemberAt(s keypath.Segment) (Member, bool) {
	if s.Kind == keypath.SegField {
		f := n.ByKey[s.Name]
		if f != nil {
			field := Member{Kind: MemberField, Seg: s, field: f}
			return field, true
		}
	}
	switch {
	case n.Collects(s):
		collected := Member{Kind: MemberCollected, Seg: keypath.MemberSegment(s.Name), branch: n}
		return collected, true
	case s.Kind == keypath.SegAny && n.Remain != nil:
		remain := Member{Kind: MemberRemain, Seg: keypath.Segment{Kind: keypath.SegAny}, branch: n}
		return remain, true
	}
	return Member{}, false
}

// RemainMember is the remain field of n, a branch whose keys are sensitive
// or not, as a pattern: the field whole when it is one value
// (RemainField.whole), otherwise any one key it collects.
func (n *Node) RemainMember(sensitive bool) Member {
	m := Member{Kind: MemberRemain, Seg: keypath.Segment{Kind: keypath.SegAny}, branch: n}
	if !n.RemainWhole(sensitive) {
		m.Kind = MemberCollected
	}
	return m
}

// RemainWhole reports whether n, a branch whose keys are sensitive or not,
// has a remain field that is one value (RemainField.whole) to a walk that
// withholds sensitive values.
func (n *Node) RemainWhole(sensitive bool) bool {
	remainWhole := n.Remain != nil && n.Remain.whole(sensitive)
	return remainWhole
}

// Members yields each member of n, a branch, that a or b, two of its
// values, holds, with its value on each side, in walk order: the fields as
// declared, then the keys the remain field collects by name. With whole —
// the remain field is one value, see RemainWhole — the remain field is one
// member instead, there while it collects a key on either side; a walk that
// withholds nothing, as a merge, passes false.
func (n *Node) Members(a, b Side, whole bool) iter.Seq2[Member, [2]reflect.Value] {
	members := func(yield func(Member, [2]reflect.Value) bool) {
		for i, f := range n.Fields {
			m := Member{Kind: MemberField, Seg: keypath.Segment{Kind: keypath.SegField, Name: f.Key}, Ord: OrdSeg{N: i}, field: f}
			left := fieldOf(a, f)
			right := fieldOf(b, f)
			if !yield(m, [2]reflect.Value{left, right}) {
				return
			}
		}
		if n.Remain == nil {
			return
		}
		ord := len(n.Fields)
		if whole {
			vals := [2]reflect.Value{n.collectedMap(a), n.collectedMap(b)}
			if vals[0].IsValid() || vals[1].IsValid() {
				yield(Member{Kind: MemberRemain, Seg: keypath.Segment{Kind: keypath.SegAny}, Ord: OrdSeg{N: ord}, branch: n}, vals)
			}
			return
		}
		for name, vals := range JoinEntries(n.Collected(a), n.Collected(b)) {
			m := Member{Kind: MemberCollected, Seg: keypath.MemberSegment(name), Ord: OrdSeg{N: ord, S: name}, branch: n}
			if !yield(m, vals) {
				return
			}
		}
	}
	return members
}

// Collected is what the remain field of n, a branch, holds in s, a value
// of n's type: its entries no field reads, in key order. A key a field
// reads is never the remain field's: decoding gives it to the field.
func (n *Node) Collected(s Side) MapRead {
	held := Resolve(n.remainIn(s))
	if !held.V.IsValid() {
		return MapRead{}
	}
	r := ReadMap(n.Remain.keys, held)
	r.Keys = slices.DeleteFunc(r.Keys, func(k MapKey) bool {
		del := !n.Collects(keypath.MemberSegment(k.Name))
		return del
	})
	return r
}

// remainIn is the remain field of n, a branch, in s, a value of n's type:
// invalid when s holds no struct or a nil embedded pointer stands in the
// way.
func (n *Node) remainIn(s Side) reflect.Value {
	if !s.V.IsValid() || s.IsNil {
		return reflect.Value{}
	}
	v, err := s.V.FieldByIndexErr(n.Remain.index)
	if err != nil {
		return reflect.Value{}
	}
	return v
}

// collectedMap is what the remain field of n, a branch, collects in s, a
// value of n's type, as one map of the field's type, or invalid for none:
// a remain field compared whole holds a value only while it collects a key,
// so an empty one and a nil one are alike, and an entry a field reads is
// not part of it.
func (n *Node) collectedMap(s Side) reflect.Value {
	held := Resolve(n.remainIn(s))
	matched := !held.V.IsValid() || held.IsNil || held.V.Len() == 0
	if matched {
		return reflect.Value{}
	}
	out := reflect.MakeMapWithSize(held.V.Type(), held.V.Len())
	for it := held.V.MapRange(); it.Next(); {
		key := it.Key()
		name := entryText(n.Remain.keys, key)
		seg := keypath.MemberSegment(name)
		if n.Collects(seg) {
			out.SetMapIndex(key, it.Value())
		}
	}
	outLen := out.Len()
	if outLen == 0 {
		return reflect.Value{}
	}
	return out
}

// JoinEntries yields the entries of a and b, two maps read in key order, by
// name, with the value each holds: invalid on a side without the entry.
func JoinEntries(a, b MapRead) iter.Seq2[string, [2]reflect.Value] {
	entries := func(yield func(string, [2]reflect.Value) bool) {
		i, j := 0, 0
		for i < len(a.Keys) || j < len(b.Keys) {
			var name string
			var vals [2]reflect.Value
			switch {
			case j >= len(b.Keys) || i < len(a.Keys) && a.Keys[i].Name < b.Keys[j].Name:
				name, vals[0] = a.Keys[i].Name, a.at(i)
				i++
			case i >= len(a.Keys) || a.Keys[i].Name > b.Keys[j].Name:
				name, vals[1] = b.Keys[j].Name, b.at(j)
				j++
			default:
				name, vals[0], vals[1] = a.Keys[i].Name, a.at(i), b.at(j)
				i++
				j++
			}
			if !yield(name, vals) {
				return
			}
		}
	}
	return entries
}

// In is m's value in s, a value of its branch's type: invalid when s holds
// none.
func (m Member) In(s Side) reflect.Value {
	switch m.Kind {
	case MemberField:
		v := fieldOf(s, m.field)
		return v
	case MemberCollected:
		ofSide := EntryOfSide(m.branch.Remain.keys, Resolve(m.branch.remainIn(s)), m.Seg.Name)
		return ofSide
	}
	collectedMap := m.branch.collectedMap(s)
	return collectedMap
}

// Slot is where m's value is set in v, an addressable value of its
// branch's type: the field, or the remain field's map with the key of m's
// entry in it, since a map entry is not addressable. ok is false when a nil
// embedded pointer stands in the way.
func (m Member) Slot(v reflect.Value) (slot reflect.Value, via keypath.Path, ok bool) {
	if m.Kind == MemberField {
		fv, err := m.field.Value(v)
		ok = err == nil
		return fv, nil, ok
	}
	rv, err := v.FieldByIndexErr(m.branch.Remain.index)
	if err != nil {
		return reflect.Value{}, nil, false
	}
	if m.Kind == MemberCollected {
		via = keypath.Path{{Kind: keypath.SegKey, Name: m.Seg.Name}}
	}
	return rv, via, true
}

// Declared is m's declared Go type: its field's, the remain field's
// element type, or for the remain field whole its map type.
func (m Member) Declared() reflect.Type {
	switch m.Kind {
	case MemberField:
		return m.field.StructField.Type
	case MemberCollected:
		declared := m.branch.Remain.StructField.Type.Elem()
		return declared
	}
	return m.branch.Remain.StructField.Type
}

// Node is the node of m's declared type, read through tier for a key the
// remain field holds (see RemainField.Node).
func (m Member) Node(tier func(reflect.Type) (*Node, error)) (*Node, error) {
	if m.Kind == MemberField {
		return m.field.Node, nil
	}
	n, err := m.branch.Remain.Node(tier)
	if err != nil || m.Kind == MemberRemain {
		return n, err
	}
	return n.Elem, nil
}

// SlotNode is the node of slot's value: m's own, or the remain field's map.
func (m Member) SlotNode(tier func(reflect.Type) (*Node, error)) (*Node, error) {
	if m.Kind == MemberField {
		return m.field.Node, nil
	}
	slotNode, err := m.branch.Remain.Node(tier)
	return slotNode, err
}

// Frame is f, the frame at m's branch, stepped into m.
func (m Member) Frame(f Frame) Frame {
	if m.Kind == MemberField {
		field := f.field(m.field)
		return field
	}
	r := m.branch.Remain
	f.tagged = f.tagged || r.tagged
	f.covered = f.covered || r.named
	if m.Seg.Kind == keypath.SegAny {
		return f
	}
	entry := f.Entry(m.Seg.Name, r.StructField.Type.Elem())
	return entry
}

// Site is s, where m's branch sits, stepped into m: what a printed entry
// inherits, as frame is for a comparison. A key the remain field collects
// sits as a map entry does, named like a credential or not by its key.
func (m Member) Site(s Site) Site {
	if m.Kind == MemberField {
		field := Site{
			Named:            m.field.named,
			Desc:             m.field.StructField.Tag.Get("desc"),
			Sensitive:        s.Sensitive || m.field.tagged,
			BeneathInterface: s.BeneathInterface,
		}
		return field
	}
	r := m.branch.Remain
	next := Site{
		Desc:             r.StructField.Tag.Get("desc"),
		Sensitive:        s.Sensitive || r.tagged || r.named,
		BeneathInterface: s.BeneathInterface,
	}
	if m.Seg.Kind != keypath.SegAny {
		next.Named = IsSensitiveName(m.Seg.Name) && TextCapable(r.StructField.Type.Elem())
		next.Keyed = true
	}
	return next
}

// Cursor is c, the cursor at m's branch, stepped into m. A remain member
// named [*] — the field whole, or the pattern of any key it collects — is
// owned by the remain field and spelled section[*].
func (m Member) Cursor(c Cursor) Cursor {
	if m.Kind == MemberField {
		fieldCursor := c.IntoField(m.field)
		return fieldCursor
	}
	r := m.branch.Remain
	if m.Seg.Kind == keypath.SegAny {
		next := c.intoRemain(r)
		next.Path = c.Path.Any()
		return next
	}
	intoRemain := c.intoRemain(r).intoCollected(m.Seg.Name, r.StructField.Type.Elem())
	return intoRemain
}
