package input

import (
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// mapstructure and the validator name the field a failure is about in their
// own notation: struct keys joined by ".", map keys and indexes in brackets,
// the map key unescaped — named[a.b].port. A key holding "." or "]" makes
// such a name ambiguous on its own, so these functions read it against the
// keys actually present at each step: a struct key or a bracket is a key
// there only when exactly one present key matches it. A name they cannot
// place exactly is reported by its longest proven prefix.

// TreeKey translates a mapstructure name against the merged source tree that
// was decoded. It returns the key it proved, what the tree holds there, how
// many bytes of name that key accounts for, and whether it accounts for all
// of them.
func TreeKey(root *schema.Node, tree any, name string) (p keypath.Path, at any, used int, exact bool) {
	n, data := root, tree
	for used < len(name) {
		rest := name[used:]
		switch n.Kind {
		case schema.NodeBranch:
			if p != nil {
				if rest[0] != '.' {
					return p, data, used, false
				}
				rest = rest[1:]
			}
			key, matches := matchKey(rest, treeKeys(data))
			switch matches {
			case 0:
				key = rest[:FieldEnd(rest)] // the tree holds nothing to read it against
			case 1:
			default:
				return p, data, used, false
			}
			f := n.ByKey[key]
			if f == nil {
				return p, data, used, false
			}
			used += len(name[used:]) - len(rest) + len(key)
			p, n, data = p.Field(key), f.Node, treeChild(data, key)
		case schema.NodeMap:
			key, size, ok := MatchBracket(rest, treeKeys(data))
			if !ok {
				return p, data, used, false
			}
			used += size
			p, n, data = p.Key(key), n.Elem, TreeEntry(data, key)
		case schema.NodeList:
			i, size, ok := ParseBracketIndex(rest)
			if !ok {
				return p, data, used, false
			}
			used += size
			p, n, data = p.Index(i), n.Elem, TreeElement(data, i)
		default:
			return p, data, used, false // beneath a value decoded whole: its keys are its own
		}
	}
	return p, data, used, true
}

// UnknownKey is config.UnknownKey, which documents its fields, as this layer
// builds it: the root converts one into the other.
type UnknownKey struct {
	Key        string
	Suggestion string
	Hint       string
}

// UnusedKey names a key mapstructure reports as unused in the key grammar:
// a proven prefix and the source key no field took, a field when it can be
// read as one and a map key otherwise. A key read as a field of a struct is
// given the struct's closest field as its suggestion. A source key the tree
// does not hold exactly once where the prefix ends is named by the prefix,
// and at the root by the root's name, $.
func UnusedKey(root *schema.Node, tree any, name string) UnknownKey {
	p, at, used, exact := TreeKey(root, tree, name)
	probe := p
	if !exact {
		probe = p.Field("")
	}
	safe := schema.DiagnosticPath(root, probe)
	if len(safe) < len(probe) {
		key := UnknownKey{Key: safe.OrRoot()}
		return key
	}
	named, proven := unusedMember(p, at, name, used, exact)
	if !proven {
		atPrefix := UnknownKey{Key: p.OrRoot()}
		return atPrefix
	}
	k := UnknownKey{Key: named.String()}
	if exact && name != "" {
		return k
	}
	last := named[len(named)-1]
	if last.Kind != keypath.SegField {
		return k
	}
	_, n, err := root.WalkTo(schema.Cursor{}, p)
	if err == nil && n.Kind == schema.NodeBranch {
		field := ClosestField(n, last.Name)
		if field != "" {
			k.Suggestion = p.Field(field).String()
		}
	}
	return k
}

// UnusedKeyPath is the whole key a mapstructure name for an unused key
// names, when the tree proves it (see unusedMember).
func UnusedKeyPath(root *schema.Node, tree any, name string) (keypath.Path, bool) {
	p, at, used, exact := TreeKey(root, tree, name)
	named, proven := unusedMember(p, at, name, used, exact)
	return named, proven
}

// unusedMember is the whole key name names, given what TreeKey proved of
// it: p when that is all of name, otherwise the source key no field took
// beneath p, when the tree there holds it exactly once. mapstructure names
// an unused key by its struct's name, ".", and the key as written.
func unusedMember(p keypath.Path, at any, name string, used int, exact bool) (keypath.Path, bool) {
	if exact && name != "" { // "" is the root's empty key, not the root
		return p, true
	}
	raw, underStruct := strings.CutPrefix(name[used:], ".")
	if p == nil {
		raw, underStruct = name, true
	}
	key, matches := matchKey(raw, treeKeys(at))
	if !underStruct || matches != 1 || key != raw {
		return nil, false
	}
	named := p.Member(raw)
	return named, true
}

// ClosestField is the key of branch n's field that key most likely
// misspells: the fewest edits from it, ignoring case, within a third of
// key's length (and at least 2), so prot finds port but remote_name finds
// nothing among unrelated keys. A field as many edits away as the longer of
// the two is long is unrelated; at least one character must also match in
// place, so x finds nothing beside db. A tie goes to the key that sorts first.
func ClosestField(n *schema.Node, key string) string {
	field := schema.Closest(key, func(yield func(string) bool) {
		for _, f := range n.Fields {
			if !yield(f.Key) {
				return
			}
		}
	})
	return field
}

// FieldEnd is where the struct key s starts with ends.
func FieldEnd(s string) int {
	i := strings.IndexAny(s, ".[")
	if i >= 0 {
		return i
	}
	end := len(s)
	return end
}

// matchKey reads the struct key s starts with against keys, the keys the
// tree holds there: the key s holds whole or followed by "." or "[". It
// returns that key and how many distinct keys match; one is a match, more
// leave s ambiguous.
func matchKey(s string, keys []string) (key string, matches int) {
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if seen[k] || !strings.HasPrefix(s, k) {
			continue
		}
		seen[k] = true
		if len(s) > len(k) && s[len(k)] != '.' && s[len(k)] != '[' {
			continue
		}
		key = k
		matches++
	}
	return key, matches
}

