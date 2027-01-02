package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Category sentinels. Every error Load returns wraps one of them together with
// its cause, so errors.Is tells the categories apart and errors.As reaches the
// cause. A sentinel's text names its category ("config source") and stands
// before the cause in the error's text; match the sentinel, not the text.
// An ended context is reported as its own error. Codes, HTTP statuses
// and retry classes are the caller's to assign: match a sentinel and map it to
// your own error vocabulary. The reload package adds its own, beside these.
var (
	// ErrValidation reports invalid configuration: a validator rejected the
	// loaded struct, a value could not decode into its field's type, an
	// environment variable named more than one key, a Validate method
	// failed, or a source set a key no field decodes (unless a
	// WithUnknownKeys handler accepts it).
	ErrValidation = cfgerr.ErrValidation
	// ErrFileRead reports a config file that could not be read: a required
	// file that is missing, or any file that exists but cannot be opened or
	// holds more than [WithMaxFileBytes] allows, or a pipe that yielded
	// nothing (see [WithFile]).
	ErrFileRead = errors.New("config file read")
	// ErrFileParse reports a config file its parser (chosen by the file's
	// suffix; see WithFileParser) rejects, as distinct from one that could
	// not be read.
	ErrFileParse = errors.New("config file syntax")
	// ErrSecretProvider reports a failure of the WithSecretPopulator function,
	// or a secret tag that needs one in a load that has none.
	ErrSecretProvider = errors.New("config secret provider")
	// ErrPostLoad reports a WithPostLoad hook that returned an error.
	ErrPostLoad = errors.New("config post-load hook")
	// ErrSource reports a source that failed to load — the defaults, the
	// environment, or a base or override provider, its read returning an
	// error or panicking — as opposed to a file (ErrFileRead, ErrFileParse)
	// or the secret populator (ErrSecretProvider).
	ErrSource = errors.New("config source")
	// ErrSchema reports a config type the package cannot address: a struct
	// key holding a character keys use for structure (".", "[", "]", "*", a
	// backslash, a quote or a control character), two fields with one key, a
	// type that is not a struct where one is required, a value Diff cannot
	// compare (a non-nil func, channel or unsafe pointer), a tag that
	// cannot mean what it says, a validate rule the default validator
	// cannot parse or apply to its field, or a tag key that misspells one
	// config reads (see the package documentation).
	ErrSchema = cfgerr.ErrSchema
	// ErrKey reports a configuration key that does not parse, or that names
	// no field of the config type.
	ErrKey = cfgerr.ErrKey
	// ErrOption reports a reloader option that cannot be honoured: an
	// applier with no name, Apply or prefix, registered twice, listing a
	// prefix twice or as specific as another applier's; an applier or
	// success callback for another config type; a file watch with no file to
	// watch; a reload timeout or retry wait it cannot keep; a nil callback or
	// Loader; or a Loaded that is nil or that no Loader returned. It fails
	// construction, before the first load. A load fails with it, before reading
	// any source, for a [WithMaxFileBytes] below one, or a nil provider, entries
	// function, decode hook or post-load hook.
	ErrOption = errors.New("invalid configuration option")
)

// Validatable is a config, or a part of one, with rules no tag can state:
// which keys go together, which settings exclude each other.
//
//	func (p *Pool) Validate() error {
//		if p.MinConns > p.MaxConns {
//			err := errors.New("min_conns exceeds max_conns")
//			return err
//		}
//		return nil
//	}
//
// Load calls Validate on everything in the config that has it, after the
// validator passes and on the config the post-load hooks produced: *T, its
// sections, the entries of its maps and lists, and values of named types. A
// Validate runs after those of what its value holds, and only when they all
// passed, so it can rely on them; the others still run, and the load fails
// with every error. An error's text is in the load's message after the key of
// what returned it ("db.pool: min_conns exceeds max_conns"), and *T's own on
// its own: name keys from the value down, and keep values out of it. The load
// fails with [ErrValidation] and keeps each error as a cause.
//
// An embedded struct with no key of its own is named by the key of the struct
// that embeds it. Its Validate runs even when that struct declares its own,
// which need not call it. Go promotes it too, so where the enclosing struct
// declares none it runs twice. A nil section, a config:"-" field and what an
// interface holds are not validated.
//
// Validate must not change the config (normalize in a [WithPostLoad] hook) and
// does no I/O. [WithSkipValidation] skips it; a [WithValidator] validator does
// not replace it.
type Validatable interface {
	Validate() error
}

// DecodeError is one value its field cannot hold. A load whose input does not
// decode fails with one for each such value, under [ErrValidation], and
// errors.As reaches the first.
//
// Key is the value's key as diagnostics may show it: cut short where the keys
// of a sensitive map, list or interface begin. Type is the type of the field,
// entry or element there. Err says what is wrong with the value. A type's own
// UnmarshalText or UnmarshalMapstructure, or a [WithDecodeHook] hook, may have
// returned it, and errors.Is and errors.As reach that error. For a field that
// is sensitive, or could hold a sensitive value, such an error is dropped and
// Err names the type only.
type DecodeError = input.DecodeError

