package gowalker

import (
	"reflect"
	"slices"
)

// EdgeKind describes a schema relationship. A collection's ElementEdge names a
// possible element type, not a concrete map key/index or an accessor wildcard.
type EdgeKind uint8

const (
	// FieldEdge enters a named field's type.
	FieldEdge EdgeKind = iota + 1
	// DerefEdge enters a pointer's element type.
	DerefEdge
	// ElementEdge enters a map, slice or array element type.
	ElementEdge
	// InlineEdge enters an inlined struct field's type. Only a walk of
	// declared views ([WithDeclaredView]) takes it; it adds no name to a path.
	InlineEdge
)

// TypeEdge is one step in a type route. Field is non-nil only for FieldEdge
// and InlineEdge.
type TypeEdge struct {
	Kind  EdgeKind
	Field *Field
}

// TypeVisit describes a schema node. Route is a detached slice from the root;
// its length is Depth. Collection elements are possibilities, not live paths.
// References revisit a type on the active ancestor path; aliases on separate
// branches are visited independently. Map keys are metadata and are not walked.
type TypeVisit struct {
	Shape *Shape
	Route []TypeEdge
	Kind  VisitKind
	Depth int
}

// Inherited returns the value of tag key on the nearest field of this visit's
// route that declares it: the visited field itself, else its closest enclosing
// field, including the embedded owners an inlined field was promoted through
// (InlineEdges, in a walk of declared views).
// Use it for annotations that apply to a whole section, such as a
// sensitive:"true" or reload:"hot" tag that descendants inherit.
func (v TypeVisit) Inherited(key string) (string, bool) {
	for _, step := range slices.Backward(v.Route) {
		field := step.Field
		if field == nil {
			continue
		}
		tag, tagOK := field.goField.Tag.Lookup(key)
		if tagOK {
			return tag, true
		}
		for _, parent := range slices.Backward(field.parents) {
			value, ok := parent.Tag.Lookup(key)
			if ok {
				return value, true
			}
		}
	}
	return "", false
}

// TypeVisitor inspects a visit and chooses whether traversal continues.
// Stop with no error ends the walk successfully. A returned error is wrapped
// with ErrCallback and remains reachable through errors.Is/As.
type TypeVisitor func(TypeVisit) (Control, error)

// WalkType compiles T with the [Default] engine and walks its schema graph.
func WalkType[T any](fn TypeVisitor, options ...WalkOption) error {
	s, err := Compile[T]()
	if err != nil {
		return err
	}
	err = s.WalkType(fn, options...)
	return err
}

// WalkType traverses visible fields, pointers and collection element types, or
// with [WithDeclaredView] each struct's declared view. An interface or atomic
// type is a leaf. Callback errors are wrapped with Unwrap.
func (s *Schema) WalkType(fn TypeVisitor, options ...WalkOption) error {
	settings, kind, cause := walkOptions(options)
	if kind != nil {
		err := failure("walktype", kind, s.Type(), emptyPath, -1, cause)
		return err
	}
	if fn == nil {
		err := failure("walktype", ErrType, s.Type(), emptyPath, -1, errNilVisitor)
		return err
	}
	w := typeWalk{settings: settings, fn: fn, active: make(map[reflect.Type]bool)}
	err := w.visit(s.root, nil, false)
	if err == errWalkStopped {
		return nil
	}
	return err
}

type typeWalk struct {
	settings walkSettings
	fn       TypeVisitor
	active   map[reflect.Type]bool
	nodes    int
}

func (w *typeWalk) emit(shape *Shape, route []TypeEdge, kind VisitKind) (Control, error) {
	control, err := w.fn(TypeVisit{Shape: shape, Route: append([]TypeEdge(nil), route...), Kind: kind, Depth: len(route)})
	if err != nil {
		err = typeWalkError(ErrCallback, shape, route, err)
		return control, err
	}
	err = controlError(control)
	if err != nil {
		if err == errWalkStopped {
			return control, err
		}
		err = typeWalkError(ErrType, shape, route, err)
		return control, err
	}
	return control, nil
}

// visit walks shape. A leaf is a terminal, but for an inline owner and the
// pointers to it, inlined: a declared view's inline owners hold its fields
// whatever the leaf rules.
func (w *typeWalk) visit(shape *Shape, route []TypeEdge, inlined bool) error {
	w.nodes++
	if len(route) > w.settings.limits.MaxDepth || w.nodes > w.settings.limits.MaxNodes {
		err := typeWalkError(ErrLimit, shape, route, nil)
		return err
	}
	leaf := shape.atomic && !inlined
	if !leaf && w.active[shape.typ] {
		_, err := w.emit(shape, route, Reference)
		return err
	}
	control, err := w.emit(shape, route, Enter)
	if err != nil {
		return err
	}
	w.active[shape.typ] = true
	defer delete(w.active, shape.typ)
	if control != SkipChildren && !leaf {
		kind := shape.Kind()
		switch kind {
		case reflect.Struct:
			fields := shape.fields
			if w.settings.declared {
				fields = shape.declaredView
			}
			for _, field := range fields {
				edge := TypeEdge{Kind: FieldEdge, Field: field}
				if field.inline {
					edge.Kind = InlineEdge
				}
				err = w.visit(field.shape, append(route, edge), field.inline)
				if err != nil {
					return err
				}
			}
		case reflect.Pointer:
			err = w.visit(shape.elem, append(route, TypeEdge{Kind: DerefEdge}), inlined)
			if err != nil {
				return err
			}
		case reflect.Map, reflect.Slice, reflect.Array:
			err = w.visit(shape.elem, append(route, TypeEdge{Kind: ElementEdge}), false)
			if err != nil {
				return err
			}
		}
	}
	if w.settings.leave {
		_, err = w.emit(shape, route, Leave)
	}
	return err
}

func typeWalkError(kind error, shape *Shape, route []TypeEdge, cause error) error {
	err := &Error{Op: "walktype", Kind: kind, Type: shape.typ, Step: -1, Cause: cause, TypeRoute: append([]TypeEdge(nil), route...)}
	return err
}
