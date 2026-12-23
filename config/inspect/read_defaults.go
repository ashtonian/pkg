package inspect

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/input"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

type declaredDefaults struct {
	root  *schema.Node
	value reflect.Value
	tree  map[string]any
	// code is the layer t's Defaulters set; nil when they set nothing.
	code map[string]any
}

func (d declaredDefaults) has(path keypath.Path) bool {
	var value any = d.tree
	for _, s := range path {
		if s.Kind != keypath.SegField && s.Kind != keypath.SegKey {
			return false
		}
		m, ok := value.(map[string]any)
		if !ok {
			v := schema.DerefValue(reflect.ValueOf(value))
			matched := v.IsValid() && v.Kind() == reflect.Struct && d.field(d.root, path).IsValid()
			return matched
		}
		value, ok = m[s.Name]
		if !ok {
			return false
		}
	}
	return true
}

// fromCode reports whether the Defaulters' layer sets path, or a key above
// it, so that what path holds is theirs rather than its tag's.
func (d declaredDefaults) fromCode(path keypath.Path) bool {
	var value any = d.code
	if d.code == nil {
		return false
	}
	for _, s := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return true // set whole above path
		}
		if s.Kind != keypath.SegField && s.Kind != keypath.SegKey {
			return false
		}
		value, ok = m[s.Name]
		if !ok {
			return false
		}
	}
	return true
}

func (d declaredDefaults) field(root *schema.Node, path keypath.Path) reflect.Value {
	v := d.value
	for _, s := range path {
		v = schema.DerefValue(v)
		if !v.IsValid() || s.Kind != keypath.SegField || root.Kind != schema.NodeBranch {
			return reflect.Value{}
		}
		f := root.ByKey[s.Name]
		if f == nil {
			return reflect.Value{}
		}
		v, _ = f.Value(v)
		root = f.Node
	}
	return v
}

// readDefaults is t's defaults decoded, without the decode hooks a load may
// add: the tags, what its Defaulters change, and its collections' element
// defaults.
func readDefaults(t reflect.Type) (declaredDefaults, error) {
	t = schema.DerefType(t)
	root, err := schema.Root(t)
	if err != nil {
		return declaredDefaults{}, err
	}
	hook := schema.BuiltinDecodeHook()
	declared, err := defaults.Of(t, root, hook)
	if err != nil {
		return declaredDefaults{}, err
	}
	tree := map[string]any{}
	input.Merge(declared.Tags, tree)
	input.Merge(declared.Code, tree)
	err = defaults.NewElements(hook, false).Fill(t, tree)
	if err != nil {
		return declaredDefaults{}, err
	}
	v, err := decodeDefaultTree(hook, t, root, tree)
	if err != nil {
		err = fmt.Errorf("%w: %w", config.ErrValidation, err)
	}
	out := declaredDefaults{root: root, value: v, tree: tree, code: declared.Code}
	return out, err
}

func decodeDefaultTree(hook mapstructure.DecodeHookFunc, t reflect.Type, root *schema.Node, tree map[string]any) (reflect.Value, error) {
	out := reflect.New(schema.DerefType(t))
	md, err := input.Decode(hook, root, tree, out.Interface())
	if err != nil {
		err = fmt.Errorf("decoding defaults of %s: %w", gowalker.TypeText(t), err)
		return reflect.Value{}, err
	}
	if len(md.Unused) > 0 {
		unknown := &config.UnknownKeysError{Type: t}
		for _, name := range md.Unused {
			unknown.Keys = append(unknown.Keys, config.UnknownKey(input.UnusedKey(root, tree, name)))
		}
		err = fmt.Errorf("defaults of %s: %w: %w", gowalker.TypeText(t), config.ErrSchema, unknown)
		return reflect.Value{}, err
	}
	defaultTree := out.Elem()
	return defaultTree, nil
}

func defaultText(v reflect.Value) (string, bool, error) {
	w := &valueTree{visiting: map[schema.Visit]bool{}}
	n := w.value(v, schema.Site{})
	if w.err != nil {
		return "", false, w.err
	}
	if n.hasRedaction() {
		return "", true, nil
	}
	if n.kind == outScalar {
		text := scalarText(n.scalar)
		return text, false, nil
	}
	b, err := json.Marshal(n.plain())
	s := string(b)
	return s, false, err
}
