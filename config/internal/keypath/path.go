package keypath

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
)

// SegKind is what a segment names.
type SegKind uint8

const (
	SegField SegKind = iota // a struct field: db
	SegKey                  // a map entry: ["primary"]
	SegIndex                // a slice or array element: [0]
	SegAny                  // any element or entry, in a pattern: [*]
)

// Segment is one step of a key.
type Segment struct {
	Kind  SegKind
	Name  string // SegField, SegKey
	Index int    // SegIndex
}

// Path is a key as typed segments. The empty path is the root.
type Path []Segment

func (p Path) String() string {
	size := 0
	for _, s := range p {
		size += len(s.Name) + 4 // a dot or brackets and quotes, an index's digits mostly
	}
	var b strings.Builder
	b.Grow(size)
	for i, s := range p {
		switch s.Kind {
		case SegField:
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(s.Name)
		case SegKey:
			b.WriteByte('[')
			b.WriteString(strconv.Quote(s.Name))
			b.WriteByte(']')
		case SegIndex:
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(s.Index))
			b.WriteByte(']')
		case SegAny:
			b.WriteString("[*]")
		}
	}
	bString := b.String()
	return bString
}

// OrRoot is p's text, or "$" for the root, so a message never names an empty
// key.
func (p Path) OrRoot() string {
	if len(p) == 0 {
		return "$"
	}
	orRoot := p.String()
	return orRoot
}

// Field, Key, Index and Any return p extended by one segment; p's backing
// array is never shared.
func (p Path) Field(name string) Path {
	field := p.Child(Segment{Kind: SegField, Name: name})
	return field
}

func (p Path) Key(k string) Path {
	key := p.Child(Segment{Kind: SegKey, Name: k})
	return key
}

// Member is p extended by a member: a key no schema types, so neither a
// field nor a map entry it declares — one beneath an interface, one a
// remain field collects, a source key no field reads. A member is a field
// wherever its name can be one and a quoted map key otherwise, so data
// beneath an interface reads as a file writes it: extra.x, extra["a.b"].
func (p Path) Member(name string) Path {
	path := p.Child(MemberSegment(name))
	return path
}

// MemberSegment is the segment [Path.Member] adds.
func MemberSegment(name string) Segment {
	kind := SegKey
	if ValidFieldKey(name) {
		kind = SegField
	}
	member := Segment{Kind: kind, Name: name}
	return member
}

// EntrySegment names a map entry: a member beneath an interface, otherwise
// the quoted key a schema's map declares.
func EntrySegment(name string, beneathInterface bool) Segment {
	if beneathInterface {
		s := MemberSegment(name)
		return s
	}
	entry := Segment{Kind: SegKey, Name: name}
	return entry
}

func (p Path) Entry(name string, beneathInterface bool) Path {
	entry := p.Child(EntrySegment(name, beneathInterface))
	return entry
}

func (p Path) Index(i int) Path {
	index := p.Child(Segment{Kind: SegIndex, Index: i})
	return index
}

// Raw is p as a merged tree keys it: a field or map key by its name, an
// index as its decimal text.
func (p Path) Raw() []string {
	out := make([]string, len(p))
	for i, s := range p {
		if s.Kind == SegIndex {
			out[i] = strconv.Itoa(s.Index)
		} else {
			out[i] = s.Name
		}
	}
	return out
}

// Child is p extended by s. A walk holds many paths, so each has room for its
// own segments only, where append would leave as many again free.
func (p Path) Child(s Segment) Path {
	child := make(Path, len(p)+1)
	copy(child, p)
	child[len(p)] = s
	return child
}

func (p Path) Any() Path {
	path := p.Child(Segment{Kind: SegAny})
	return path
}

// IsPattern reports whether p holds [*], so names no one key.
func (p Path) IsPattern() bool {
	isPattern := slices.ContainsFunc(p, func(s Segment) bool {
		ok := s.Kind == SegAny
		return ok
	})
	return isPattern
}

// SyntaxError is why text does not parse as a key. It matches
// [cfgerr.ErrKey].
type SyntaxError struct {
	text   string
	Reason string // what in text breaks the grammar, quoting parts of it
}

func (e *SyntaxError) Error() string {
	msg := fmt.Sprintf("%s %q: %s", cfgerr.ErrKey, e.text, e.Reason)
	return msg
}

func (e *SyntaxError) Unwrap() error { return cfgerr.ErrKey }

// Parse parses a key in the package's grammar, or returns the
// *SyntaxError saying why s is no key. Wildcards ([*]) are accepted; a
// caller that needs a concrete key rejects them.
func Parse(s string) (Path, error) {
	malformed := func(format string, args ...any) error {
		err := &SyntaxError{text: s, Reason: fmt.Sprintf(format, args...)}
		return err
	}
	var p Path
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
			problem := FieldKeyProblem(name)
			if problem != "" {
				err := malformed("%q is not a field key: %s", name, problem)
				return nil, err
			}
			p = append(p, Segment{Kind: SegField, Name: name})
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
func parseSelector(s string) (Segment, int, error) {
	switch {
	case strings.HasPrefix(s, "[*]"):
		wildcard := Segment{Kind: SegAny}
		return wildcard, 3, nil
	case strings.HasPrefix(s, `["`):
		quoted, err := strconv.QuotedPrefix(s[1:])
		if err != nil {
			err = fmt.Errorf("unterminated map key")
			return Segment{}, 0, err
		}
		name, err := strconv.Unquote(quoted)
		if err != nil {
			return Segment{}, 0, err
		}
		n := 1 + len(quoted)
		if n >= len(s) || s[n] != ']' {
			err = fmt.Errorf("map key %s is not followed by \"]\"", quoted)
			return Segment{}, 0, err
		}
		key := Segment{Kind: SegKey, Name: name}
		consumed := n + 1
		return key, consumed, nil
	}
	end := strings.IndexByte(s, ']')
	if end < 0 {
		err := fmt.Errorf("unterminated selector")
		return Segment{}, 0, err
	}
	digits := s[1:end]
	i, err := strconv.Atoi(digits)
	failed := err != nil || i < 0 || digits != strconv.Itoa(i)
	if failed {
		err = fmt.Errorf("selector [%s] is neither an index, a quoted map key nor [*]", digits)
		return Segment{}, 0, err
	}
	index := Segment{Kind: SegIndex, Index: i}
	consumed := end + 1
	return index, consumed, nil
}

// ValidFieldKey reports whether name can be a struct field's key segment.
func ValidFieldKey(name string) bool {
	ok := FieldKeyProblem(name) == ""
	return ok
}

// FieldKeyProblem is why name cannot be a struct field's key segment, or ""
// when it can: it is empty, is $, the name every message gives the root,
// or holds a character the grammar uses for structure.
func FieldKeyProblem(name string) string {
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

func (p Path) FaultText() string {
	faultText := p.OrRoot()
	return faultText
}

func (p Path) FaultKey() (Path, bool) { return p, true }
