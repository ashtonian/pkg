// Package path provides immutable typed paths for gowalker. Use [Parse] for
// fields, quoted string map keys and indexes, such as Servers["primary"].Ports[0].
// Use [Of] with [Field], [Key], [Index] and [Deref] for exact key types, arbitrary
// field names, or explicit pointer/interface dereferencing. A zero [Path] selects
// the root. Paths do not support wildcards or implicit key conversion.
//
// A path is not a configuration key. A key names a setting as a source or a
// report spells it, so its grammar takes a field such as log-level, every
// map key as text and [*] for a pattern, and the empty text is no key; the
// config module of this repository keeps that grammar to itself. A path
// selects one existing place in one Go value, so a map key keeps its Go
// type, the empty path is the root and nothing spells a pattern.
package path

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrSyntax is Parse's error for text outside the path grammar: a field
	// name that is not a Go identifier, whitespace outside a quoted key, an
	// unterminated or badly escaped key, a negative or non-numeric index, an
	// empty step, or invalid UTF-8.
	ErrSyntax = errors.New("path: invalid syntax")
	// ErrUnrepresentable is MarshalText's error for a path the text grammar
	// cannot hold without changing its meaning: a field name that is not a Go
	// identifier, a map key that is not a plain string, a negative index or
	// a Deref step.
	ErrUnrepresentable = errors.New("path: no lossless text representation")
	// ErrLimit is the error for Parse input, or MarshalText output, longer
	// than MaxTextBytes.
	ErrLimit = errors.New("path: text exceeds 65536 bytes")
)

// MaxTextBytes bounds Parse input. Typed paths are bounded during resolution.
const MaxTextBytes = 65536

// Kind distinguishes path steps. The zero value is invalid.
type Kind uint8

const (
	// FieldKind selects a struct field by its name in the engine's view.
	FieldKind Kind = iota + 1
	// KeyKind selects a map entry by a key of the map's key type.
	KeyKind
	// IndexKind selects an existing slice or array element.
	IndexKind
	// DerefKind selects what a pointer or interface holds.
	DerefKind
)

// Step is a field name, a typed map key, a list index or an explicit dereference.
// A key retains its Go type and ordinary Go reference semantics.
type Step struct {
	kind  Kind
	name  string
	key   any
	index int
}

// Field selects a visible logical field name, including names outside text syntax.
func Field(name string) Step {
	field := Step{kind: FieldKind, name: name}
	return field
}

// Key retains the exact Go map-key type and ordinary reference semantics.
func Key(key any) Step {
	step := Step{kind: KeyKind, key: key}
	return step
}

// Index selects an existing slice or array element; it does not permit growth.
func Index(index int) Step {
	step := Step{kind: IndexKind, index: index}
	return step
}

// Deref selects the value inside one pointer or interface, including at a terminal.
func Deref() Step {
	deref := Step{kind: DerefKind}
	return deref
}

// Kind identifies which of Name, Key or Index describes the step.
func (s Step) Kind() Kind { return s.kind }

// Name returns the field name for FieldKind, or an empty string otherwise.
func (s Step) Name() string { return s.name }

// Key returns the typed map key for KeyKind, or nil otherwise.
func (s Step) Key() any { return s.key }

// Index returns the index for IndexKind, or zero otherwise.
func (s Step) Index() int { return s.index }

// Path is immutable. Its zero value selects the root. Paths do not compare with
// ==; compare their Steps.
type Path struct {
	_    [0]func() // == would compare which path this was made from
	last *link
}

// link is a path's step and the path it extends. Paths share the links they
// have in common, so extending one costs the same at any length: a walk extends
// the path of each value by one step for each value inside it.
type link struct {
	parent *link
	step   Step
	length int
}

// Of copies the steps into a path. Map keys retain their own reference semantics.
func Of(steps ...Step) Path {
	path := Path{}.Append(steps...)
	return path
}

// Len returns the number of explicit steps; the root path has length zero.
func (p Path) Len() int {
	if p.last == nil {
		return 0
	}
	return p.last.length
}

// Steps returns a detached slice; modifying it does not change the path.
func (p Path) Steps() []Step {
	if p.last == nil {
		return nil
	}
	steps := make([]Step, p.last.length)
	for at := p.last; at != nil; at = at.parent {
		steps[at.length-1] = at.step
	}
	return steps
}