// UnknownKeysError reports the input a load's sources gave that no field
// reads (see [WithUnknownKeys]). A load fails with it, wrapped together with
// [ErrValidation], when no handler accepts the unknown keys and variables;
// errors.As reaches it, so a caller can report the keys in its own words.
type UnknownKeysError struct {
	// Type is the config type that was loaded.
	Type reflect.Type `json:"-"`
	// Keys are the keys no field decodes, sorted by Key.
	Keys []UnknownKey `json:"keys,omitempty"`
	// Variables are the environment variables under a WithEnvPrefixes prefix
	// that name no key under any of them, sorted by Key, which holds the
	// variable's name. An empty variable is not set, and never one of them.
	Variables []UnknownKey `json:"variables,omitempty"`
}

// UnknownKey is one key no field decodes, or one variable that names no key.
type UnknownKey struct {
	// Key names it, or the enclosing sensitive container when its contents
	// must be withheld: in the package's key grammar for a key (server.prot,
	// items[0].prot, server["a.b"] or ["a.b"] for a source key no field's
	// key could spell), by its name for a variable (APP_SERVER_PROT). A
	// source key the tree holds in two readings is named by the nearest key
	// holding it, and at the root by $, the root's name, which is no key.
	Key string `json:"key"`
	// Suggestion is what Key most likely misspells, or "" when nothing is
	// close: the field of the same struct fewest edits away (server.port), or
	// the variable of a field (APP_SERVER_PORT).
	Suggestion string `json:"suggestion,omitempty"`
	// Hint is how to set what Key was meant to, when Key misspells nothing:
	// for APP_ITEMS_0_PORT, which no field could read, that the list of
	// structs items takes one JSON value from APP_ITEMS. It is "" otherwise.
	Hint string `json:"hint,omitempty"`
}

// unknownKeys is found, as a source's keys are walked, in the public type.
func unknownKeys(found []input.UnknownKey) []UnknownKey {
	var keys []UnknownKey
	for _, k := range found {
		keys = append(keys, UnknownKey(k))
	}
	return keys
}

func (e *UnknownKeysError) clone() *UnknownKeysError {
	if e == nil {
		return nil
	}
	unknownKeysError := &UnknownKeysError{Type: e.Type, Keys: slices.Clone(e.Keys), Variables: slices.Clone(e.Variables)}
	return unknownKeysError
}

func (e *UnknownKeysError) Error() string {
	var b strings.Builder
	if len(e.Keys) > 0 {
		fmt.Fprintf(&b, "keys no field of %s decodes: ", gowalker.TypeText(e.Type))
		writeUnknown(&b, e.Keys)
	}
	if len(e.Variables) > 0 {
		bLen := b.Len()
		if bLen > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "environment variables no field of %s reads: ", gowalker.TypeText(e.Type))
		writeUnknown(&b, e.Variables)
	}
	msg := b.String()
	return msg
}

func writeUnknown(b *strings.Builder, keys []UnknownKey) {
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k.Key)
		if k.Suggestion != "" {
			fmt.Fprintf(b, " (did you mean %s?)", k.Suggestion)
		}
		if k.Hint != "" {
			fmt.Fprintf(b, " (%s)", k.Hint)
		}
	}
}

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

// Problem is an error as data, for a status endpoint or a stats snapshot: its
// category and its message.
type Problem struct {
	// Kind is the error's category: one of the Kind* constants.
	Kind string `json:"kind"`
	// Message is the error's text. The package's own text quotes no value
	// meant for a sensitive field; text from your providers, secret
	// populator, hooks and validator is yours, as written.
	Message string `json:"message"`
}

// Problem kinds: the category sentinel an error wraps.
const (
	KindApply          = "apply"           // ErrApply
	KindTimeout        = "timeout"         // reload.ErrTimeout
	KindValidation     = "validation"      // ErrValidation
	KindFileRead       = "file_read"       // ErrFileRead
	KindFileParse      = "file_parse"      // ErrFileParse
	KindSource         = "source"          // ErrSource
	KindSecretProvider = "secret_provider" // ErrSecretProvider
	KindPostLoad       = "post_load"       // ErrPostLoad
	KindSchema         = "schema"          // ErrSchema
	KindKey            = "key"             // ErrKey
	KindOption         = "option"          // ErrOption
	// KindUnknown is any other error: an ended context, a reloader that is
	// stopped or busy, and the own error of the load given to reload.NewFunc.
	// Match those with errors.Is.
	KindUnknown = "unknown"
)

// Diagnose returns err as a [Problem]: the category of the sentinel it wraps
// and its message. A reload's error is categorized by what failed beneath
// reload.ErrFailed, a reload.ApplyError is KindApply whatever its causes
// wrap, and a reload.ErrTimeout is KindTimeout whichever source it names. A
// nil error has no problem.
func Diagnose(err error) *Problem {
	if err == nil {
		return nil
	}
	kind := KindUnknown
	for _, c := range []struct {
		sentinel error
		kind     string
	}{
		{cfgerr.ErrApply, KindApply},
		{cfgerr.ErrTimeout, KindTimeout},
		{ErrValidation, KindValidation},
		{ErrFileParse, KindFileParse},
		{ErrFileRead, KindFileRead},
		{ErrSource, KindSource},
		{ErrSecretProvider, KindSecretProvider},
		{ErrPostLoad, KindPostLoad},
		{ErrSchema, KindSchema},
		{ErrKey, KindKey},
		{ErrOption, KindOption},
	} {
		if errors.Is(err, c.sentinel) {
			kind = c.kind
			break
		}
	}
	diagnose := &Problem{Kind: kind, Message: err.Error()}
	return diagnose
}
