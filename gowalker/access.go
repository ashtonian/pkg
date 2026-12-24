package gowalker

import (
	"errors"
	"reflect"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/gowalker/path"
)

var errNilInterface = errors.New("the interface is nil")

// State distinguishes an ordinary value, a nil terminal and an unreachable value.
type State uint8

const (
	// Missing means a map entry is absent or a nil ancestor prevents access.
	Missing State = iota
	// Present includes zero values and non-nil interfaces holding typed nils.
	Present
	// Nil means the terminal itself is a nil pointer, map, slice, interface, function or channel.
	Nil
)

func (s State) String() string {
	switch s {
	case Missing:
		return "Missing"
	case Present:
		return "Present"
	case Nil:
		return "Nil"
	}
	text := "State(" + strconv.Itoa(int(s)) + ")"
	return text
}

// Value is a read result. Type is the declared terminal type when known;
// DynamicType is the concrete type inside a non-nil interface, or Type otherwise.
// Reached is the consumed path prefix; it is the whole path for a reached nil.
// Maps, slices and pointers are borrowed references, not snapshots.
type Value struct {
	State       State
	Type        reflect.Type
	DynamicType reflect.Type
	Reached     path.Path
	value       reflect.Value
}

// Reflect returns the borrowed value, or an invalid value when Missing. It exposes
// ordinary reflect capabilities, potentially including mutation; it is not an
// authorization boundary. Get has checked CanInterface for reached terminals.
func (v Value) Reflect() reflect.Value { return v.value }

// Interface returns the reached value. Missing and a nil interface both return
// nil; use State to distinguish them. Typed nil pointers keep their types.
func (v Value) Interface() any {
	if !v.value.IsValid() {
		return nil
	}
	valueInterface := v.value.Interface()
	return valueInterface
}

// Get reads a text path using exported Go names and the [Default] engine.
// Missing map entries and nil ancestors return State Missing with a nil error.
// Invalid fields, roots, keys or indexes return an error.
// The root's runtime type is retained, including pointers. Use Engine.Compile when
// a declared interface root or a reusable policy is needed.
func Get(root any, text string) (Value, error) {
	a, err := defaultAccessor(root, text)
	if err != nil {
		return Value{}, err
	}
	v, err := a.Get(root)
	return v, err
}

func defaultAccessor(root any, text string) (*Accessor, error) {
	schema, err := CompileType(reflect.TypeOf(root))
	if err != nil {
		return nil, err
	}
	accessor, err := schema.ResolveText(text)
	return accessor, err
}

// GetAs reads an assignable terminal value without decoding or numeric coercion.
// A terminal declared as an interface, as every value of a decoded JSON tree
// is, is also read as what it holds. A Missing result returns ErrMissing; a
// compatible typed nil is valid.
func GetAs[T any](root any, text string) (T, error) {
	a, err := defaultAccessor(root, text)
	if err != nil {
		var zero T
		return zero, err
	}
	v, err := a.GetAs[T](root)
	return v, err
}

// GetAs reads through a reusable accessor and returns an assignable T without
// decoding or coercion. The path and root still undergo normal runtime checks.
// A missing terminal returns ErrMissing; compatible typed nils remain valid.
// An interface terminal that is not assignable to T as declared is read as the
// value it holds, much as v.(T) reads it: an any holding an int is an int, and
// not an int64. A nil interface holds nothing and returns ErrType, and a
// pointer it holds is not followed.
func (a *Accessor) GetAs[T any](root any) (T, error) {
	var result T
	v, err := a.Get(root)
	if err != nil {
		return result, err
	}
	if v.State == Missing {
		err = failure("get", ErrMissing, v.Type, a.path, v.Reached.Len(), nil)
		return result, err
	}
	target := reflect.TypeFor[T]()
	held := v.value
	heldType := v.Type
	kind := heldType.Kind()
	assignable := heldType.AssignableTo(target)
	if !assignable && kind == reflect.Interface && v.DynamicType != nil {
		held = held.Elem()
		heldType = v.DynamicType
		assignable = heldType.AssignableTo(target)
	}
	if !assignable {
		err = failure("get", ErrType, v.Type, v.Reached, v.Reached.Len()-1, v.contents())
		return result, err
	}
	if heldType == target {
		value := held.Interface()
		if value == nil {
			return result, nil // a reached nil interface has the zero value of T
		}
		t := value.(T)
		return t, nil
	}
	// Distinct named/unnamed assignable types still require Go assignment;
	// a type assertion alone would reject those valid assignments.
	var assigned T
	reflect.ValueOf(&assigned).Elem().Set(held)
	return assigned, nil
}

