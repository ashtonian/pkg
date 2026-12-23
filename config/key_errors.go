package config

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// KeyError distinguishes an unknown key (Unknown, ErrKey) from a known key
// that cannot be set as written or holds an invalid value (ErrValidation).
// Two refusals of what is no key naming one value are Unknown too, and
// their messages say which they are: a key holding [*] where one naming a
// single value is required (key vault[*] is not concrete), and text that
// does not parse as a key (key "pool[x]" does not parse: …).
// Key is the key as diagnostics may show it: cut short where the keys of a
// sensitive map, list or interface, or those a sensitive remain field
// collects, begin; for text that does not parse, the text redacted (see
// RedactText), which the message quotes, saying why only when redacting
// left it as it was.
// Error, and Err's own text, name keys as Key does and never a value; a
// reason that would name what Key withholds is not shown. Err keeps a
// decoder's or validator's cause for trusted diagnostics, and the errors
// beneath it, a validator's own among them, may name the whole key and hold
// the value.
type KeyError struct {
	Key     string `json:"key"`
	Unknown bool   `json:"unknown,omitempty"`
	Err     error  `json:"-"`
	// suggestion is the key an unknown one most likely misspells.
	suggestion string
	// form is what Key is when it is no key naming one value.
	form keyForm
	// reason is what Error says of Key beyond its category, set where the
	// KeyError is made: why Key is no key naming one value, or why a known
	// key cannot be set as written.
	reason string
}

// keyForm is the shape of a refused key's text: a key naming one value,
// whether or not config reads it, or text naming no one value.
type keyForm uint8

const (
	formConcrete keyForm = iota // a key naming one value
	formPattern                 // a key holding [*] (see schema.NotConcrete)
	formUnparsed                // text that does not parse as a key (see unparsedKeyError)
)

func (e *KeyError) Error() string {
	switch {
	case e.form == formUnparsed:
		msg := fmt.Sprintf("config: key %q %s", e.Key, e.reason)
		return msg
	case e.form == formPattern:
		msg := fmt.Sprintf("config: key %s %s", e.Key, e.reason)
		return msg
	case e.Unknown:
		msg := fmt.Sprintf("config: unknown key %s", e.Key)
		return msg
	case e.reason != "":
		msg := fmt.Sprintf("config: key %s: %s", e.Key, e.reason)
		return msg
	}
	msg := fmt.Sprintf("config: invalid value for key %s", e.Key)
	return msg
}

func (e *KeyError) Unwrap() error { return e.Err }

func (e *KeyError) Is(target error) bool {
	ok := target == ErrKey && e.Unknown || target == ErrValidation && !e.Unknown
	return ok
}

// namesNothing reports whether e is an unknown key: one naming one value,
// though not one config reads.
func (e *KeyError) namesNothing() bool {
	namesNothing := e.Unknown && e.form == formConcrete
	return namesNothing
}

// A *KeyError is made only here: newKeyError for a key that parses,
// unparsedKeyError for one that does not, unknownKeyError for a key a walk
// found inside a value. Each words Err as it words Key.

// newKeyError is the *KeyError for key: Key is key as diagnostics may show
// it (see shownKey), and a schema.KeyFault cause becomes the schema.KeyProblem it words
// the same way, its reason withheld when it names a key within sensitive
// contents. Any other cause is a decoder's or validator's, which this
// package words that way where it wraps it (see withhold and
// validate.RuleViolation); Err keeps it whole.
func newKeyError(root *schema.Node, key keypath.Path, unknown bool, cause error) *KeyError {
	shown := shownPath(root, key)
	ke := &KeyError{Key: shown.OrRoot(), Unknown: unknown, Err: cause}
	var f *schema.KeyFault
	if !errors.As(cause, &f) {
		return ke
	}
	problem := &schema.KeyProblem{Unknown: f.Unknown, Key: ke.Key, Reason: f.Reason()}
	if f.NamesWithheld(root) {
		problem.Reason = withheldReason
	}
	ke.Err = problem
	switch {
	case f.Pattern && shown.IsPattern():
		ke.form, ke.reason = formPattern, "is not concrete"
	case f.Pattern:
		ke.form, ke.reason = formPattern, "holds [*] within its sensitive contents, so it is not concrete"
	case !f.Unknown:
		ke.reason = problem.Reason
	}
	if f.Suggestion != nil && !schema.Withholds(root, f.Suggestion) {
		ke.suggestion = f.Suggestion.String()
	}
	return ke
}

// withheldReason stands in for a reason naming a key within sensitive
// contents. Only a key within them can have one, so Key names where they
// begin.
const withheldReason = "the reason names sensitive contents, which are not shown"

// unparsedKeyError is the *KeyError for key, which does not parse (err, a
// *keypath.SyntaxError): Key is key redacted. Its reason quotes parts of key, so
// when redacting changed key, the message and Err drop it.
func unparsedKeyError(key string, err error) *KeyError {
	shown := redact.Text(key)
	ke := &KeyError{Key: shown, Unknown: true, Err: err, form: formUnparsed, reason: "does not parse"}
	var syntax *keypath.SyntaxError
	switch {
	case shown != key:
		ke.Err = &schema.KeyProblem{Unknown: true, Key: strconv.Quote(shown), Reason: "it does not parse, and the reason quotes it, so it is not shown"}
	case errors.As(err, &syntax):
		ke.reason += ": " + syntax.Reason
	}
	return ke
}

// unknownKeyError is the *KeyError for u, a key inside a value that no
// field reads, which the walk that found it named as diagnostics may show it
// (see input.KeyWalk and input.UnusedKey).
func unknownKeyError(u UnknownKey) *KeyError {
	ke := &KeyError{Key: u.Key, Unknown: true, Err: &schema.KeyProblem{Unknown: true, Key: u.Key, Reason: "no field reads it"}, suggestion: u.Suggestion}
	return ke
}

// shownKey is key as diagnostics may show it, the root as $.
func shownKey(root *schema.Node, key keypath.Path) string {
	orRoot := shownPath(root, key).OrRoot()
	return orRoot
}

// shownPath is key as diagnostics may show it (see schema.DiagnosticPath), and a
// [*] where they cut it short: [*] names no key the input holds.
func shownPath(root *schema.Node, key keypath.Path) keypath.Path {
	shown := schema.DiagnosticPath(root, key)
	if len(shown) < len(key) && key[len(shown)].Kind == keypath.SegAny {
		shown = key[:len(shown)+1]
	}
	return shown
}

// refuse is the fault of a key that cannot be set as written.
func refuse(format string, args ...schema.FaultArg) *schema.KeyFault {
	fault := &schema.KeyFault{Format: format, Args: args}
	return fault
}
