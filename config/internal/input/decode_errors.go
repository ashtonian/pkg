package input

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// decodeErrors rewrites a decode failure so it names keys in this package's
// grammar and no value of a sensitive field reaches its text. mapstructure's
// own errors never quote a value, but a text decoder's do (time.Parse quotes
// its input, so does a netip parse), and a custom TextUnmarshaler,
// UnmarshalMapstructure or decode hook may print anything — a whole nested
// decode's errors included — and a value meant for a sensitive field is often
// a credential pasted into the wrong place. A failure is withheld when its
// field is sensitive, as inspect.PrintRedacted judges it, or when the field's type
// could hold a sensitive value anywhere beneath it: it is replaced by one
// naming the key and its type only, its original error dropped from the
// chain. When the failure is over the kind of the value given, it names that
// kind too (see kindMismatch). A failure whose location cannot be read
// exactly from the decoder's name is withheld as well. Every other failure
// keeps its message under its translated key, and errors.As still reaches
// its *mapstructure.DecodeError.
// tree is the merged source tree that was decoded.
func decodeErrors(root *schema.Node, tree any, err error) error {
	out, _ := withhold(root, tree, err)
	return out
}

// decodeFailure is a mapstructure DecodeError named by its key in this
// package's grammar; errors.As still reaches the original.
type decodeFailure struct {
	key string
	err *mapstructure.DecodeError
}

func (e *decodeFailure) Error() string {
	msg := fmt.Sprintf("'%s' %s", e.key, e.err.Unwrap())
	return msg
}
func (e *decodeFailure) Unwrap() error { return e.err }

// kindMismatch is what a failure over a number or bool given to a field of
// another kind says without its value, so that whoever set a password of
// digits is told to quote it. ok is false for any other failure.
func kindMismatch(cause error) (text string, ok bool) {
	scalar, isScalar := cause.(*schema.ScalarError) //nolint:errorlint // only the decoder's immediate error is about this field; a wrapped one may be a nested decode's
	if !isScalar {
		return "", false
	}
	text, ok = scalar.Withheld()
	return text, ok
}

// withhold returns e with every failure renamed or replaced, and whether it
// changed any. A wrapper around a changed failure is rebuilt with its own
// text, when that text can be told apart from what it wraps.
func withhold(root *schema.Node, tree any, e error) (error, bool) {
	switch u := e.(type) {
	case *mapstructure.DecodeError:
		err := nameFailure(root, tree, u)
		hint := jsonHint(root, tree, u)
		if hint != "" {
			err = fmt.Errorf("%w; %s", err, hint)
		}
		return err, true
	case interface{ Unwrap() []error }:
		inner := u.Unwrap()
		out := make([]error, len(inner))
		changed := false
		for i, ie := range inner {
			var c bool
			out[i], c = withhold(root, tree, ie)
			changed = changed || c
		}
		if !changed {
			return e, false
		}
		err := errors.Join(out...)
		return err, true
	case interface{ Unwrap() error }:
		inner := u.Unwrap()
		redacted, changed := withhold(root, tree, inner)
		if !changed {
			return e, false
		}
		prefix, ok := strings.CutSuffix(e.Error(), inner.Error())
		if !ok {
			prefix = "" // the wrapper's own text is interleaved with what it wraps
		}
		err := fmt.Errorf("%s%w", prefix, redacted)
		return err, true
	}
	return e, false
}

