package config

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/gowalker"
)

// decodeErrors rewrites a decode failure so it names keys in this package's
// grammar and no value of a sensitive field reaches its text. mapstructure's
// own errors never quote a value, but a text decoder's do (time.Parse quotes
// its input, so does a netip parse), and a custom TextUnmarshaler,
// UnmarshalMapstructure or decode hook may print anything — a whole nested
// decode's errors included — and a value meant for a sensitive field is often
// a credential pasted into the wrong place. A failure is withheld when its
// field is sensitive, as PrintRedacted judges it, or when the field's type
// could hold a sensitive value anywhere beneath it: it is replaced by one
// naming the key and its type only, its original error dropped from the
// chain. A failure whose location cannot be read exactly from the decoder's
// name is withheld too. Every other failure keeps its message under its
// translated key, and errors.As still reaches its *mapstructure.DecodeError.
// tree is the merged source tree that was decoded.
func decodeErrors(root *schemaNode, tree any, err error) error {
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

// withhold returns e with every failure renamed or replaced, and whether it
// changed any. A wrapper around a changed failure is rebuilt with its own
// text, when that text can be told apart from what it wraps.
func withhold(root *schemaNode, tree any, e error) (error, bool) {
	switch u := e.(type) {
	case *mapstructure.DecodeError:
		p, _, used, exact := treeKey(root, tree, u.Name())
		safe := diagnosticPath(root, p)
		if len(safe) < len(p) {
			err := fmt.Errorf("'%s' cannot be decoded (sensitive contents are not shown)", safe.orRoot())
			return err, true
		}
		c, n, err := root.walkTo(cursor{}, p)
		matched := !exact && err == nil && n.kind == nodeLeaf && n.typ.Kind() == reflect.Map && strings.HasPrefix(u.Name()[used:], "[")
		if matched {
			// A map whose keys have no text (see keyCodec) decodes whole,
			// so the decoder's name for the entry that failed, written as
			// the source keyed it, is no key of this package's.
			err = fmt.Errorf("'%s' cannot be decoded into %s: an entry's key or value does not decode into the map's key or element type (entries are not shown)", p.orRoot(), gowalker.TypeText(n.typ))
			return err, true
		}
		if !exact || err != nil {
			err = fmt.Errorf("'%s' (exact location unavailable) cannot be decoded (the value may be sensitive and is not shown)", p.orRoot())
			return err, true
		}
		key := p.orRoot()
		// Only the decoder's immediate error is safe to describe. A wrapper
		// may add the source value to its message.
		cause := u.Unwrap()
		causeType := reflect.TypeOf(cause)
		unconvertibleType := reflect.TypeFor[*mapstructure.UnconvertibleTypeError]()
		if causeType == unconvertibleType {
			unconvertible, _ := errors.AsType[*mapstructure.UnconvertibleTypeError](cause)
			// mapstructure prints both types whole, an unnamed struct's tags
			// included.
			expected, given := unconvertible.Expected.Type(), reflect.TypeOf(unconvertible.Value)
			matched = gowalker.TypeText(expected) != fmt.Sprint(expected) || gowalker.TypeText(given) != fmt.Sprint(given)
			if matched {
				err = fmt.Errorf("'%s' expected type '%s', got unconvertible type '%s'", key, gowalker.TypeText(expected), gowalker.TypeText(given))
				return err, true
			}
			err = &decodeFailure{key: key, err: u} // names the expected and the given type, never the value
			return err, true
		}
		// A struct field's name covers a value given to the struct itself: a
		// scalar where an Auth block belongs may be the credential.
		named := n.kind == nodeBranch && len(p) > 0 && p[len(p)-1].kind == segField && isSensitiveName(p[len(p)-1].name) &&
			c.owner.Tag.Get("sensitive") != "false"
		switch {
		case c.sensitive() || named:
			err = fmt.Errorf("'%s' cannot be decoded into %s (the value is sensitive and not shown)", key, gowalker.TypeText(n.typ))
			return err, true
		case mayHoldSensitive(n.typ, map[reflect.Type]bool{}):
			err = fmt.Errorf("'%s' cannot be decoded into %s (it may hold a sensitive value, so the value is not shown)", key, gowalker.TypeText(n.typ))
			return err, true
		}
		err = &decodeFailure{key: key, err: u}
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

// mayHoldSensitive reports whether a value of type t could hold a sensitive
// value beneath it: a struct field tagged sensitive:"true" or named like a
// credential, or a map or interface, whose keys are only known per value.
// Every exported field counts — of a struct decoded from text as much as of
// any other, and a koanf:",remain" field's map — because a custom decoder
// may fill any of them. A type already being inspected adds nothing.
func mayHoldSensitive(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = derefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	kind := t.Kind()
	switch kind {
	case reflect.Map, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		ok := mayHoldSensitive(t.Elem(), seen)
		return ok
	case reflect.Struct:
		view, err := compileView(t)
		if err != nil {
			return true // diagnostics withhold a value whose structure is invalid
		}
		for _, f := range view.Root().DeclaredFields() {
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			if taggedSensitive(f.Tag) || nameSensitive(f) || mayHoldSensitive(f.Type, seen) {
				return true
			}
		}
	}
	return false
}
