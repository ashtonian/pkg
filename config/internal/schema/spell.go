package schema

import "github.com/ashtonian/pkg/config/internal/keypath"

// SpellSegment spells p[i], a segment of a key at n, in place, the one way
// config prints it: a field by its key, not a former name or another
// letter case; a key n's remain field collects, or one beneath an
// interface, as a field wherever it can be one; and a map entry by the text
// of the key it decodes to (see KeyCodec), which must read back to that key.
// [*] and an index are left as written. former is the former name a field
// was named by, or "". Every key a caller writes, an edit's or an
// applier's prefix, is spelled through it, so they are spelled alike.
func SpellSegment(n *Node, p keypath.Path, i int) (former string, err error) {
	s := &p[i]
	switch {
	case n.Kind == NodeDynamic && s.Kind == keypath.SegKey, n.Kind == NodeBranch && n.Collects(*s):
		*s = keypath.MemberSegment(s.Name)
	case n.Kind == NodeBranch && s.Kind == keypath.SegField:
		// A field spelled as a map key is left as written: WalkTo refuses
		// it.
		f, alias := n.Lookup(s.Name)
		if f != nil {
			written := s.Name
			s.Name = f.Key
			if alias {
				return written, nil
			}
		}
	case n.Kind == NodeMap && s.Kind == keypath.SegKey:
		text, err := n.Keys.Canonical(s.Name)
		if err != nil {
			err = NotRead(p, "%s is keyed by %s, which the entry's key does not decode into", p[:i], TypeText{Type: n.Type.Key()})
			return "", err
		}
		s.Name = text
	}
	return "", nil
}
