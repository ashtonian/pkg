package input

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// describe is f, a failure of decoding tree, with no value of a sensitive
// field in it. The decoder's own causes quote a number or a bool at most, but
// a text decoder's may quote its input (time.Parse does, and so does a netip
// parse), and a TextUnmarshaler, an UnmarshalMapstructure or a decode hook may
// print anything, a whole nested decode's errors included. A value meant for a
// sensitive field is often a credential pasted into the wrong place. So a
// cause is withheld when its field is sensitive, as inspect.PrintRedacted
// judges it, or when the field's type could hold a sensitive value anywhere
// beneath it: an error naming the type takes its place, and nothing unwraps to
// it. One over the kind of the value given still says which kind that was.
func describe(root *schema.Node, tree any, f decode.Failure) *DecodeError {
	shown := schema.DiagnosticPath(root, f.At)
	c, n, err := root.WalkTo(schema.Cursor{}, shown)
	e := &DecodeError{Key: shown.OrRoot()}
	if err == nil {
		e.Type = n.Type
	}
	switch {
	case len(shown) < len(f.At):
		e.Err = withheld("cannot be decoded (sensitive contents are not shown)")
	case err != nil:
		e.Err = withheld("cannot be decoded (the value may be sensitive and is not shown)")
	case f.Inside:
		e.Err = withheld("cannot be decoded into %s: %s", gowalker.TypeText(n.Type), insideText(n.Type))
	default:
		e.Err = shownCause(c, n, f)
	}
	hint := jsonHint(root, tree, f)
	if hint != "" {
		e.Err = fmt.Errorf("%w; %s", e.Err, hint)
	}
	return e
}

func withheld(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	return err
}

// insideText is what fails inside a value of type t, which no key names
// anything in. What its source calls it is not shown: the text may be the
// source's own.
func insideText(t reflect.Type) string {
	kind := t.Kind()
	switch kind {
	case reflect.Map:
		return "an entry's key or value does not decode into the map's key or element type (entries are not shown)"
	case reflect.Struct:
		return "a field's value does not decode into the field's type (fields are not shown)"
	}
	return "an element does not decode into the element type (elements are not shown)"
}

// shownCause is f's cause as a message may show it, f at c and node n.
func shownCause(c schema.Cursor, n *schema.Node, f decode.Failure) error {
	if !f.Foreign {
		_, namesTypesOnly := f.Cause.(*decode.TypeError) //nolint:errorlint // the decoder's own cause, which wraps nothing
		if namesTypesOnly {
			return f.Cause
		}
	}
	typeText := gowalker.TypeText(n.Type)
	kind, hasKind := kindMismatch(f.Cause)
	sensitive := c.Sensitive() || namedSensitive(c, n, f.At)
	switch {
	case sensitive && hasKind:
		err := withheld("%s (the value is sensitive and not shown)", kind)
		return err
	case sensitive:
		err := withheld("cannot be decoded into %s (the value is sensitive and not shown)", typeText)
		return err
	case schema.MayHoldSensitive(n.Type, map[reflect.Type]bool{}):
		err := withheld("cannot be decoded into %s (it may hold a sensitive value, so the value is not shown)", typeText)
		return err
	}
	return f.Cause
}

// namedSensitive reports a struct's field at, named like a credential. The
// name covers a value given to the struct itself: a scalar where an Auth block
// belongs may be the credential.
func namedSensitive(c schema.Cursor, n *schema.Node, at keypath.Path) bool {
	if n.Kind != schema.NodeBranch || len(at) == 0 {
		return false
	}
	last := at[len(at)-1]
	ok := last.Kind == keypath.SegField && schema.IsSensitiveName(last.Name) && c.Owner.Tag.Get("sensitive") != "false"
	return ok
}

// kindMismatch is what a failure over a number or bool given to a field of
// another kind says without its value, so that whoever set a password of
// digits is told to quote it. ok is false for any other failure.
func kindMismatch(cause error) (text string, ok bool) {
	scalar, isScalar := cause.(*decode.ScalarError) //nolint:errorlint // only the decoder's immediate error is about this field; a wrapped one may be a nested decode's
	if !isScalar {
		return "", false
	}
	text, ok = scalar.Withheld()
	return text, ok
}

// jsonHint is how the text that failed as f sets its field, when it was set
// for a struct, or a list or map of them, and the field's strings are not
// JSON; otherwise "". A list's text is split at its commas before it fails,
// into elements the source never wrote, so the first one's failure speaks
// for the text. A key inside a sensitive container is left out.
func jsonHint(root *schema.Node, tree any, f decode.Failure) string {
	p := f.At
	if !refusesText(f) || len(p) == 0 {
		return ""
	}
	first := p[len(p)-1] == keypath.Segment{Kind: keypath.SegIndex}
	if first {
		p = p[:len(p)-1]
	}
	_, isText := schema.StringValue(reflect.ValueOf(treeAt(tree, p)))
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

// refusesText reports the decoder's own refusal of text bound for a struct or
// a map. A decode hook that reads text for the type fails with an error of its
// own, which already says what is wrong with it.
func refusesText(f decode.Failure) bool {
	if f.Foreign || f.Inside {
		return false
	}
	var given reflect.Type
	switch cause := f.Cause.(type) { //nolint:errorlint // the decoder's own cause, which wraps nothing
	case *decode.TypeError:
		given = cause.Given
	case *decode.ShapeError:
		given = cause.Given
	default:
		return false
	}
	ok := given.Kind() == reflect.String
	return ok
}
