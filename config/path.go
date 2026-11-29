package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A key names one value of a configuration, in one grammar every output of
// this package uses:
//
//	db.host                a struct field: its key segment
//	items[0].port          a slice or array element: its decimal index
//	named["primary"].port  a map entry: its key's text, always quoted as a Go string
//	ports["80"]            an entry of a map keyed by any type with text (see keyCodec)
//	limits["/upload"]
//	items[*].port          any element or entry, in a schema pattern
//	["a.b"].port           a source key at the root no field's key can spell
//	extra.x, extra["a.b"]  a key beneath an interface, a remain field, or
//	                       a key no field reads: a member (see member)
//
// Quoting every map key keeps a key holding ".", "[", "]" or a quote — or
// one that looks like an index — from reading as structure. A key begins
// with a field, or with a quoted map key: the root is a struct, so a key
// that begins with one names a source key no field reads, as a report of
// unknown keys names it, and never an index or a wildcard.

type segKind uint8

const (
	segField segKind = iota // a struct field: db
	segKey                  // a map entry: ["primary"]
	segIndex                // a slice or array element: [0]
	segAny                  // any element or entry, in a pattern: [*]
)

type segment struct {
	kind  segKind
	name  string // segField, segKey
	index int    // segIndex
}

// keyPath is a key as typed segments. The empty path is the root.
type keyPath []segment

func (p keyPath) String() string {
	size := 0
	for _, s := range p {
		size += len(s.name) + 4 // a dot or brackets and quotes, an index's digits mostly
	}
	var b strings.Builder
	b.Grow(size)
	for i, s := range p {
		switch s.kind {
		case segField:
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.name)
		case segKey:
			b.WriteByte('[')
			b.WriteString(strconv.Quote(s.name))
			b.WriteByte(']')
		case segIndex:
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(s.index))
			b.WriteByte(']')
		case segAny:
			b.WriteString("[*]")
		}
	}
	bString := b.String()
	return bString
}

// orRoot is p's text, or "$" for the root, so a message never names an empty
// key.
func (p keyPath) orRoot() string {
	if len(p) == 0 {
		return "$"
	}
	orRoot := p.String()
	return orRoot
}

// field, key, index and any return p extended by one segment; p's backing
// array is never shared.
func (p keyPath) field(name string) keyPath {
	field := append(slices.Clip(p), segment{kind: segField, name: name})
	return field
}

func (p keyPath) key(k string) keyPath {
	key := append(slices.Clip(p), segment{kind: segKey, name: k})
	return key
}

// member is p extended by a member: a key no schema types, so neither a
// field nor a map entry it declares — one beneath an interface, one a
// remain field collects, a source key no field reads. A member is a field
// wherever its name can be one and a quoted map key otherwise, so data
// beneath an interface reads as a file writes it: extra.x, extra["a.b"].
func (p keyPath) member(name string) keyPath {
	path := append(slices.Clip(p), memberSegment(name))
	return path
}

func memberSegment(name string) segment {
	kind := segKey
	if validFieldKey(name) {
		kind = segField
	}
	member := segment{kind: kind, name: name}
	return member
}

// entrySegment names a map entry: a member beneath an interface, otherwise
// the quoted key a schema's map declares.
func entrySegment(name string, beneathInterface bool) segment {
	if beneathInterface {
		s := memberSegment(name)
		return s
	}
	entry := segment{kind: segKey, name: name}
	return entry
}

func (p keyPath) entry(name string, beneathInterface bool) keyPath {
	entry := append(slices.Clip(p), entrySegment(name, beneathInterface))
	return entry
}

func (p keyPath) index(i int) keyPath {
	index := append(slices.Clip(p), segment{kind: segIndex, index: i})
	return index
}

// raw is p as a merged tree keys it: a field or map key by its name, an
// index as its decimal text.
func (p keyPath) raw() []string {
	out := make([]string, len(p))
	for i, s := range p {
		if s.kind == segIndex {
			out[i] = strconv.Itoa(s.index)
		} else {
			out[i] = s.name
		}
	}
	return out
}

func (p keyPath) child(s segment) keyPath {
	child := append(slices.Clip(p), s)
	return child
}

func (p keyPath) any() keyPath {
	path := append(slices.Clip(p), segment{kind: segAny})
	return path
}

// isPattern reports whether p holds [*], so names no one key.
func (p keyPath) isPattern() bool {
	isPattern := slices.ContainsFunc(p, func(s segment) bool {
		ok := s.kind == segAny
		return ok
	})
	return isPattern
}

