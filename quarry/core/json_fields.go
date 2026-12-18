package core

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/internal/shapes"
)

// JSONFieldsOf walks struct type t (or a pointer to one) as encoding/json
// names its members: gowalker's WithJSONFields under the json tag, with a
// name two fields tie for dropped as encoding/json drops it. These are the
// members a stored document of type t holds. Names come from the json tag
// alone, so a document type is named the same wherever it is stored and
// whatever tags other libraries put on it; a tag reflect cannot read whole
// is refused, as it is on a row. A Field carries its name, type and route,
// of its Tags only FieldNameOptions, and the rules a write holds a member
// to: its constraint tags (Enum, Bounds) and its default, default_on and
// required tags (MemberRules). A rule tag it cannot read is kept as the
// field's CheckMemberRules error, never a failure of the walk, which reads
// stored documents too. StructFieldsOf is the walk with quarry's row rules.
// Each type is walked once.
func JSONFieldsOf(t reflect.Type) (*StructFields, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind != reflect.Struct {
		err := fmt.Errorf("expected struct type, got %s", t.Kind())
		return nil, err
	}
	fields, err := jsonFields.Get(t)
	if err != nil {
		err = shapes.WalkError(t, err)
		return nil, err
	}
	return fields, nil
}

// jsonFields keeps every struct type JSONFieldsOf has walked: types are
// finite and never unloaded.
var jsonFields = gowalker.NewTypeCache(
	shapes.NewJSONEngine(nil),
	func(s *gowalker.Schema) (*StructFields, error) {
		out := &StructFields{typ: s.Type(), external: map[string]*Field{}, view: s.Root()}
		for _, d := range s.Root().Declarations() {
			if d.State != gowalker.Named {
				continue
			}
			_, options, _ := strings.Cut(d.GoField.Tag.Get(JSONTagKey), ",")
			enum, bounds, constraintsErr := readConstraints(d.GoField)
			rules, rulesErr := readMemberRules(d.GoField)
			f := &Field{
				goName: d.GoField.Name, typ: d.GoField.Type, route: d.Index, external: d.Field.Name(), tags: Tags{FieldNameOptions: options},
				enum: enum, bounds: bounds, rules: rules, rulesErr: errors.Join(constraintsErr, rulesErr),
				unwritable: shapes.CheckWritable(d.Field),
			}
			out.fields = append(out.fields, f)
			out.external[f.external] = f
		}
		return out, nil
	},
)
