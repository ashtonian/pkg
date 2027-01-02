package input

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// Decode sets out, a settable value of root's type, from tree, keyed as
// root's fields are. hook, a caller's, may be nil. It returns the keys no
// field read; a failure is a *DecodeFailures.
func Decode(hook decode.Hook, root *schema.Node, tree map[string]any, out reflect.Value) ([]keypath.Path, error) {
	result := schema.PlanOf(out.Type()).Decode(tree, out, hook)
	if len(result.Failures) == 0 {
		return result.Unused, nil
	}
	failures := &DecodeFailures{Each: make([]PlacedFailure, len(result.Failures))}
	for i, f := range result.Failures {
		failures.Each[i] = PlacedFailure{At: f.At, Exact: !f.Inside, Err: describe(root, tree, f)}
	}
	return result.Unused, failures
}

// DecodeFailures is every value of a tree that did not decode.
type DecodeFailures struct {
	Each []PlacedFailure
}

// PlacedFailure is one value that did not decode: its key, which
// WithInvalidEntries attributes to the entry setting it, and whether the
// value there is what failed, and not one within it that no key names.
type PlacedFailure struct {
	At    keypath.Path
	Exact bool
	Err   *DecodeError
}

func (e *DecodeFailures) Error() string {
	lines := make([]string, len(e.Each))
	for i, f := range e.Each {
		lines[i] = f.Err.Error()
	}
	msg := "decoding failed due to the following error(s):\n\n" + strings.Join(lines, "\n")
	return msg
}

func (e *DecodeFailures) Unwrap() []error {
	errs := make([]error, len(e.Each))
	for i, f := range e.Each {
		errs[i] = f.Err
	}
	return errs
}

// DecodeError is config.DecodeError, which documents it.
type DecodeError struct {
	Key  string
	Type reflect.Type
	Err  error
}

func (e *DecodeError) Error() string {
	msg := fmt.Sprintf("'%s' %s", e.Key, e.Err)
	return msg
}

func (e *DecodeError) Unwrap() error { return e.Err }
