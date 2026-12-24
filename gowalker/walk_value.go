package gowalker

import (
	"errors"
	"reflect"
	"sort"

	"github.com/ashtonian/pkg/gowalker/path"
)

// ValueVisit describes an actual value. Pointer/interface children have an
// explicit Deref path step; fields use their canonical names. Paths can be
// resolved again after the walk. Callbacks may inspect or prune but must not
// structurally mutate the graph; collect paths, then write after walking.
type ValueVisit struct {
	Shape *Shape
	// Field is set for a struct-field visit, and nil for the root or other edges.
	Field *Field
	Value Value
	Path  path.Path
	Kind  VisitKind
	Depth int
}

// ValueVisitor inspects a visit and chooses whether traversal continues.
// Stop with no error ends the walk successfully. A returned error is wrapped
// with ErrCallback and remains reachable through errors.Is/As.
type ValueVisitor func(ValueVisit) (Control, error)

// WalkValue walks a runtime root using the [Default] engine. A plain nil
// root has no type; use an interface schema when nil is an expected root.
func WalkValue(root any, fn ValueVisitor, options ...WalkOption) error {
	s, err := CompileType(reflect.TypeOf(root))
	if err != nil {
		return err
	}
	err = s.WalkValue(root, fn, options...)
	return err
}

// WalkValue uses the same root binding as Accessor.Get. Nil values are visited as
// terminals without synthesized children. Fields hidden behind nil inline owners
// are omitted. Shared references are visited at each non-cyclic path.
func (s *Schema) WalkValue(root any, fn ValueVisitor, options ...WalkOption) error {
	v, err := s.readRoot(root, emptyPath, "walkvalue")
	if err != nil {
		return err
	}
	err = s.WalkValueReflect(v, fn, options...)
	return err
}

// WalkValueReflect takes the exact declared root with no implicit pointer
// unwrapping at the root.
// Returned values are borrowed. Functions/channels/unsafe pointers are leaves.
func (s *Schema) WalkValueReflect(root reflect.Value, fn ValueVisitor, options ...WalkOption) error {
	matched := !root.IsValid() || root.Type() != s.Type()
	if matched {
		err := failure("walkvalue", ErrType, s.Type(), emptyPath, -1, refusedValueRoot(root, s.Type()))
		return err
	}
	settings, kind, cause := walkOptions(options)
	if kind != nil {
		err := failure("walkvalue", kind, s.Type(), emptyPath, -1, cause)
		return err
	}
	if settings.declared {
		err := failure("walkvalue", ErrType, s.Type(), emptyPath, -1, errDeclaredValueWalk)
		return err
	}
	if fn == nil {
		err := failure("walkvalue", ErrType, s.Type(), emptyPath, -1, errNilVisitor)
		return err
	}
	w := valueWalk{schema: s, settings: settings, fn: fn, active: make(map[valueID]bool)}
	err := w.visit(root, s.root, nil, emptyPath, 0)
	if err == errWalkStopped {
		return nil
	}
	return err
}

var errDeclaredValueWalk = errors.New("WithDeclaredView applies to WalkType")

type valueID struct {
	typ              reflect.Type
	pointer          uintptr
	length, capacity int
}

func referenceID(v reflect.Value) (valueID, bool) {
	kind := v.Kind()
	switch kind {
	case reflect.Pointer, reflect.Map:
		if !v.IsNil() {
			id := valueID{typ: v.Type(), pointer: v.Pointer()}
			return id, true
		}
	case reflect.Slice:
		vLen := v.Len()
		if vLen > 0 {
			id := valueID{typ: v.Type(), pointer: v.Pointer(), length: v.Len(), capacity: v.Cap()}
			return id, true
		}
	}
	return valueID{}, false
}

type valueWalk struct {
	schema   *Schema
	settings walkSettings
	fn       ValueVisitor
	active   map[valueID]bool
	nodes    int
}

func (w *valueWalk) emit(v reflect.Value, shape *Shape, field *Field, p path.Path, depth int, kind VisitKind) (Control, error) {
	control, err := w.fn(ValueVisit{Shape: shape, Field: field, Value: reachedValue(v, p), Path: p, Kind: kind, Depth: depth})
	if err != nil {
		err = failure("walkvalue", ErrCallback, shape.typ, p, p.Len()-1, err)
		return control, err
	}
	err = controlError(control)
	if err != nil {
		if err == errWalkStopped {
			return control, err
		}
		err = failure("walkvalue", ErrType, shape.typ, p, p.Len()-1, err)
		return control, err
	}
	return control, nil
}

