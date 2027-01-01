package gowalker

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/ashtonian/pkg/gowalker/path"
)

// Control governs traversal after a callback. Any other value fails the walk
// with ErrType.
type Control uint8

const (
	// Continue visits the node's children, then its siblings.
	Continue Control = iota
	// SkipChildren visits none of the node's children; the walk goes on with
	// its siblings, and still emits the node's Leave when leave events are on.
	SkipChildren
	// Stop ends the walk at once. The walk returns nil and emits no further
	// callbacks, Leave events included.
	Stop
)

// VisitKind distinguishes entry/leave events from terminal recursion references.
// Reference is emitted by type walking; Cycle by value walking. Neither has a
// paired Leave. Stop or callback errors can leave ancestor entries unpaired.
type VisitKind uint8

const (
	// Enter is the first visit of a node.
	Enter VisitKind = iota
	// Leave follows a node's children, only with [WithLeaveEvents].
	Leave
	// Reference is a type walk's visit of a type already on the route from
	// the root; the walk does not descend into it again.
	Reference
	// Cycle is a value walk's visit of a pointer, map or slice already on the
	// path from the root; the walk does not descend into it again.
	Cycle
)

// WalkLimits bound one traversal. Root depth is zero. MaxNodes counts attempted
// entries, references and cycles, including nils; Leave events are not counted.
// MaxDepth may be zero (root only); MaxNodes must be positive. No unlimited mode
// is provided. A limit error occurs before the over-budget node's callback.
type WalkLimits struct{ MaxDepth, MaxNodes int }

// DefaultWalkLimits returns a copy of the depth-128, 100000-node walk budget.
func DefaultWalkLimits() WalkLimits {
	defaultWalkLimits := WalkLimits{MaxDepth: 128, MaxNodes: 100000}
	return defaultWalkLimits
}

type walkSettings struct {
	limits    WalkLimits
	leave     bool
	unordered bool
	ordered   bool // WithMapKeyOrder was given, its comparator in less
	less      func(reflect.Value, reflect.Value) bool
	declared  bool
}

// WalkOption configures a single traversal, without changing the engine's view.
// A walk given an invalid option fails before its first callback, with an
// [*Error] matching ErrLimit for invalid [WithWalkLimits], ErrKey for a nil
// [WithMapKeyOrder] comparator or for both map options together, and ErrType
// for a nil option.
type WalkOption func(*walkSettings) error

// WithWalkLimits replaces the complete depth/node budget for one traversal.
// A negative MaxDepth or a MaxNodes below one fails the walk with ErrLimit.
func WithWalkLimits(limits WalkLimits) WalkOption {
	walkOption := func(s *walkSettings) error { s.limits = limits; return nil }
	return walkOption
}

// WithLeaveEvents adds Leave after ordinary entries, including pruned nodes.
// References and cycles remain terminal events without a Leave.
func WithLeaveEvents() WalkOption {
	walkOption := func(s *walkSettings) error { s.leave = true; return nil }
	return walkOption
}

// WithDeclaredView makes [Schema.WalkType] follow each struct's
// [Shape.DeclaredView] instead of its Fields: a named field by a FieldEdge
// whose Field is the declaration's own handle, relative to its declaring
// struct, and an inlined struct field by an InlineEdge to its type, whose
// declared view follows. Inline owners are visited even when they contribute
// no fields, a type two routes reach is visited on each, and a struct inlined
// inside itself is a Reference. Skipped and unnamed fields are in no
// declared view. Use it to check annotations on declarations, inline owners
// included, along the routes that reach them; a FieldEdge's name and an
// ElementEdge are a route's logical path. [Schema.WalkValue] refuses it.
func WithDeclaredView() WalkOption {
	walkOption := func(s *walkSettings) error { s.declared = true; return nil }
	return walkOption
}

// WithUnorderedMaps permits MapRange order for non-string-keyed maps. String-keyed
// maps remain sorted. This option and WithMapKeyOrder are mutually exclusive.
// Without either, a value walk that meets a non-empty map whose key kind is
// not string fails with ErrKey.
func WithUnorderedMaps() WalkOption {
	walkOption := func(s *walkSettings) error { s.unordered = true; return nil }
	return walkOption
}

// WithMapKeyOrder supplies a strict weak ordering for non-string map keys. String
// map keys use lexical order regardless of this option. The comparator must not
// mutate traversed values. Panics/side effects in callbacks are caller behavior.
func WithMapKeyOrder(less func(reflect.Value, reflect.Value) bool) WalkOption {
	walkOption := func(s *walkSettings) error { s.ordered, s.less = true, less; return nil }
	return walkOption
}

var (
	errNilWalkOption = errors.New("a nil WalkOption")
	errNilComparator = errors.New("WithMapKeyOrder: the comparator is nil")
	errTwoMapOrders  = errors.New("WithUnorderedMaps and WithMapKeyOrder exclude each other")
	errNilVisitor    = errors.New("the visitor is nil")
	errControl       = errors.New("the visitor returned a Control other than Continue, SkipChildren and Stop")
	errWalkStopped   = errors.New("walk stopped")
)

// walkOptions applies options in order. For the first it refuses, kind is the
// sentinel that classifies the failure and cause names the option.
func walkOptions(options []WalkOption) (s walkSettings, kind, cause error) {
	s = walkSettings{limits: DefaultWalkLimits()}
	for _, option := range options {
		if option == nil {
			return s, ErrType, errNilWalkOption
		}
		err := option(&s)
		if err != nil {
			return s, ErrType, err
		}
		kind, cause = s.check()
		if kind != nil {
			return s, kind, cause
		}
	}
	if s.unordered && s.ordered {
		return s, ErrKey, errTwoMapOrders
	}
	return s, nil, nil
}

// check refuses the settings an option made invalid.
func (s walkSettings) check() (kind, cause error) {
	switch {
	case s.limits.MaxDepth < 0:
		cause = fmt.Errorf("WithWalkLimits: MaxDepth is %d; it must be at least 0", s.limits.MaxDepth)
		return ErrLimit, cause
	case s.limits.MaxNodes < 1:
		cause = fmt.Errorf("WithWalkLimits: MaxNodes is %d; it must be at least 1", s.limits.MaxNodes)
		return ErrLimit, cause
	case s.ordered && s.less == nil:
		return ErrKey, errNilComparator
	}
	return nil, nil
}

func controlError(control Control) error {
	switch control {
	case Continue, SkipChildren:
		return nil
	case Stop:
		return errWalkStopped
	default:
		return errControl
	}
}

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
	if errors.Is(err, errWalkStopped) {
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
		if errors.Is(err, errWalkStopped) {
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
	// A leaf has no children to guard, and its type can be an ancestor's, whose
	// mark deleting it would erase.
	if !leaf {
		w.active[shape.typ] = true
		defer delete(w.active, shape.typ)
	}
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
	if errors.Is(err, errWalkStopped) {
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
		if errors.Is(err, errWalkStopped) {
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
	// An atomic value has no children to guard, and it can be an ancestor, whose
	// mark deleting it would erase.
	if reference && !shape.atomic {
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
		slices.SortFunc(keys, func(a, b reflect.Value) int {
			order := strings.Compare(a.String(), b.String())
			return order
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