// keyList is keys for a message: in key order, each once, joined by ", ".
// A walk over map entries meets them in no particular order.
func keyList(keys []keyPath) string {
	sorted := slices.SortedFunc(slices.Values(keys), comparePaths)
	names := make([]string, 0, len(sorted))
	for _, p := range sorted {
		names = append(names, p.orRoot())
	}
	joined := strings.Join(slices.Compact(names), ", ")
	return joined
}

// keySyntaxError is why text does not parse as a key. It matches ErrKey.
type keySyntaxError struct {
	text   string
	reason string // what in text breaks the grammar, quoting parts of it
}

func (e *keySyntaxError) Error() string {
	msg := fmt.Sprintf("%s %q: %s", ErrKey, e.text, e.reason)
	return msg
}

func (e *keySyntaxError) Unwrap() error { return ErrKey }

// parseKeyPath parses a key in the grammar above, or returns the
// *keySyntaxError saying why s is no key. Wildcards ([*]) are accepted; a
// caller that needs a concrete key rejects them.
func parseKeyPath(s string) (keyPath, error) {
	malformed := func(format string, args ...any) error {
		err := &keySyntaxError{text: s, reason: fmt.Sprintf(format, args...)}
		return err
	}
	var p keyPath
	rest := s
	wantField := true // a key starts with a field, and so does each segment after "."
	for rest != "" {
		if rest[0] == '[' {
			switch {
			case len(p) == 0 && !strings.HasPrefix(rest, `["`):
				err := malformed("a key begins with a field or a quoted map key")
				return nil, err
			case len(p) > 0 && wantField:
				err := malformed("a selector must follow a field")
				return nil, err
			}
			seg, n, err := parseSelector(rest)
			if err != nil {
				err = malformed("%s", err)
				return nil, err
			}
			p = append(p, seg)
			rest, wantField = rest[n:], false
		} else {
			if !wantField {
				err := malformed("expected \".\" or \"[\" after %q", p.String())
				return nil, err
			}
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			name := rest[:end]
			problem := fieldKeyProblem(name)
			if problem != "" {
				err := malformed("%q is not a field key: %s", name, problem)
				return nil, err
			}
			p = append(p, segment{kind: segField, name: name})
			rest = rest[end:]
			wantField = false
		}
		next, ok := strings.CutPrefix(rest, ".")
		if ok {
			if next == "" {
				err := malformed("ends with \".\"")
				return nil, err
			}
			rest, wantField = next, true
		}
	}
	if len(p) == 0 {
		err := malformed("it is empty")
		return nil, err
	}
	return p, nil
}

// parseSelector parses the bracketed selector s starts with, returning it and
// the bytes it took.
func parseSelector(s string) (segment, int, error) {
	switch {
	case strings.HasPrefix(s, "[*]"):
		wildcard := segment{kind: segAny}
		return wildcard, 3, nil
	case strings.HasPrefix(s, `["`):
		quoted, err := strconv.QuotedPrefix(s[1:])
		if err != nil {
			err = fmt.Errorf("unterminated map key")
			return segment{}, 0, err
		}
		name, err := strconv.Unquote(quoted)
		if err != nil {
			return segment{}, 0, err
		}
		n := 1 + len(quoted)
		if n >= len(s) || s[n] != ']' {
			err = fmt.Errorf("map key %s is not followed by \"]\"", quoted)
			return segment{}, 0, err
		}
		key := segment{kind: segKey, name: name}
		consumed := n + 1
		return key, consumed, nil
	}
	end := strings.IndexByte(s, ']')
	if end < 0 {
		err := fmt.Errorf("unterminated selector")
		return segment{}, 0, err
	}
	digits := s[1:end]
	i, err := strconv.Atoi(digits)
	failed := err != nil || i < 0 || digits != strconv.Itoa(i)
	if failed {
		err = fmt.Errorf("selector [%s] is neither an index, a quoted map key nor [*]", digits)
		return segment{}, 0, err
	}
	index := segment{kind: segIndex, index: i}
	consumed := end + 1
	return index, consumed, nil
}

// validFieldKey reports whether name can be a struct field's key segment.
func validFieldKey(name string) bool {
	ok := fieldKeyProblem(name) == ""
	return ok
}

// fieldKeyProblem is why name cannot be a struct field's key segment, or ""
// when it can: it is empty, is $, the name every message gives the root,
// or holds a character the grammar uses for structure.
func fieldKeyProblem(name string) string {
	switch name {
	case "":
		return "it is empty"
	case "$":
		return "$ names the root"
	}
	for _, r := range name {
		switch {
		case r == '.', r == '[', r == ']', r == '\\', r == '*', r == '"':
			problem := fmt.Sprintf("it holds %q, which keys use for structure", r)
			return problem
		case unicode.IsControl(r):
			return "it holds a control character"
		}
	}
	return ""
}