// MatchBracket reads the map key that the bracketed selector s starts with
// writes unescaped: the one key in keys that s holds followed by "]" and the
// end, "." or "[". It returns the key and the bytes the selector took.
func MatchBracket(s string, keys []string) (key string, size int, ok bool) {
	if s == "" || s[0] != '[' {
		return "", 0, false
	}
	found := 0
	for _, k := range keys {
		end := 1 + len(k)
		if !strings.HasPrefix(s[1:], k) || end >= len(s) || s[end] != ']' {
			continue
		}
		after := end + 1
		if after < len(s) && s[after] != '.' && s[after] != '[' {
			continue
		}
		key, size = k, end+1
		found++
	}
	ok = found == 1
	return key, size, ok
}

// ParseBracketIndex reads the index s starts with: [0].
func ParseBracketIndex(s string) (index, size int, ok bool) {
	if s == "" || s[0] != '[' {
		return 0, 0, false
	}
	end := strings.IndexByte(s, ']')
	if end < 0 {
		return 0, 0, false
	}
	i, err := strconv.Atoi(s[1:end])
	if err != nil || i < 0 {
		return 0, 0, false
	}
	size = end + 1
	return i, size, true
}

// The merged tree holds a struct or map as map[string]any, a typed map a
// source set with its own keys as that map (see schema.KeysAsText), and a list as
// []any; decoding also takes a map for a one-element list and a list of
// maps for one map, so the helpers read those shapes too. An entry is named
// by its key as written, or a typed key by its text (see schema.KeyCodec).

// treeAt is what tree holds at p, nil when it holds nothing there.
func treeAt(tree any, p keypath.Path) any {
	at := tree
	for _, s := range p {
		switch s.Kind {
		case keypath.SegIndex:
			at = TreeElement(at, s.Index)
		case keypath.SegKey:
			at = TreeEntry(at, s.Name)
		default:
			at = treeChild(at, s.Name)
		}
	}
	return at
}

func treeChild(data any, key string) any {
	e, _ := MapEntry(data, key)
	return e
}

func treeKeys(data any) []string {
	d, ok := data.([]any)
	if !ok {
		keys := mapEntryNames(data)
		return keys
	}
	var keys []string
	for _, e := range d {
		keys = append(keys, treeKeys(e)...)
	}
	return keys
}

func TreeEntry(data any, key string) any {
	d, ok := data.([]any)
	if !ok {
		entry := treeChild(data, key)
		return entry
	}
	var found any
	for _, e := range d {
		v := TreeEntry(e, key)
		if v != nil {
			found = v // a later map wins, as decoding merges them
		}
	}
	return found
}

func TreeElement(data any, i int) any {
	switch d := data.(type) {
	case []any:
		if i < len(d) {
			element := d[i]
			return element
		}
	case map[string]any:
		if i == 0 {
			return d
		}
	}
	return nil
}
