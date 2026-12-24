package schema

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/gowalker"
)

// The reload classes config itself gives a meaning; any other tag is the
// caller's own.
const (
	ReloadRestart = "restart"
	ReloadLive    = "live"
)

// fieldReload is the reload class of a field declared sf, reached through
// the squashed structs parents: its own tag's, else the innermost of theirs.
func fieldReload(sf reflect.StructField, parents []reflect.StructField) string {
	value, ok := sf.Tag.Lookup("reload")
	if ok {
		return value
	}
	for _, parent := range slices.Backward(parents) {
		value, ok = parent.Tag.Lookup("reload")
		if ok {
			return value
		}
	}
	return ""
}

// checkReloadTags refuses an invalid reload class, and reload tags on a
// section type two keys reach, which the tags would claim for both. It checks
// every declaration on every route through view's type, the inline owners a
// config:",squash" tag names included.
func checkReloadTags(view *gowalker.Schema) error {
	paths := map[reflect.Type]string{}
	var failed error
	check := func(shape *gowalker.Shape, p keypath.Path) error {
		own := false
		tagged := func(f reflect.StructField) error {
			value, ok := f.Tag.Lookup("reload")
			if !ok {
				return nil
			}
			own = true
			matched := value == "" || len(strings.Fields(value)) != 1 || strings.TrimSpace(value) != value
			if matched {
				err := fmt.Errorf("%w: %s field %s has invalid reload class %q", cfgerr.ErrSchema, p.OrRoot(), f.Name, value)
				return err
			}
			return nil
		}
		for _, f := range shape.DeclaredView() {
			err := tagged(f.GoField())
			if err != nil {
				return err
			}
		}
		// The declared view skips a remain field, whose class the keys it
		// collects take.
		for _, d := range shape.Declarations() {
			matched := len(d.InlineParents) == 0 && ConfigTag(d.GoField).Has("remain")
			if matched {
				err := tagged(d.GoField)
				if err != nil {
					return err
				}
			}
		}
		other, ok := paths[shape.Type()]
		matched := ok && own && other != p.OrRoot()
		if matched {
			err := fmt.Errorf("%w: %s declares reload tags and is shared by %s and %s; put the tags on the owning fields", cfgerr.ErrSchema, gowalker.TypeText(shape.Type()), other, p.OrRoot())
			return err
		}
		paths[shape.Type()] = p.OrRoot()
		return nil
	}
	err := view.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		shape := v.Shape
		if v.Kind == gowalker.Reference {
			// A cycle closes on the type it re-enters, a pointer to the
			// section included: the section is reached again at this key.
			shape = shapeBase(shape)
		}
		kind := shape.Kind()
		if kind != reflect.Struct || shape.Atomic() {
			return gowalker.Continue, nil
		}
		failed = check(shape, routeKey(v.Route))
		if failed != nil {
			return gowalker.Stop, nil
		}
		return gowalker.Continue, nil
	}, gowalker.WithDeclaredView())
	if err != nil {
		err = fmt.Errorf("%w: checking reload tags of %s: %w", cfgerr.ErrSchema, gowalker.TypeText(view.Type()), err)
		return err
	}
	return failed
}

// routeKey is the key pattern a type walk's route reaches: inline owners and
// pointers add no segment, and a collection's elements are any entry.
func routeKey(route []gowalker.TypeEdge) keypath.Path {
	var p keypath.Path
	for _, edge := range route {
		switch edge.Kind {
		case gowalker.FieldEdge:
			p = p.Field(edge.Field.Name())
		case gowalker.ElementEdge:
			p = p.Any()
		}
	}
	return p
}
