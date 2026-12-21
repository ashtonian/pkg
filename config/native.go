package config

import (
	"fmt"
	"iter"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// mapstructure and the validator name the field a failure is about in their
// own notation: struct keys joined by ".", map keys and indexes in brackets,
// the map key unescaped — named[a.b].port. A key holding "." or "]" makes
// such a name ambiguous on its own, so these functions read it against the
// keys actually present at each step: a struct key or a bracket is a key
// there only when exactly one present key matches it. A name they cannot
// place exactly is reported by its longest proven prefix.

// treeKey translates a mapstructure name against the merged source tree that
// was decoded. It returns the key it proved, what the tree holds there, how
// many bytes of name that key accounts for, and whether it accounts for all
// of them.
func treeKey(root *schemaNode, tree any, name string) (p keyPath, at any, used int, exact bool) {
	n, data := root, tree
	for used < len(name) {
		rest := name[used:]
		switch n.kind {
		case nodeBranch:
			if p != nil {
				if rest[0] != '.' {
					return p, data, used, false
				}
				rest = rest[1:]
			}
			key, matches := matchKey(rest, treeKeys(data))
			switch matches {
			case 0:
				key = rest[:fieldEnd(rest)] // the tree holds nothing to read it against
			case 1:
			default:
				return p, data, used, false
			}
			f := n.byKey[key]
			if f == nil {
				return p, data, used, false
			}
			used += len(name[used:]) - len(rest) + len(key)
			p, n, data = p.field(key), f.node, treeChild(data, key)
		case nodeMap:
			key, size, ok := matchBracket(rest, treeKeys(data))
			if !ok {
				return p, data, used, false
			}
			used += size
			p, n, data = p.key(key), n.elem, treeEntry(data, key)
		case nodeList:
			i, size, ok := parseBracketIndex(rest)
			if !ok {
				return p, data, used, false
			}
			used += size
			p, n, data = p.index(i), n.elem, treeElement(data, i)
		default:
			return p, data, used, false // beneath a value decoded whole: its keys are its own
		}
	}
	return p, data, used, true
}

// unusedKey names a key mapstructure reports as unused in the key grammar:
// a proven prefix and the source key no field took, a field when it can be
// read as one and a map key otherwise. A key read as a field of a struct is
// given the struct's closest field as its suggestion. A source key the tree
// does not hold exactly once where the prefix ends is named by the prefix,
// and at the root by the root's name, $.
func unusedKey(root *schemaNode, tree any, name string) UnknownKey {
	p, at, used, exact := treeKey(root, tree, name)
	probe := p
	if !exact {
		probe = p.field("")
	}
	safe := diagnosticPath(root, probe)
	if len(safe) < len(probe) {
		key := UnknownKey{Key: safe.orRoot()}
		return key
	}
	named, proven := unusedMember(p, at, name, used, exact)
	if !proven {
		atPrefix := UnknownKey{Key: p.orRoot()}
		return atPrefix
	}
	k := UnknownKey{Key: named.String()}
	if exact && name != "" {
		return k
	}
	last := named[len(named)-1]
	if last.kind != segField {
		return k
	}
	_, n, err := root.walkTo(cursor{}, p)
	if err == nil && n.kind == nodeBranch {
		field := closestField(n, last.name)
		if field != "" {
			k.Suggestion = p.field(field).String()
		}
	}
	return k
}

// unusedKeyPath is the whole key a mapstructure name for an unused key
// names, when the tree proves it (see unusedMember).
func unusedKeyPath(root *schemaNode, tree any, name string) (keyPath, bool) {
	p, at, used, exact := treeKey(root, tree, name)
	named, proven := unusedMember(p, at, name, used, exact)
	return named, proven
}

// unusedMember is the whole key name names, given what treeKey proved of
// it: p when that is all of name, otherwise the source key no field took
// beneath p, when the tree there holds it exactly once. mapstructure names
// an unused key by its struct's name, ".", and the key as written.
func unusedMember(p keyPath, at any, name string, used int, exact bool) (keyPath, bool) {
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
	named := p.member(raw)
	return named, true
}

// diagnosticPath is p as a diagnostic may show it: cut where a sensitive
// value's keys begin (schemaNode.withholdsBeneath), since they can be
// credentials as well as its values.
func diagnosticPath(root *schemaNode, p keyPath) keyPath {
	if root == nil {
		return p
	}
	c, n := cursor{}, root
	for i, s := range p {
		if n.withholdsBeneath(c, s) {
			path := p[:i]
			return path
		}
		var err error
		c, n, err = n.walkTo(c, keyPath{s})
		if err != nil {
			break
		}
	}
	return p
}

// closestField is the key of branch n's field that key most likely
// misspells: the fewest edits from it, ignoring case, within a third of
// key's length (and at least 2), so prot finds port but remote_name finds
// nothing among unrelated keys. A field as many edits away as the longer of
// the two is long is unrelated; at least one character must also match in
// place, so x finds nothing beside db. A tie goes to the key that sorts first.
func closestField(n *schemaNode, key string) string {
	field := closest(key, func(yield func(string) bool) {
		for _, f := range n.fields {
			if !yield(f.key) {
				return
			}
		}
	})
	return field
}

// closest is the candidate key most likely misspells, by closestField's
// rules, or "".
func closest(key string, candidates iter.Seq[string]) string {
	key = strings.ToLower(key)
	keyLen := utf8.RuneCountInString(key)
	best, bestDist := "", max(2, keyLen/3)+1
	for c := range candidates {
		lower := strings.ToLower(c)
		runes := []rune(lower)
		if keyLen-len(runes) > bestDist || len(runes)-keyLen > bestDist {
			continue
		}
		shared := false
		for i, r := range []rune(key) {
			if i < len(runes) && r == runes[i] {
				shared = true
				break
			}
		}
		if !shared {
			continue
		}
		d := editDistance(key, lower)
		n := max(keyLen, utf8.RuneCountInString(lower))
		if d >= n {
			continue
		}
		if d < bestDist || d == bestDist && c < best {
			best, bestDist = c, d
		}
	}
	return best
}

// editDistance is the optimal string alignment distance, in runes.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	var before []int
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], before[j-2]+1)
			}
		}
		before, prev = prev, cur
	}
	distance := prev[len(rb)]
	return distance
}

