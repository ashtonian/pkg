package gowalker

import (
	"errors"
	"reflect"

	"github.com/ashtonian/pkg/gowalker/path"
)

var emptyPath path.Path

// Schema combines an engine's view with one exact declared root type: the
// root of a compilation, or a node of one ([Schema.At]). Handles support
// concurrent use and must not be copied after first use.
type Schema struct {
	engine      *Engine
	root        *Shape
	fieldAccess writeOnceMap[*Field, *Accessor]
}

// Type returns the exact declared root type, including any pointer layers.
func (s *Schema) Type() reflect.Type { return s.root.typ }

// Root returns the root descriptor. For a pointer root, follow Shape.Elem
// to reach the struct whose Fields or Lookup supplies field handles.
func (s *Schema) Root() *Shape { return s.root }

// At returns the schema rooted at shape, a node of s's compiled graph: its
// root, the Shape of a field from any of its views or declarations, or an
// Elem of one that is not a leaf. Its accessors and walks take values of
// shape's type, as a schema compiled for that type does, but use this graph's
// field handles and field-specific leaves, and nothing is compiled: use it to
// read a field of a collection element, or of any value already in hand,
// relative to that value. Every schema of one graph returns the same schema
// for a shape, so accessors it caches are shared; there is at most one per
// shape of the graph.
//
// A shape from another compilation, or one only map keys or a leaf's contents
// reach, which no view reads, returns ErrPath. Nodes are per type, so a key
// type the view reaches elsewhere is that node and has its schema.
//
// A struct whose own names conflict compiles inside an owner that settles
// those names, when the owner reaches it only as an inline owner or through
// a field that lost its name. A shape from which a path reaches such a
// struct (the struct itself, a pointer to it, or a struct with a field of its
// type) returns the ErrSchema error that compiling the shape's type alone
// returns.
func (s *Schema) At(shape *Shape) (*Schema, error) {
	if shape == nil || shape.graph != s.root.graph || !shape.viewed {
		err := failure("at", ErrPath, s.Type(), emptyPath, -1, nil)
		return nil, err
	}
	g := shape.graph
	g.mu.RLock()
	scoped, blocked := g.schemas[shape], g.blocked[shape]
	g.mu.RUnlock()
	switch {
	case scoped != nil:
		return scoped, nil
	case blocked != nil:
		err := blocked.conflictError()
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	scoped = g.schemas[shape]
	if scoped != nil {
		return scoped, nil
	}
	blocked = g.conflictBelow(shape)
	if blocked != nil {
		err := blocked.conflictError()
		return nil, err
	}
	scoped = &Schema{engine: s.engine, root: shape}
	g.schemas[shape] = scoped
	return scoped, nil
}

var errNoFields = errors.New("the root is not a struct, so it has no fields to name")

// AccessName returns a cached accessor for one visible root field by its name
// or alias, following non-atomic root pointers. The name is literal: "a.b"
// selects a field named "a.b", not a nested path. Use [Schema.ResolveText] for
// paths. A non-struct root returns ErrType; an unknown name or atomic root
// or a recursive pointer root returns ErrPath.
func (s *Schema) AccessName(name string) (*Accessor, error) {
	owner, err := indirectShape(s.root)
	if err != nil {
		err = failure("resolve", err, s.Type(), emptyPath, -1, nil)
		return nil, err
	}
	if owner.atomic {
		err = failure("resolve", ErrPath, s.Type(), emptyPath, -1, nil)
		return nil, err
	}
	kind := owner.Kind()
	if kind != reflect.Struct {
		err = failure("resolve", ErrType, s.Type(), emptyPath, -1, errNoFields)
		return nil, err
	}
	field, ok := owner.Lookup(name)
	if !ok {
		err = failure("resolve", ErrPath, s.Type(), path.Of(path.Field(name)), 0, nil)
		return nil, err
	}
	accessName, err := s.AccessField(field)
	return accessName, err
}

// AccessField returns a reusable accessor for a visible field of this schema's
// root struct, following non-atomic root pointers. Obtain the field from that
// root's Fields, Lookup or Declarations: a field kept without a name
// ([FieldRule.Unnamed]) is reachable only this way, and its accessor's path
// step names nothing. Inline descendants use their complete physical route.
// Fields from other schemas, nested owners, shadowed or tied fields, or
// unexpanded inline declarations return ErrPath. Repeated calls for the same
// field return the same accessor; this bounded cache contains only the root's
// fields, never map keys.
func (s *Schema) AccessField(field *Field) (*Accessor, error) {
	owner, err := indirectShape(s.root)
	failed := err != nil || owner.atomic || owner.Kind() != reflect.Struct || field == nil || !owner.owns(field)
	if failed {
		err = failure("resolve", ErrPath, s.Type(), emptyPath, -1, nil)
		return nil, err
	}
	cached, ok := s.fieldAccess.load(field)
	if ok {
		return cached, nil
	}
	step := path.Field(field.name)
	a := &Accessor{schema: s, path: path.Of(step), steps: []accessStep{{step: step, field: field}}, typ: field.shape.typ}
	a.route = staticRoute(s.root, a.steps, s.engine.settings.limits.MaxDepth)
	// The root's fields bound the map.
	accessField, _ := s.fieldAccess.publish(field, a, keepAll)
	return accessField, nil
}

type accessStep struct {
	step  path.Step
	field *Field
	key   reflect.Value
}

// Accessor is an immutable resolved path. It retains keys supplied in that path,
// but no root instance. An accessor can be reused concurrently with separate values.
type Accessor struct {
	schema *Schema
	path   path.Path
	steps  []accessStep
	typ    reflect.Type
	// route is the steps compiled for a path of struct fields and pointers
	// alone, or nil.
	route []hop
}

// Path returns the immutable resolved path. Supplied keys keep their ordinary
// Go reference semantics for the lifetime of the accessor.
func (a *Accessor) Path() path.Path { return a.path }

// Type returns the declared terminal type, or nil when a dynamic interface must
// be inspected at execution time. Get reports the actual reached type.
func (a *Accessor) Type() reflect.Type { return a.typ }

// ResolveText parses fields, quoted string keys and indexes, then calls Resolve.
// Empty text selects the root. The accessor is not cached; retain it for reuse.
func (s *Schema) ResolveText(text string) (*Accessor, error) {
	p, err := path.Parse(text)
	if err != nil {
		if errors.Is(err, path.ErrLimit) {
			err = failure("resolve", ErrLimit, s.Type(), emptyPath, -1, err)
			return nil, err
		}
		err = failure("resolve", ErrPath, s.Type(), emptyPath, -1, err)
		return nil, err
	}
	accessor, err := s.Resolve(p)
	return accessor, err
}

// Resolve validates all statically known steps. Fields below interfaces are
// checked against the dynamic type during reads and writes. Map entries need
// not exist to resolve. The accessor is not cached; retain it for reuse.
func (s *Schema) Resolve(p path.Path) (*Accessor, error) {
	pLen := p.Len()
	if pLen > s.engine.settings.limits.MaxPathSteps {
		err := failure("resolve", ErrLimit, s.Type(), p, -1, nil)
		return nil, err
	}
	a := &Accessor{schema: s, path: p, steps: make([]accessStep, 0, p.Len())}
	current := s.root
	for i, step := range p.Steps() {
		compiled := accessStep{step: step}
		matched := step.Kind() < path.FieldKind || step.Kind() > path.DerefKind
		if matched {
			err := failure("resolve", ErrPath, nil, p, i, nil)
			return nil, err
		}
		matched = step.Kind() == path.IndexKind && step.Index() < 0
		if matched {
			err := failure("resolve", ErrIndex, nil, p, i, nil)
			return nil, err
		}
		if current != nil {
			var err error
			inputType := current.typ
			current, compiled, err = compileStep(current, step)
			if err != nil {
				err = failure("resolve", err, inputType, p, i, nil)
				return nil, err
			}
		}
		a.steps = append(a.steps, compiled)
	}
	if current != nil {
		a.typ = current.typ
	}
	a.route = staticRoute(s.root, a.steps, s.engine.settings.limits.MaxDepth)
	return a, nil
}

func compileStep(s *Shape, step path.Step) (*Shape, accessStep, error) {
	compiled := accessStep{step: step}
	kind := step.Kind()
	if kind != path.DerefKind {
		var err error
		s, err = indirectShape(s)
		if err != nil {
			return nil, compiled, err
		}
	}
	if s.atomic {
		return nil, compiled, ErrPath
	}
	sKind := s.Kind()
	if sKind == reflect.Interface {
		return nil, compiled, nil
	}
	kind = step.Kind()
	switch kind {
	case path.FieldKind:
		sKind = s.Kind()
		if sKind != reflect.Struct {
			return nil, compiled, ErrPath
		}
		field, ok := s.Lookup(step.Name())
		if !ok {
			return nil, compiled, ErrPath
		}
		compiled.field = field
		return field.shape, compiled, nil
	case path.KeyKind:
		sKind = s.Kind()
		if sKind != reflect.Map {
			return nil, compiled, ErrPath
		}
		key, err := mapKey(step.Key(), s.typ.Key())
		if err != nil {
			return nil, compiled, err
		}
		compiled.key = key
		return s.elem, compiled, nil
	case path.IndexKind:
		matched := s.Kind() != reflect.Slice && s.Kind() != reflect.Array
		if matched {
			return nil, compiled, ErrPath
		}
		matched = s.Kind() == reflect.Array && step.Index() >= s.typ.Len()
		if matched {
			return nil, compiled, ErrIndex
		}
		return s.elem, compiled, nil
	case path.DerefKind:
		sKind = s.Kind()
		if sKind != reflect.Pointer {
			return nil, compiled, ErrPath
		}
		return s.elem, compiled, nil
	}
	return nil, compiled, ErrPath
}

func mapKey(key any, target reflect.Type) (reflect.Value, error) {
	v := reflect.ValueOf(key)
	if !v.IsValid() {
		kind := target.Kind()
		if kind != reflect.Interface {
			return reflect.Value{}, ErrKey
		}
		zero := reflect.Zero(target)
		return zero, nil
	}
	vType := v.Type()
	if !vType.AssignableTo(target) || !v.Comparable() {
		return reflect.Value{}, ErrKey
	}
	// A key containing NaN cannot look itself up in a map.
	if key != key {
		return reflect.Value{}, ErrKey
	}
	return v, nil
}