// nameFailure is u, one failure of decoding tree, under its key and with no
// value of a sensitive field in it (see decodeErrors).
func nameFailure(root *schema.Node, tree any, u *mapstructure.DecodeError) error {
	p, _, used, exact := TreeKey(root, tree, u.Name())
	safe := schema.DiagnosticPath(root, p)
	if len(safe) < len(p) {
		err := fmt.Errorf("'%s' cannot be decoded (sensitive contents are not shown)", safe.OrRoot())
		return err
	}
	c, n, err := root.WalkTo(schema.Cursor{}, p)
	matched := !exact && err == nil && n.Kind == schema.NodeLeaf && n.Type.Kind() == reflect.Map && strings.HasPrefix(u.Name()[used:], "[")
	if matched {
		// A map whose keys have no text (see schema.KeyCodec) decodes whole,
		// so the decoder's name for the entry that failed, written as
		// the source keyed it, is no key of this package's.
		err = fmt.Errorf("'%s' cannot be decoded into %s: an entry's key or value does not decode into the map's key or element type (entries are not shown)", p.OrRoot(), gowalker.TypeText(n.Type))
		return err
	}
	if !exact || err != nil {
		err = fmt.Errorf("'%s' (exact location unavailable) cannot be decoded (the value may be sensitive and is not shown)", p.OrRoot())
		return err
	}
	key := p.OrRoot()
	// Only the decoder's immediate error is safe to describe. A wrapper
	// may add the source value to its message.
	cause := u.Unwrap()
	unconvertible, ok := cause.(*mapstructure.UnconvertibleTypeError)
	if ok {
		// mapstructure prints both types whole, an unnamed struct's tags
		// included.
		expected, given := unconvertible.Expected.Type(), reflect.TypeOf(unconvertible.Value)
		matched = gowalker.TypeText(expected) != fmt.Sprint(expected) || gowalker.TypeText(given) != fmt.Sprint(given)
		if matched {
			err = fmt.Errorf("'%s' expected type '%s', got unconvertible type '%s'", key, gowalker.TypeText(expected), gowalker.TypeText(given))
			return err
		}
		err = &decodeFailure{key: key, err: u} // names the expected and the given type, never the value
		return err
	}
	// A struct field's name covers a value given to the struct itself: a
	// scalar where an Auth block belongs may be the credential.
	named := n.Kind == schema.NodeBranch && len(p) > 0 && p[len(p)-1].Kind == keypath.SegField && schema.IsSensitiveName(p[len(p)-1].Name) &&
		c.Owner.Tag.Get("sensitive") != "false"
	sensitive := c.Sensitive() || named
	mismatch, isMismatch := kindMismatch(cause)
	switch {
	case sensitive && isMismatch:
		err = fmt.Errorf("'%s' %s (the value is sensitive and not shown)", key, mismatch)
		return err
	case sensitive:
		err = fmt.Errorf("'%s' cannot be decoded into %s (the value is sensitive and not shown)", key, gowalker.TypeText(n.Type))
		return err
	case schema.MayHoldSensitive(n.Type, map[reflect.Type]bool{}):
		err = fmt.Errorf("'%s' cannot be decoded into %s (it may hold a sensitive value, so the value is not shown)", key, gowalker.TypeText(n.Type))
		return err
	}
	err = &decodeFailure{key: key, err: u}
	return err
}

// jsonHint is how the text that failed as u sets its field, when it was set
// for a struct, or a list or map of them, and the field's strings are not
// JSON; otherwise "". A list's text is split at its commas before it fails,
// into elements the source never wrote, so the first one's failure speaks
// for the text. A key inside a sensitive container is left out.
func jsonHint(root *schema.Node, tree any, u *mapstructure.DecodeError) string {
	if !refusesText(u) {
		return ""
	}
	p, at, _, exact := TreeKey(root, tree, u.Name())
	if !exact || len(p) == 0 {
		return ""
	}
	first := p[len(p)-1] == keypath.Segment{Kind: keypath.SegIndex}
	if first {
		p = p[:len(p)-1]
		at = treeAt(tree, p)
	}
	_, isText := schema.StringValue(reflect.ValueOf(at))
	if !isText || len(p) == 0 || p[len(p)-1].Kind != keypath.SegField {
		return ""
	}
	c, n, err := root.WalkTo(schema.Cursor{}, p)
	if err != nil || schema.JsonFormat(c.Owner.Tag) {
		return ""
	}
	hint := schema.JSONHint(n)
	named := len(schema.DiagnosticPath(root, p)) == len(p)
	if hint == "" || !named {
		return hint
	}
	hint = p.String() + ": " + hint
	return hint
}

// refusesText reports whether u is the decoder's own refusal of a string
// bound for a struct or a map. A decode hook that reads text for the type
// fails with an error of its own, which already says what is wrong with it.
// mapstructure gives the struct's refusal no type, so its text tells it.
func refusesText(u *mapstructure.DecodeError) bool {
	cause := u.Unwrap()
	_, ok := cause.(*mapstructure.UnconvertibleTypeError) //nolint:errorlint // a hook's error may wrap one, and is not the decoder's
	refused := ok || cause.Error() == `expected a map or struct, got "string"`
	return refused
}
