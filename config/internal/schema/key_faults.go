package schema

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/gowalker"
)

// KeyFault is why config reads nothing at a key (ErrKey) or cannot set it
// as written (ErrValidation), not yet worded for a *KeyError: every key its
// reason names is an argument, never text. Its own Error writes them as
// given, for a caller that gave the key (FieldFor); newKeyError writes it as
// diagnostics may show it.
type KeyFault struct {
	Unknown bool         // ErrKey, not ErrValidation (see keySentinel)
	key     keypath.Path // the key an ErrKey fault's Error names
	Format  string       // the reason, a verb for each of args
	Args    []FaultArg
	// Suggestion is the key an unknown field most likely misspells.
	Suggestion keypath.Path
	Pattern    bool // the key holds [*] where it must name one value
}

func (f *KeyFault) Error() string {
	if f.Unknown {
		msg := fmt.Sprintf("%s %s: %s", cfgerr.ErrKey, f.key.OrRoot(), f.Reason())
		return msg
	}
	msg := fmt.Sprintf("%s: %s", cfgerr.ErrValidation, f.Reason())
	return msg
}

func (f *KeyFault) Unwrap() error {
	err := keySentinel(f.Unknown)
	return err
}

func (f *KeyFault) Reason() string {
	texts := make([]any, len(f.Args))
	for i, a := range f.Args {
		texts[i] = a.FaultText()
	}
	reason := fmt.Sprintf(f.Format, texts...)
	return reason
}

// NamesWithheld reports whether f's reason names a key diagnostics cut
// short.
func (f *KeyFault) NamesWithheld(schema *Node) bool {
	for _, a := range f.Args {
		key, ok := a.FaultKey()
		if ok && Withholds(schema, key) {
			return true
		}
	}
	return false
}

// NotRead is the fault of key, which config reads nothing at.
func NotRead(key keypath.Path, format string, args ...FaultArg) *KeyFault {
	fault := &KeyFault{Unknown: true, key: key, Format: format, Args: args}
	return fault
}

// NotConcrete is the fault of key, which holds [*] where it must name one
// value: an unknown key, which its KeyError's message tells apart.
func NotConcrete(key keypath.Path) *KeyFault {
	f := NotRead(key, "key must be concrete")
	f.Pattern = true
	return f
}

// keySentinel is the category of a refused key: ErrKey when config reads
// nothing at it, ErrValidation when it cannot be set as written.
func keySentinel(unknown bool) error {
	if unknown {
		return cfgerr.ErrKey
	}
	return cfgerr.ErrValidation
}

// FaultArg is what a KeyFault's reason may name: a key (keypath.Path), the field
// a key names (fieldName), a type (TypeText), a number of elements
// (elementCount), or text already worded as diagnostics may show it
// (ShownText). Nothing else is one, so input reaches a reason only as a key
// newKeyError can check.
type FaultArg interface {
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

// TypeText names a type as gowalker writes it.
type TypeText struct{ Type reflect.Type }

func (t TypeText) FaultText() string {
	faultText := gowalker.TypeText(t.Type)
	return faultText
}

func (TypeText) FaultKey() (keypath.Path, bool) { return nil, false }

type elementCount int

func (n elementCount) FaultText() string {
	faultText := strconv.Itoa(int(n))
	return faultText
}

func (elementCount) FaultKey() (keypath.Path, bool) { return nil, false }

// ShownText is text already worded as diagnostics may show it: a fixed
// word, or the keys a key walk lists (see input.KeyWalk).
type ShownText string

func (s ShownText) FaultText() string {
	faultText := string(s)
	return faultText
}

func (ShownText) FaultKey() (keypath.Path, bool) { return nil, false }

// KeyProblem is a KeyFault as newKeyError words it: text only, every key in
// it as diagnostics may show it.
type KeyProblem struct {
	Unknown bool   // ErrKey, not ErrValidation (see keySentinel)
	Key     string // the key an ErrKey problem names
	Reason  string
}

func (p *KeyProblem) Error() string {
	if p.Unknown {
		msg := fmt.Sprintf("%s %s: %s", cfgerr.ErrKey, p.Key, p.Reason)
		return msg
	}
	msg := fmt.Sprintf("%s: %s", cfgerr.ErrValidation, p.Reason)
	return msg
}

func (p *KeyProblem) Unwrap() error {
	err := keySentinel(p.Unknown)
	return err
}

// Withholds reports whether diagnostics cut key short.
func Withholds(schema *Node, key keypath.Path) bool {
	ok := len(DiagnosticPath(schema, key)) < len(key)
	return ok
}

// DiagnosticPath is p as a diagnostic may show it: cut where a sensitive
// value's keys begin (Node.withholdsBeneath), since they can be
// credentials as well as its values.
func DiagnosticPath(root *Node, p keypath.Path) keypath.Path {
	if root == nil {
		return p
	}
	c, n := Cursor{}, root
	for i, s := range p {
		if n.withholdsBeneath(c, s) {
			path := p[:i]
			return path
		}
		var err error
		c, n, err = n.WalkTo(c, keypath.Path{s})
		if err != nil {
			break
		}
	}
	return p
}