// contents says what an interface holds, for the error of a read that refuses
// it: the error's type is the declared one. It is nil for any other value.
func (v Value) contents() error {
	kind := v.Type.Kind()
	if kind != reflect.Interface {
		return nil
	}
	if v.DynamicType == nil {
		return errNilInterface
	}
	err := errors.New("the interface holds " + TypeText(v.DynamicType))
	return err
}

// Get accepts T or a non-nil *T for a schema of T. Exact T wins
// when T is itself a pointer. Interface roots also accept assignable values.
// Terminal pointers are preserved; path.Deref explicitly selects a pointee.
// Missing and Nil are successful results, distinguished by Value.State.
func (a *Accessor) Get(root any) (Value, error) {
	v, err := a.schema.readRoot(root, a.path, "get")
	if err != nil {
		return Value{}, err
	}
	value, err := a.GetValue(v)
	return value, err
}

func (s *Schema) readRoot(root any, p path.Path, op string) (reflect.Value, error) {
	v := reflect.ValueOf(root)
	t := s.Type()
	switch {
	case !v.IsValid():
		kind := t.Kind()
		if kind != reflect.Interface {
			err := failure(op, ErrType, t, p, -1, refusedReadRoot(v, t))
			return reflect.Value{}, err
		}
		v = reflect.Zero(t)
	case v.Type() == t:
	case v.Type() == reflect.PointerTo(t):
		if v.IsNil() {
			err := failure(op, ErrType, t, p, -1, refusedReadRoot(v, t))
			return reflect.Value{}, err
		}
		v = v.Elem()
	case t.Kind() == reflect.Interface && v.Type().AssignableTo(t):
		boxed := reflect.New(t).Elem()
		boxed.Set(v)
		v = boxed
	default:
		err := failure(op, ErrType, t, p, -1, refusedReadRoot(v, t))
		return reflect.Value{}, err
	}
	return v, nil
}

// refusedReadRoot is the cause for a root readRoot can't bind to type t.
func refusedReadRoot(root reflect.Value, t reflect.Type) error {
	declared := TypeText(t)
	want := declared
	kind := t.Kind()
	if kind == reflect.Interface {
		want = "assignable to " + declared
	}
	want += " or a non-nil *" + declared
	err := refusedRoot(root, "an untyped nil", want)
	return err
}

// refusedValueRoot is the cause for a reflect.Value that is not exactly of type
// t, as the calls taking one need.
func refusedValueRoot(root reflect.Value, t reflect.Type) error {
	err := refusedRoot(root, "an invalid reflect.Value", TypeText(t))
	return err
}

// refusedRoot says what a refused root is, by type and never by value, and what
// it must be. An invalid root is none.
func refusedRoot(root reflect.Value, none, want string) error {
	given := none
	if root.IsValid() {
		given = TypeText(root.Type())
		kind := root.Kind()
		if kind == reflect.Pointer && root.IsNil() {
			given = "a nil " + given
		}
	}
	err := errors.New("the root is " + given + "; it must be " + want)
	return err
}

