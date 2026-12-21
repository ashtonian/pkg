package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// Category sentinels. Every error Load returns wraps one of them together with
// its cause, so errors.Is tells the categories apart and errors.As reaches the
// cause. A reload's error wraps ErrReload and, beneath it, the category of
// what failed. A [NewReloaderFunc] loader's own error reaches you as the
// loader returned it, beneath ErrReload on a reload. ErrReloadInProgress,
// ErrReloaderStopped and ErrReloaderRunning stand alone, and an ended context
// is reported as its own error. Codes, HTTP statuses and retry classes are the
// caller's to assign: match a sentinel and map it to your own error
// vocabulary.
var (
	// ErrValidation reports invalid configuration: a validator rejected the
	// loaded struct, a value could not decode into its field's type, a
	// struct a source or SetDefaults set failed to marshal to text, an
	// environment variable named more than one key, a Validate method
	// failed, or a source set a key no field decodes (unless a
	// WithUnknownKeys handler accepts it).
	ErrValidation = errors.New("configuration validation failed")
	// ErrFileRead reports a config file that could not be read: a required
	// file that is missing, or any file that exists but cannot be opened.
	ErrFileRead = errors.New("failed to read configuration file")
	// ErrFileParse reports a config file its parser (chosen by the file's
	// suffix; see WithFileParser) rejects, as distinct from one that could
	// not be read.
	ErrFileParse = errors.New("configuration file could not be parsed")
	// ErrSecretProvider reports a failure of the WithSecretPopulator function.
	ErrSecretProvider = errors.New("secret provider error")
	// ErrPostLoad reports a WithPostLoad hook that returned an error.
	ErrPostLoad = errors.New("configuration post-load hook failed")
	// ErrSource reports a source that failed to load — the defaults, the
	// environment, or a base or override provider — as opposed to a file
	// (ErrFileRead, ErrFileParse) or the secret populator (ErrSecretProvider).
	ErrSource = errors.New("configuration source failed to load")
	// ErrReload wraps every reload that ran the pipeline and failed; the
	// previous config stays live. The failure's own category is wrapped too.
	ErrReload = errors.New("configuration reload failed")
	// ErrApply reports a config some [Applier] did not apply. After a
	// reload the config is published and live, and the appliers that failed
	// are called again on the next one; it does NOT wrap ErrReload, which
	// means the reload published nothing. On a reloader's first load nothing
	// is published and the reloader is not built ([ApplyError].Initial), and
	// the appliers that applied it are to be rolled back. An [ApplyError]
	// carries it, naming the appliers that failed and those that applied.
	ErrApply = errors.New("configuration not fully applied")
	// ErrReloadInProgress reports a manual Reload that found another reload
	// in flight. No pipeline ran and nothing failed, so it does NOT wrap
	// ErrReload: a burst of operator requests must not read as failures.
	ErrReloadInProgress = errors.New("configuration reload already in progress")
	// ErrReloaderStopped reports a call after Stop. It does NOT wrap ErrReload.
	ErrReloaderStopped = errors.New("configuration reloader is stopped")
	// ErrReloaderRunning reports a Run called while another Run of the same
	// Reloader runs. It does NOT wrap ErrReload.
	ErrReloaderRunning = errors.New("configuration reloader is already running")
	// ErrSchema reports a config type the package cannot address: a struct
	// key holding a character keys use for structure (".", "[", "]", "*", a
	// backslash, a quote or a control character), two fields with one key, a
	// type that is not a struct where one is required, a value Diff cannot
	// compare (a non-nil func, channel or unsafe pointer), a tag that
	// cannot mean what it says, a validate rule the default validator
	// cannot parse or apply to its field, or a tag key that misspells one
	// config reads (see the package documentation).
	ErrSchema = errors.New("invalid configuration schema")
	// ErrKey reports a configuration key that does not parse, or that names
	// no field of the config type.
	ErrKey = errors.New("invalid configuration key")
	// ErrOption reports a reloader option that cannot be honoured: an
	// applier with no name, Apply or prefix, registered twice, listing a
	// prefix twice or as specific as another applier's; an applier or
	// success callback for another config type; WithFileWatch with no file
	// to watch; or WithProvenance given to NewReloaderFunc. It fails
	// construction, before the first load.
	ErrOption = errors.New("invalid configuration option")
)

// Validatable is a config with rules no tag can state: which keys go
// together, which settings exclude each other. When *T implements it, Load
// calls Validate after the validator passes, on the config the post-load
// hooks produced; its error fails the load with [ErrValidation] and is kept
// as the cause, its text in the message — keep values out of it. Validate
// must not change the config (normalize in a [WithPostLoad] hook) and does no
// I/O. [WithSkipValidation] skips it; a [WithValidator] validator does not
// replace it.
type Validatable interface {
	Validate() error
}

// validationError carries ErrValidation together with the validator's own
// error, whole: callers errors.As to validator.ValidationErrors for field
// details, or to whatever a WithValidator validator wraps them in.
type validationError struct {
	msg   string
	cause error
}

func (e *validationError) Error() string {
	return e.msg
}

func (e *validationError) Unwrap() []error {
	errs := []error{ErrValidation, e.cause}
	return errs
}

// UnknownKeysError reports the input a load's sources gave that no field
// reads (see [WithUnknownKeys]). A load fails with it, wrapped together with
// [ErrValidation], when sources set unknown keys and no handler accepts them;
// errors.As reaches it, so a caller can report the keys in its own words.
type UnknownKeysError struct {
	// Type is the config type that was loaded.
	Type reflect.Type `json:"-"`
	// Keys are the keys no field decodes, sorted by Key.
	Keys []UnknownKey `json:"keys,omitempty"`
	// Variables are the environment variables under a WithEnvPrefixes prefix
	// that name no key under any of them, sorted by Key, which holds the
	// variable's name.
	// Filled only for a WithUnknownKeys handler: by default they are ignored.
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
	}
}
