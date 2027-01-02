package input

import (
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// UnknownKey is config.UnknownKey, which documents its fields, as this layer
// builds it: the root converts one into the other.
type UnknownKey struct {
	Key        string
	Suggestion string
	Hint       string
}

// UnusedKey is at, a key no field of root read, as a diagnostic names it. One
// read as a field of a struct is given the struct's closest field as its
// suggestion.
func UnusedKey(root *schema.Node, at keypath.Path) UnknownKey {
	shown := schema.DiagnosticPath(root, at)
	k := UnknownKey{Key: shown.OrRoot()}
	if len(shown) < len(at) || len(at) == 0 {
		return k
	}
	parent, last := at[:len(at)-1], at[len(at)-1]
	_, n, err := root.WalkTo(schema.Cursor{}, parent)
	if err != nil || n.Kind != schema.NodeBranch || last.Kind != keypath.SegField || n.ByKey[last.Name] != nil {
		return k
	}
	field := ClosestField(n, last.Name)
	if field != "" {
		k.Suggestion = parent.Field(field).String()
	}
	return k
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

// The validator names the field a rule failed on in its own notation: struct
// fields joined by ".", map keys and indexes in brackets, the map key
// unescaped, as in Named[a.b].Port. These read such a name against the keys
// present.

// FieldEnd is where the struct key s starts with ends.
func FieldEnd(s string) int {
	i := strings.IndexAny(s, ".[")
	if i >= 0 {
		return i
	}
	end := len(s)
	return end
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