// GetValue accepts the exact declared root value directly, without interpreting
// a pointer as an implicit reference to the root. An invalid or differently typed value is an error.
func (a *Accessor) GetValue(root reflect.Value) (Value, error) {
	matched := !root.IsValid() || root.Type() != a.schema.Type()
	if matched {
		err := failure("get", ErrType, a.schema.Type(), a.path, -1, refusedValueRoot(root, a.schema.Type()))
		return Value{}, err
	}
	if a.route != nil {
		static, err := a.getStatic(root)
		return static, err
	}
	v, shape := root, a.schema.root
	for i, compiled := range a.steps {
		var missing bool
		var err error
		kind := compiled.step.Kind()
		if kind != path.DerefKind {
			v, shape, missing, err = a.follow(v, shape, false)
			if err != nil {
				err = failure("get", err, nil, a.path, i, nil)
				return Value{}, err
			}
			if missing {
				aMissing := a.missing(i)
				return aMissing, nil
			}
		}
		if shape.atomic {
			err = failure("get", ErrPath, shape.typ, a.path, i, nil)
			return Value{}, err
		}
		matched = compiled.field == nil && !compiled.key.IsValid() && compiled.step.Kind() != path.DerefKind
		if matched {
			_, compiled, err = compileStep(shape, compiled.step)
			if err != nil {
				err = failure("get", err, shape.typ, a.path, i, nil)
				return Value{}, err
			}
		}
		kind = compiled.step.Kind()
		switch kind {
		case path.FieldKind:
			for _, index := range compiled.field.index {
				v, shape, missing, err = a.follow(v, shape, true)
				if err != nil {
					err = failure("get", err, nil, a.path, i, nil)
					return Value{}, err
				}
				if missing {
					aMissing := a.missing(i)
					return aMissing, nil
				}
				v = v.Field(index)
				shape = shape.declared[index].shape
			}
		case path.KeyKind:
			v = v.MapIndex(compiled.key)
			shape = shape.elem
			if !v.IsValid() {
				result := a.missing(i)
				if i == len(a.steps)-1 {
					result.Type = shape.typ
				}
				return result, nil
			}
		case path.IndexKind:
			index := compiled.step.Index()
			vLen := v.Len()
			if index >= vLen {
				err = failure("get", ErrIndex, shape.typ, a.path, i, nil)
				return Value{}, err
			}
			v = v.Index(compiled.step.Index())
			shape = shape.elem
		case path.DerefKind:
			matched = v.Kind() != reflect.Pointer && v.Kind() != reflect.Interface
			if matched {
				err = failure("get", ErrPath, shape.typ, a.path, i, nil)
				return Value{}, err
			}
			if v.IsNil() {
				aMissing := a.missing(i)
				return aMissing, nil
			}
			v = v.Elem()
			shape, err = a.elementShape(shape, v)
			if err != nil {
				err = failure("get", err, v.Type(), a.path, i, nil)
				return Value{}, err
			}
		}
	}
	if !v.CanInterface() {
		err := failure("get", ErrAccess, v.Type(), a.path, len(a.steps)-1, nil)
		return Value{}, err
	}
	reached := reachedValue(v, a.path)
	return reached, nil
}

func reachedValue(v reflect.Value, p path.Path) Value {
	result := Value{State: Present, Type: v.Type(), DynamicType: v.Type(), Reached: p, value: v}
	kind := v.Kind()
	switch kind {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if v.IsNil() {
			result.State = Nil
		}
	}
	kind = v.Kind()
	if kind == reflect.Interface {
		result.DynamicType = nil
		if !v.IsNil() {
			result.DynamicType = v.Elem().Type()
		}
	}
	return result
}

func (a *Accessor) missing(consumed int) Value {
	// Of owns its copy; assemble short prefixes on the stack.
	var short [8]path.Step
	steps := short[:]
	if consumed > len(short) {
		steps = make([]path.Step, consumed)
	}
	steps = steps[:consumed]
	for i := range steps {
		steps[i] = a.steps[i].step
	}
	missing := Value{State: Missing, Type: a.typ, Reached: path.Of(steps...)}
	return missing
}

type pointerID struct {
	typ reflect.Type
	ptr uintptr
}

// follow dereferences v's pointers and interfaces. A leaf stops it, but for
// the pointers inlined along a field's route: they lead to a struct the
// owner's view inlines, which a leaf rule does not close.
func (a *Accessor) follow(v reflect.Value, shape *Shape, inlined bool) (reflect.Value, *Shape, bool, error) {
	var initial [8]pointerID
	seen := initial[:0]
	for depth := 0; v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface; depth++ {
		if shape.atomic && !inlined {
			return reflect.Value{}, nil, false, ErrPath
		}
		if depth >= a.schema.engine.settings.limits.MaxDepth {
			return reflect.Value{}, nil, false, ErrLimit
		}
		if v.IsNil() {
			return reflect.Value{}, nil, true, nil
		}
		kind := v.Kind()
		if kind == reflect.Pointer {
			id := pointerID{v.Type(), v.Pointer()}
			if slices.Contains(seen, id) {
				return reflect.Value{}, nil, false, ErrPath
			}
			seen = append(seen, id)
		}
		v = v.Elem()
		var err error
		shape, err = a.elementShape(shape, v)
		if err != nil {
			return reflect.Value{}, nil, false, err
		}
	}
	return v, shape, false, nil
}

func (a *Accessor) elementShape(shape *Shape, v reflect.Value) (*Shape, error) {
	kind := shape.Kind()
	if kind != reflect.Interface {
		return shape.elem, nil
	}
	schema, err := a.schema.engine.CompileType(v.Type())
	if err != nil {
		return nil, err
	}
	return schema.root, nil
}