// fieldEnd is where the struct key s starts with ends.
func fieldEnd(s string) int {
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

// matchBracket reads the map key that the bracketed selector s starts with
// writes unescaped: the one key in keys that s holds followed by "]" and the
// end, "." or "[". It returns the key and the bytes the selector took.
func matchBracket(s string, keys []string) (key string, size int, ok bool) {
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

// parseBracketIndex reads the index s starts with: [0].
func parseBracketIndex(s string) (index, size int, ok bool) {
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
// source set with its own keys as that map (see keysAsText), and a list as
// []any; decoding also takes a map for a one-element list and a list of
// maps for one map, so the helpers read those shapes too. An entry is named
// by its key as written, or a typed key by its text (see keyCodec).

func treeChild(data any, key string) any {
	e, _ := mapEntry(data, key)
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

func treeEntry(data any, key string) any {
	d, ok := data.([]any)
	if !ok {
		entry := treeChild(data, key)
		return entry
	}
	var found any
	for _, e := range d {
		v := treeEntry(e, key)
		if v != nil {
			found = v // a later map wins, as decoding merges them
		}
	}
	return found
}

func treeElement(data any, i int) any {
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

// validatorKey translates a validator struct namespace — the root type's
// name (see [belowValidatorRoot]), then Go field names, map keys and indexes
// in brackets: Config.DB.Pools[0].Max — against the validated config v. A
// squashed struct's field name contributes no key segment, and neither does
// a remain field's: each of its entries is a key of the struct holding it,
// so Config.Plugins.Extra[x] is plugins.x. The validator prints a map key with
// %v, a String method included, so the key is found by that text and named
// by its own (see keyCodec): levels["1"], not levels["info"]. exact is false
// when the namespace cannot be placed exactly, two keys printing alike
// included, and so is a remain field's entry another field reads.
func validatorKey(v reflect.Value, structNS string) (keyPath, bool) {
	rest, ok := belowValidatorRoot(v.Type(), structNS)
	if !ok {
		return nil, false
	}
	var p keyPath
	beneathInterface := false
	var collector *schemaNode // the struct whose remain field holds the next entry
	for rest != "" {
		var throughInterface bool
		v, throughInterface = derefNoting(v)
		beneathInterface = beneathInterface || throughInterface
		switch {
		case v.Kind() == reflect.Struct:
			name := rest[:fieldEnd(rest)]
			f, ok := v.Type().FieldByName(name)
			if !ok {
				return p, false
			}
			// A promoted field is reached through the structs embedding it;
			// a squashed one contributes no key.
			holder := v.Type()
			for _, i := range f.Index {
				v = derefValue(v)
				kind := v.Kind()
				if kind != reflect.Struct {
					return p, false
				}
				hop := v.Type().Field(i)
				key, skip := fieldKey(hop)
				switch {
				case skip && koanfTag(hop).Has("remain"):
					n, err := metadataOf(holder)
					if err != nil || n.remain == nil {
						return p, false
					}
					collector = n
				case skip:
					return p, false
				case key != "":
					p = p.field(key)
				}
				v = v.Field(i)
			}
			rest = rest[len(name):]
		case v.Kind() == reflect.Map:
			keys := make([]string, 0, v.Len())
			byText := map[string]reflect.Value{}
			for _, k := range v.MapKeys() {
				text := fmt.Sprintf("%v", k.Interface())
				keys = append(keys, text)
				byText[text] = k
			}
			key, size, ok := matchBracket(rest, keys)
			if !ok {
				return p, false
			}
			k := byText[key]
			name := entryName(k)
			switch {
			case collector == nil:
				p = p.entry(name, beneathInterface)
			case collector.collects(memberSegment(name)):
				p, collector = p.member(name), nil
			default:
				return p, false
			}
			v, rest = v.MapIndex(k), rest[size:]
		case v.Kind() == reflect.Slice || v.Kind() == reflect.Array:
			i, size, ok := parseBracketIndex(rest)
			matched := !ok || i >= v.Len()
			if matched {
				return p, false
			}
			p, v, rest = p.index(i), v.Index(i), rest[size:]
		default:
			return p, false
		}
		rest = strings.TrimPrefix(rest, ".")
	}
	// A remain field's map is no key of its own: its struct's key is not it.
	matched := collector == nil
	return p, matched
}

// belowValidatorRoot is ns, a validator namespace of a value of type t, past
// the root's part. go-playground starts a namespace with the name of the
// struct type it validates and a dot — a generic type's name holds its type
// arguments, dots included — and with nothing for an unnamed struct type.
func belowValidatorRoot(t reflect.Type, ns string) (string, bool) {
	name := derefType(t).Name()
	if name == "" {
		ok := ns != ""
		return ns, ok
	}
	cutPrefix, prefix := strings.CutPrefix(ns, name+".")
	return cutPrefix, prefix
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
