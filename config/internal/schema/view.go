package schema

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/gowalker"
)

// Naming and atomicity belong to config; discovery, collisions and physical
// routes belong to the shared engine. It keeps every type it compiles, as
// schemaCache and the other per-type memos do. Neither cache retains
// configuration values.
var configView = gowalker.MustNew( //nolint:gochecknoglobals // immutable view of the tags config reads
	gowalker.WithFieldResolver(configField),
	gowalker.WithCaseFoldNames(),
	gowalker.WithAtomicType(func(t reflect.Type) bool {
		classify := Opaque(DerefType(t))
		return classify
	}),
	gowalker.WithUnboundedCache(),
)

func configField(sf reflect.StructField) (gowalker.FieldRule, error) {
	if unexportedSquashedPointer(sf) {
		err := fmt.Errorf("%w: field %s squashes a pointer to an unexported struct, which decoding cannot allocate; embed the struct itself, or export its type", cfgerr.ErrSchema, sf.Name)
		return gowalker.FieldRule{}, err
	}
	key, skip := FieldKey(sf)
	if skip {
		field := gowalker.FieldRule{Skip: true}
		return field, nil
	}
	err := checkEnvRef(sf)
	if err != nil {
		return gowalker.FieldRule{}, err
	}
	aliases := AliasNames(sf.Tag)
	if key == "" {
		_, ok := sf.Tag.Lookup("alias")
		if ok {
			err = fmt.Errorf("%w: field %s is squashed, so it has no key an alias could stand for", cfgerr.ErrSchema, sf.Name)
			return gowalker.FieldRule{}, err
		}
		field := gowalker.FieldRule{Inline: IsBranch(DerefType(sf.Type)), Skip: !IsBranch(DerefType(sf.Type))}
		return field, nil
	}
	problem := keypath.FieldKeyProblem(key)
	if problem != "" {
		err = fmt.Errorf("%w: field %s has key %q, which no key can spell: %s", cfgerr.ErrSchema, sf.Name, key, problem)
		return gowalker.FieldRule{}, err
	}
	for i, a := range aliases {
		if !keypath.ValidFieldKey(a) || strings.EqualFold(a, key) {
			err = fmt.Errorf("%w: field %s has alias %q; an alias is another key, of the key grammar", cfgerr.ErrSchema, sf.Name, a)
			return gowalker.FieldRule{}, err
		}
		for _, previous := range aliases[:i] {
			if strings.EqualFold(previous, a) {
				err = fmt.Errorf("%w: field %s repeats alias %q (ignoring case)", cfgerr.ErrSchema, sf.Name, a)
				return gowalker.FieldRule{}, err
			}
		}
	}
	field := gowalker.FieldRule{Name: key, Aliases: aliases}
	return field, nil
}

func compileView(t reflect.Type) (*gowalker.Schema, error) {
	s, err := configView.CompileType(DerefType(t))
	if err != nil {
		err = viewError(t, err)
		return nil, err
	}
	return s, nil
}

// viewError reports configView's failure to compile t as ErrSchema.
func viewError(t reflect.Type, err error) error {
	// A name conflict names its type and both fields; matching is case-folded.
	collision, ok := errors.AsType[*gowalker.NameConflict](err)
	if ok {
		err = fmt.Errorf("%w: %w (ignoring case)", cfgerr.ErrSchema, collision)
		return err
	}
	// A resolver error is config's own tag diagnostic; report it with its type
	// rather than inside gowalker's wrapper.
	var failure *gowalker.Error
	if errors.As(err, &failure) && errors.Is(failure.Cause, cfgerr.ErrSchema) {
		err = fmt.Errorf("%w: %s: %w", cfgerr.ErrSchema, gowalker.TypeText(failure.Type), failure.Cause)
		return err
	}
	err = fmt.Errorf("%w: %s: %w", cfgerr.ErrSchema, gowalker.TypeText(t), err)
	return err
}

// fieldSensitive reports a field declared sf, reached through the squashed
// structs parents, that it or one of them tags sensitive.
func fieldSensitive(sf reflect.StructField, parents []reflect.StructField) bool {
	if taggedSensitive(sf.Tag) {
		return true
	}
	for _, parent := range parents {
		if taggedSensitive(parent.Tag) {
			return true
		}
	}
	return false
}

func shapeBase(s *gowalker.Shape) *gowalker.Shape {
	for range maxPointerDepth {
		kind := s.Kind()
		if kind != reflect.Pointer {
			break
		}
		s = s.Elem()
	}
	return s
}

func (n *Node) Lookup(name string) (*NodeField, bool) {
	f, ok := n.View.Root().Lookup(name)
	if !ok {
		return nil, false
	}
	field := n.ByKey[f.Name()]
	matched := !strings.EqualFold(name, field.Key)
	return field, matched
}

func (f *NodeField) Value(v reflect.Value) (reflect.Value, error) {
	got, err := f.access.GetValue(v)
	if err != nil {
		return reflect.Value{}, err
	}
	if got.State == gowalker.Missing {
		return reflect.Value{}, gowalker.ErrMissing
	}
	gotReflect := got.Reflect()
	return gotReflect, nil
}