// Append returns a new path without changing p. Its cost is that of the added
// steps, whatever p's length.
func (p Path) Append(steps ...Step) Path {
	links := make([]link, len(steps))
	for i, step := range steps {
		links[i].step = step
	}
	path := p.extend(links)
	return path
}

// extend links the steps of links after p. It takes links over.
func (p Path) extend(links []link) Path {
	length := p.Len()
	for i := range links {
		added := &links[i]
		length++
		added.parent, added.length = p.last, length
		p.last = added
	}
	return p
}

// MarshalText returns the lossless text form, or ErrUnrepresentable for steps
// the grammar cannot retain: a field name that is not a Go identifier, a key
// that is not a plain string (a named string type included), a negative index
// and a Deref. Output longer than MaxTextBytes returns ErrLimit. A caller that
// shows any path, such as the Path of a gowalker Error, falls back to Steps
// for those.
func (p Path) MarshalText() ([]byte, error) {
	var out strings.Builder
	for i, step := range p.Steps() {
		switch step.kind {
		case FieldKind:
			if !identifier(step.name) {
				return nil, ErrUnrepresentable
			}
			if i > 0 {
				out.WriteByte('.')
			}
			out.WriteString(step.name)
		case KeyKind:
			key, ok := step.key.(string)
			if !ok {
				return nil, ErrUnrepresentable
			}
			out.WriteByte('[')
			out.WriteString(strconv.Quote(key))
			out.WriteByte(']')
		case IndexKind:
			if step.index < 0 {
				return nil, ErrUnrepresentable
			}
			out.WriteByte('[')
			out.WriteString(strconv.Itoa(step.index))
			out.WriteByte(']')
		default:
			return nil, ErrUnrepresentable
		}
	}
	outLen := out.Len()
	if outLen > MaxTextBytes {
		return nil, ErrLimit
	}
	text := []byte(out.String())
	return text, nil
}

// Parse accepts fields, quoted string keys, and non-negative indexes, including
// root selectors: Servers["primary.eu"].Ports[0], ["key"].Name, or [0].Name.
// The empty string selects the root. Whitespace outside quoted keys is invalid.
// A field name must be a Go identifier, so a tag name such as log-level or
// id.part has no text form: select it with Of(Field(name)), or by name alone
// with gowalker's Schema.AccessName. Invalid text returns ErrSyntax.
func Parse(text string) (Path, error) {
	if len(text) > MaxTextBytes {
		return Path{}, ErrLimit
	}
	if !utf8.ValidString(text) {
		return Path{}, ErrSyntax
	}
	var links []link
	for i := 0; i < len(text); {
		if text[i] == '[' {
			i++
			if i >= len(text) {
				return Path{}, ErrSyntax
			}
			if text[i] == '"' {
				start := i
				i++
				for i < len(text) && text[i] != '"' {
					if text[i] == '\\' {
						i++
					}
					i++
				}
				if i >= len(text) {
					return Path{}, ErrSyntax
				}
				key, err := strconv.Unquote(text[start : i+1])
				if err != nil {
					return Path{}, ErrSyntax
				}
				links = append(links, link{step: Key(key)})
				i++
			} else {
				start := i
				for i < len(text) && text[i] >= '0' && text[i] <= '9' {
					i++
				}
				index, err := strconv.Atoi(text[start:i])
				if err != nil {
					return Path{}, ErrSyntax
				}
				links = append(links, link{step: Index(index)})
			}
			if i >= len(text) || text[i] != ']' {
				return Path{}, ErrSyntax
			}
			i++
		} else {
			start := i
			for i < len(text) && text[i] != '.' && text[i] != '[' {
				i++
			}
			name := text[start:i]
			if !identifier(name) {
				return Path{}, ErrSyntax
			}
			links = append(links, link{step: Field(name)})
		}
		if i == len(text) {
			break
		}
		switch text[i] {
		case '[':
		case '.':
			i++
			if i == len(text) || text[i] == '[' {
				return Path{}, ErrSyntax
			}
		default:
			return Path{}, ErrSyntax
		}
	}
	path := Path{}.extend(links)
	return path, nil
}

func identifier(name string) bool {
	if name == "" || !utf8.ValidString(name) {
		return false
	}
	for i, r := range name {
		if r != '_' && !unicode.IsLetter(r) && !(i > 0 && unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}
