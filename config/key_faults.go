package config

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config/internal/keypath"
)

// keyFault is why config reads nothing at a key (ErrKey) or cannot set it
// as written (ErrValidation), not yet worded for a *KeyError: every key its
// reason names is an argument, never text. Its own Error writes them as
// given, for a caller that gave the key (FieldFor); newKeyError writes it as
// diagnostics may show it.
type keyFault struct {
	unknown bool         // ErrKey, not ErrValidation (see keySentinel)
	key     keypath.Path // the key an ErrKey fault's Error names
	format  string       // the reason, a verb for each of args
	args    []faultArg
	// suggestion is the key an unknown field most likely misspells.
	suggestion keypath.Path
	pattern    bool // the key holds [*] where it must name one value
}

func (f *keyFault) Error() string {
	if f.unknown {
		msg := fmt.Sprintf("%s %s: %s", ErrKey, f.key.OrRoot(), f.reason())
		return msg
	}
	msg := fmt.Sprintf("%s: %s", ErrValidation, f.reason())
	return msg
}

func (f *keyFault) Unwrap() error {
	err := keySentinel(f.unknown)
	return err
}

func (f *keyFault) reason() string {
	texts := make([]any, len(f.args))
	for i, a := range f.args {
		texts[i] = a.FaultText()
	}
	reason := fmt.Sprintf(f.format, texts...)
	return reason
}

// namesWithheld reports whether f's reason names a key diagnostics cut
// short.
func (f *keyFault) namesWithheld(schema *schemaNode) bool {
	for _, a := range f.args {
		key, ok := a.FaultKey()
		if ok && withholds(schema, key) {
			return true
		}
	}
	return false
}

// notRead is the fault of key, which config reads nothing at.
func notRead(key keypath.Path, format string, args ...faultArg) *keyFault {
	fault := &keyFault{unknown: true, key: key, format: format, args: args}
	return fault
}

// notConcrete is the fault of key, which holds [*] where it must name one
// value: an unknown key, which its KeyError's message tells apart.
func notConcrete(key keypath.Path) *keyFault {
	f := notRead(key, "key must be concrete")
	f.pattern = true
	return f
}

// keySentinel is the category of a refused key: ErrKey when config reads
// nothing at it, ErrValidation when it cannot be set as written.
func keySentinel(unknown bool) error {
	if unknown {
		return ErrKey
	}
	return ErrValidation
}

// faultArg is what a keyFault's reason may name: a key (keypath.Path), the field
// a key names (fieldName), a type (typeText), a number of elements
// (elementCount), or text already worded as diagnostics may show it
// (shownText). Nothing else is one, so input reaches a reason only as a key
// newKeyError can check.
type faultArg interface {
	FaultText() string
	FaultKey() (keypath.Path, bool) // the key it names, if any
}

// fieldName names the field its key ends in, quoted.
type fieldName keypath.Path

func (f fieldName) FaultText() string {
	faultText := strconv.Quote(f[len(f)-1].Name)
	return faultText
}

func (f fieldName) FaultKey() (keypath.Path, bool) {
	path := keypath.Path(f)
	return path, true
}

// typeText names a type as gowalker writes it.
type typeText struct{ t reflect.Type }

func (t typeText) FaultText() string {
	faultText := gowalker.TypeText(t.t)
	return faultText
}

func (typeText) FaultKey() (keypath.Path, bool) { return nil, false }

type elementCount int

func (n elementCount) FaultText() string {
	faultText := strconv.Itoa(int(n))
	return faultText
}

func (elementCount) FaultKey() (keypath.Path, bool) { return nil, false }

// shownText is text already worded as diagnostics may show it: a fixed
// word, or the keys a key walk lists (see keyWalk).
type shownText string

func (s shownText) FaultText() string {
	faultText := string(s)
	return faultText
}

func (shownText) FaultKey() (keypath.Path, bool) { return nil, false }

// keyProblem is a keyFault as newKeyError words it: text only, every key in
// it as diagnostics may show it.
type keyProblem struct {
	unknown bool   // ErrKey, not ErrValidation (see keySentinel)
	key     string // the key an ErrKey problem names
	reason  string
}

func (p *keyProblem) Error() string {
	if p.unknown {
		msg := fmt.Sprintf("%s %s: %s", ErrKey, p.key, p.reason)
		return msg
	}
	msg := fmt.Sprintf("%s: %s", ErrValidation, p.reason)
	return msg
}

func (p *keyProblem) Unwrap() error {
	err := keySentinel(p.unknown)
	return err
}

// withholds reports whether diagnostics cut key short.
func withholds(schema *schemaNode, key keypath.Path) bool {
	ok := len(diagnosticPath(schema, key)) < len(key)
	return ok
}

// diagnosticPath is p as a diagnostic may show it: cut where a sensitive
// value's keys begin (schemaNode.withholdsBeneath), since they can be
// credentials as well as its values.
func diagnosticPath(root *schemaNode, p keypath.Path) keypath.Path {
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
		c, n, err = n.walkTo(c, keypath.Path{s})
		if err != nil {
			break
		}
	}
	return p
}
