package input

import (
	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// Decode decodes tree, keyed as root's fields are, into out through
// hook. The metadata names the keys nothing read; a failure is a
// *DecodeFailures.
func Decode(hook mapstructure.DecodeHookFunc, root *schema.Node, tree map[string]any, out any) (mapstructure.Metadata, error) {
	var md mapstructure.Metadata
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook: hook, WeaklyTypedInput: true,
		Result: out, TagName: schema.TagKey, Metadata: &md,
	})
	if err != nil {
		return md, err
	}
	err = decoder.Decode(tree)
	if err != nil {
		failures := &DecodeFailures{err: decodeErrors(root, tree, err), Each: placeDecodeFailures(root, tree, err)}
		return md, failures
	}
	return md, nil
}

// DecodeFailures is a decode's failure, err as decodeErrors rewrites it,
// with each failure it holds placed at its key, which WithInvalidEntries
// attributes to the entry setting that key. It adds no text, and errors.As
// still reaches what err holds.
type DecodeFailures struct {
	err  error
	Each []PlacedFailure
}

func (e *DecodeFailures) Error() string {
	msg := e.err.Error()
	return msg
}
func (e *DecodeFailures) Unwrap() error { return e.err }

// PlacedFailure is one *mapstructure.DecodeError of a decode: the key
// TreeKey proves from the decoder's name for it, whether that key is all of
// the name, and the error as decodeErrors rewrites it.
type PlacedFailure struct {
	At    keypath.Path
	Exact bool
	Err   error
}

// placeDecodeFailures places every *mapstructure.DecodeError in err, a
// decode of tree.
func placeDecodeFailures(root *schema.Node, tree any, err error) []PlacedFailure {
	var out []PlacedFailure
	var walk func(error)
	walk = func(e error) {
		failure, ok := e.(*mapstructure.DecodeError) //nolint:errorlint // visits every node of the tree; errors.As stops at the first match
		if ok {
			p, _, _, exact := TreeKey(root, tree, failure.Name())
			rewritten, _ := withhold(root, tree, failure)
			out = append(out, PlacedFailure{At: p, Exact: exact, Err: rewritten})
			return
		}
		joined, ok := e.(interface{ Unwrap() []error })
		if ok {
			for _, inner := range joined.Unwrap() {
				walk(inner)
			}
			return
		}
		wrapped, ok := e.(interface{ Unwrap() error })
		if ok {
			walk(wrapped.Unwrap())
		}
	}
	walk(err)
	return out
}