func (w *valueWalk) visit(v reflect.Value, shape *Shape, field *Field, p path.Path, depth int) error {
	w.nodes++
	matched := depth > w.settings.limits.MaxDepth || w.nodes > w.settings.limits.MaxNodes || p.Len() > w.schema.engine.settings.limits.MaxPathSteps
	if matched {
		err := failure("walkvalue", ErrLimit, shape.typ, p, p.Len()-1, nil)
		return err
	}
	if !v.CanInterface() {
		err := failure("walkvalue", ErrAccess, v.Type(), p, p.Len()-1, nil)
		return err
	}
	id, reference := referenceID(v)
	if reference && !shape.atomic && w.active[id] {
		_, err := w.emit(v, shape, field, p, depth, Cycle)
		return err
	}
	control, err := w.emit(v, shape, field, p, depth, Enter)
	if err != nil {
		return err
	}
	if reference {
		w.active[id] = true
		defer delete(w.active, id)
	}
	if control != SkipChildren && !shape.atomic {
		childrenErr := w.children(v, shape, p, depth)
		if childrenErr != nil {
			return childrenErr
		}
	}
	if w.settings.leave {
		_, err = w.emit(v, shape, field, p, depth, Leave)
	}
	return err
}

func (w *valueWalk) children(v reflect.Value, shape *Shape, p path.Path, depth int) error {
	kind := v.Kind()
	switch kind {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		a := Accessor{schema: w.schema}
		child, err := a.elementShape(shape, v.Elem())
		if err != nil {
			err = failure("walkvalue", err, v.Elem().Type(), p, p.Len()-1, nil)
			return err
		}
		err = w.visit(v.Elem(), child, nil, p.Append(path.Deref()), depth+1)
		return err
	case reflect.Struct:
		for _, field := range shape.fields {
			value, missing, err := w.fieldValue(v, shape, field)
			if err != nil {
				err = failure("walkvalue", err, field.shape.typ, p.Append(path.Field(field.name)), p.Len(), nil)
				return err
			}
			if missing {
				continue
			}
			err = w.visit(value, field.shape, field, p.Append(path.Field(field.name)), depth+1)
			if err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			err := w.visit(v.Index(i), shape.elem, nil, p.Append(path.Index(i)), depth+1)
			if err != nil {
				return err
			}
		}
	case reflect.Map:
		err := w.mapValues(v, shape, p, depth)
		return err
	}
	return nil
}

func (w *valueWalk) fieldValue(v reflect.Value, shape *Shape, field *Field) (reflect.Value, bool, error) {
	a := Accessor{schema: w.schema}
	for _, index := range field.index {
		var missing bool
		var err error
		v, shape, missing, err = a.follow(v, shape, true)
		if err != nil || missing {
			return reflect.Value{}, missing, err
		}
		v = v.Field(index)
		shape = shape.declared[index].shape
	}
	return v, false, nil
}

func (w *valueWalk) mapValues(v reflect.Value, shape *Shape, p path.Path, depth int) error {
	vLen := v.Len()
	if vLen == 0 {
		return nil
	}
	stringKeys := v.Type().Key().Kind() == reflect.String
	if !stringKeys && w.settings.less == nil && !w.settings.unordered {
		err := failure("walkvalue", ErrKey, shape.typ, p, p.Len()-1, nil)
		return err
	}
	visitEntry := func(key, value reflect.Value) error {
		if !key.Comparable() || !key.Equal(key) {
			err := failure("walkvalue", ErrKey, shape.typ, p, p.Len()-1, nil)
			return err
		}
		err := w.visit(value, shape.elem, nil, p.Append(path.Key(key.Interface())), depth+1)
		return err
	}
	if !stringKeys && w.settings.unordered {
		iterator := v.MapRange()
		for iterator.Next() {
			err := visitEntry(iterator.Key(), iterator.Value())
			if err != nil {
				return err
			}
		}
		return nil
	}
	// Bound materialized keys before allocating/sorting them. A caller can prune
	// the map node to inspect a large map without traversing its entries.
	vLen = v.Len()
	if vLen > w.settings.limits.MaxNodes-w.nodes {
		err := failure("walkvalue", ErrLimit, shape.typ, p, p.Len()-1, nil)
		return err
	}
	keys := v.MapKeys()
	if stringKeys {
		sort.Slice(keys, func(i, j int) bool {
			less := keys[i].String() < keys[j].String()
			return less
		})
	} else {
		sort.SliceStable(keys, func(i, j int) bool {
			less := w.settings.less(keys[i], keys[j])
			return less
		})
	}
	for _, key := range keys {
		err := visitEntry(key, v.MapIndex(key))
		if err != nil {
			return err
		}
	}
	return nil
}
