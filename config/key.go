package config

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/config/internal/keypath"
)

// SegmentKind identifies one step in a configuration key.
type SegmentKind uint8

const (
	SegmentField SegmentKind = SegmentKind(keypath.SegField) // A struct field.
	SegmentKey   SegmentKind = SegmentKind(keypath.SegKey)   // A quoted map key.
	SegmentIndex SegmentKind = SegmentKind(keypath.SegIndex) // A list index.
	SegmentAny   SegmentKind = SegmentKind(keypath.SegAny)   // Any map entry or list element: [*].
)

// Segment is a field, map key, list index or wildcard. Name is used by
// SegmentField and SegmentKey; Index is used by SegmentIndex.
type Segment struct {
	Kind  SegmentKind
	Name  string
	Index int
}

// Key is a configuration key in the grammar used by Diff, FieldFor and appliers.
type Key []Segment

// ParseKey parses fields, quoted map keys, decimal list indexes and [*]
// patterns. A key begins with a field, or with a quoted map key naming a
// source key at the root that no field's key can spell (["a.b"]), as a
// report of unknown keys names it. A map key is its entry's text, whatever
// the map's key type (ports["80"], levels["WARN"]); ParseKey reads no
// schema, so [CanonicalKey] says which entry it names. Malformed and empty
// keys return an error wrapping ErrKey.
func ParseKey(text string) (Key, error) {
	p, err := keypath.Parse(text)
	if err != nil {
		return nil, err
	}
	key := make(Key, len(p))
	for i, s := range p {
		key[i] = Segment{Kind: SegmentKind(s.Kind), Name: s.Name, Index: s.Index}
	}
	return key, nil
}

// String returns the canonical spelling, quoting map keys as Go strings.
func (k Key) String() string {
	p := make(keypath.Path, len(k))
	for i, s := range k {
		p[i] = keypath.Segment{Kind: keypath.SegKind(s.Kind), Name: s.Name, Index: s.Index}
	}
	pString := p.String()
	return pString
}

// Fields returns only the struct fields, without map entries or list selectors.
// For example, items[0].port becomes items.port.
func (k Key) Fields() Key {
	var out Key
	for _, s := range k {
		if s.Kind == SegmentField {
			out = append(out, s)
		}
	}
	return out
}

// LastName returns the last field or map key, skipping indexes and wildcards.
// An empty key has no name and returns an empty string.
func (k Key) LastName() string {
	for _, seg := range slices.Backward(k) {
		if seg.Kind == SegmentField || seg.Kind == SegmentKey {
			return seg.Name
		}
	}
	return ""
}

// Within reports whether k is p or a key beneath it: p's segments begin k.
// A field and a map key of one name are one segment, as a key beneath an
// interface or remain field can be written either way — CanonicalKey writes
// it as a field — and a wildcard in p stands for any one of them or a list
// index. Within reads no schema, so a wildcard after a struct matches its
// fields too. Keys spelled by CanonicalKey compare exactly, so a store finds
// the rows a write of p replaces.
func (k Key) Within(p Key) bool {
	if len(p) > len(k) {
		return false
	}
	for i, s := range p {
		t := k[i]
		switch s.Kind {
		case SegmentAny:
			// Any segment: a field may be an interface's map key.
		case SegmentIndex:
			if t.Kind != SegmentIndex || t.Index != s.Index {
				return false
			}
		default:
			if t.Kind != SegmentField && t.Kind != SegmentKey || t.Name != s.Name {
				return false
			}
		}
	}
	return true
}

// FormerKey is a key a source set under a former name, one its field's alias
// tag lists.
type FormerKey struct {
	// Key is the field's key now, or the enclosing sensitive field when the
	// keys inside it are withheld.
	Key string `json:"key"`
	// Former is the key as the source wrote it, empty when Key withholds it.
	Former string `json:"former,omitempty"`
	// Source names the source that set it, as the load's log does: a file by
	// its path.
	Source string `json:"source"`
}

func (k FormerKey) String() string {
	if k.Former == "" {
		text := fmt.Sprintf("%s (sensitive contents) in %s", k.Key, k.Source)
		return text
	}
	text := fmt.Sprintf("%s (now %s) in %s", k.Former, k.Key, k.Source)
	return text
}

// formerKeyTexts is keys as the load's log names them.
func formerKeyTexts(keys []FormerKey) []string {
	texts := make([]string, len(keys))
	for i, k := range keys {
		texts[i] = k.String()
	}
	return texts
}

// sortedFormerKeys is keys in the order a snapshot lists them, each once.
func sortedFormerKeys(keys []FormerKey) []FormerKey {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b FormerKey) int {
		order := cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Former, b.Former), cmp.Compare(a.Source, b.Source))
		return order
	})
	unique := slices.Compact(sorted)
	return unique
}
