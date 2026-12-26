package gowalker

import (
	"errors"
	"math"
	"math/big"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/gowalker/path"
)

type writeSettings struct {
	pointers bool
	maps     bool
	checked  bool
}

// WriteOption configures one write. Allocation and numeric conversion are opt-in.
// The settings pass by value, so applying options does not allocate.
type WriteOption func(writeSettings) writeSettings

// WithPointerAllocation permits creating nil intermediate pointers. A terminal
// pointer is replaced as a pointer; use path.Deref to select its pointee.
func WithPointerAllocation() WriteOption {
	writeOption := func(s writeSettings) writeSettings { s.pointers = true; return s }
	return writeOption
}

// WithMapAllocation permits nil map allocation and creation of missing map
// intermediates. New terminal entries in existing maps need no option. A nil
// interface's dynamic type cannot be inferred, and slices never grow implicitly.
func WithMapAllocation() WriteOption {
	writeOption := func(s writeSettings) writeSettings { s.maps = true; return s }
	return writeOption
}

// WithCheckedNumbers permits Go numeric conversions only when they preserve the
// exact finite value and signed zeros. Exact assignment remains allowed for
// non-finite values. Strings and decoder hooks are outside this option.
func WithCheckedNumbers() WriteOption {
	writeOption := func(s writeSettings) writeSettings { s.checked = true; return s }
	return writeOption
}

// Set infers the declared root T from a non-nil *T destination and writes a
// text path using the default field view. A nil input has no declared type and
// is rejected; use a typed nil or Accessor.SetValue to provide a nil interface.
// It returns nil on success. A core error leaves storage unchanged.
func Set(root any, text string, input any, options ...WriteOption) error {
	v := reflect.ValueOf(root)
	matched := !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil()
	if matched {
		err := failure("set", ErrType, nil, emptyPath, -1, refusedRoot(v, "an untyped nil", "a non-nil pointer"))
		return err
	}
	schema, err := CompileType(v.Type().Elem())
	if err != nil {
		return err
	}
	a, err := schema.ResolveText(text)
	if err != nil {
		return err
	}
	err = a.Set(root, input, options...)
	return err
}

// Set writes through a non-nil *T destination for a schema of T. A schema of
// *Row therefore requires **Row. All fallible preparation finishes before the
// first mutation. Callers exclude concurrent mutation and callback side effects.
func (a *Accessor) Set(root any, input any, options ...WriteOption) error {
	v := reflect.ValueOf(root)
	matched := !v.IsValid() || v.Type() != reflect.PointerTo(a.schema.Type()) || v.IsNil()
	if matched {
		want := "a non-nil *" + TypeText(a.schema.Type())
		err := failure("set", ErrType, a.schema.Type(), a.path, -1, refusedRoot(v, "an untyped nil", want))
		return err
	}
	err := a.SetValue(v.Elem(), reflect.ValueOf(input), options...)
	return err
}

// SetValue takes the exact declared, settable root directly. The input must be a
// valid, accessible value. A core-generated error leaves the graph unchanged,
// including any optional pointer/map allocations. Traversed references retain
// identity; assigning a terminal reference can replace it. Unaddressable
// struct/array owners are copied for writeback.
func (a *Accessor) SetValue(root, input reflect.Value, options ...WriteOption) error {
	slot, settings, err := a.target("set", root, options)
	if err != nil {
		return err
	}
	if !slot.canPut() {
		err = failure("set", ErrAccess, slot.value.Type(), a.path, len(a.steps)-1, nil)
		return err
	}
	prepared, kind, cause := assignment(input, slot.value.Type(), settings.checked)
	if kind != nil {
		err = failure("set", kind, slot.value.Type(), a.path, len(a.steps)-1, cause)
		return err
	}
	slot.put(prepared)
	if slot.flush != nil {
		slot.flush()
	}
	return nil
}

// Locate returns the settable location the accessor reaches in the exact
// declared, settable root, for a caller that writes it itself: a decoder's
// destination, or a row scanner's. It follows the path as SetValue does,
// allocating a nil pointer only with WithPointerAllocation and a nil map only
// with WithMapAllocation, and attaches what it allocated before returning. On
// an error the graph is unchanged. WithCheckedNumbers has no effect.
//
// A location a write through the result would not reach returns ErrAccess:
// a map entry, an interface's dynamic value, or a struct or array that
// SetValue would copy and write back, such as a struct held in a map or an
// interface with no pointer below it.
func (a *Accessor) Locate(root reflect.Value, options ...WriteOption) (reflect.Value, error) {
	slot, _, err := a.target("locate", root, options)
	if err != nil {
		return reflect.Value{}, err
	}
	if slot.detached || slot.key.IsValid() || !slot.value.CanSet() {
		err = failure("locate", ErrAccess, slot.value.Type(), a.path, len(a.steps)-1, nil)
		return reflect.Value{}, err
	}
	if slot.flush != nil {
		slot.flush()
	}
	return slot.value, nil
}

// target follows the steps from root to the terminal slot without changing
// the graph: allocations wait in the slot's flush.
func (a *Accessor) target(op string, root reflect.Value, options []WriteOption) (writeSlot, writeSettings, error) {
	matched := !root.IsValid() || root.Type() != a.schema.Type()
	if matched {
		err := failure(op, ErrType, a.schema.Type(), a.path, -1, refusedValueRoot(root, a.schema.Type()))
		return writeSlot{}, writeSettings{}, err
	}
	if !root.CanSet() {
		err := failure(op, ErrAccess, root.Type(), a.path, -1, nil)
		return writeSlot{}, writeSettings{}, err
	}
	settings, err := writeOptions(options)
	if err != nil {
		err = failure(op, ErrType, root.Type(), a.path, -1, err)
		return writeSlot{}, writeSettings{}, err
	}
	if a.route != nil {
		slot, err := a.targetStatic(op, root, settings)
		return slot, settings, err
	}
	slot := directSlot(root, nil)
	shape := a.schema.root
	for i, compiled := range a.steps {
		var err error
		kind := compiled.step.Kind()
		if kind != path.DerefKind {
			slot, shape, err = a.followWrite(slot, shape, settings, false)
			if err != nil {
				err = failure(op, err, nil, a.path, i, nil)
				return writeSlot{}, settings, err
			}
		}
		if shape.atomic {
			err = failure(op, ErrPath, shape.typ, a.path, i, nil)
			return writeSlot{}, settings, err
		}
		matched = compiled.field == nil && !compiled.key.IsValid() && compiled.step.Kind() != path.DerefKind
		if matched {
			_, compiled, err = compileStep(shape, compiled.step)
			if err != nil {
				err = failure(op, err, shape.typ, a.path, i, nil)
				return writeSlot{}, settings, err
			}
		}
		kind = compiled.step.Kind()
		switch kind {
		case path.FieldKind:
			for _, index := range compiled.field.index {
				slot, shape, err = a.followWrite(slot, shape, settings, true)
				if err != nil {
					err = failure(op, err, nil, a.path, i, nil)
					return writeSlot{}, settings, err
				}
				slot, err = slot.ownedValue()
				if err != nil {
					err = failure(op, err, shape.typ, a.path, i, nil)
					return writeSlot{}, settings, err
				}
				slot = slot.within(slot.value.Field(index))
				shape = shape.declared[index].shape
			}
		case path.KeyKind:
			slot, err = slot.mapEntry(compiled.key, settings.maps, i == len(a.steps)-1)
			if err != nil {
				err = failure(op, err, shape.typ, a.path, i, nil)
				return writeSlot{}, settings, err
			}
			shape = shape.elem
		case path.IndexKind:
			index := compiled.step.Index()
			valueLen := slot.value.Len()
			if index >= valueLen {
				err = failure(op, ErrIndex, shape.typ, a.path, i, nil)
				return writeSlot{}, settings, err
			}
			valueKind := slot.value.Kind()
			if valueKind == reflect.Array {
				slot, err = slot.ownedValue()
				if err != nil {
					err = failure(op, err, shape.typ, a.path, i, nil)
					return writeSlot{}, settings, err
				}
				slot = slot.within(slot.value.Index(compiled.step.Index()))
			} else {
				slot = directSlot(slot.value.Index(compiled.step.Index()), nil)
			}
			shape = shape.elem
		case path.DerefKind:
			slot, shape, err = a.derefWrite(slot, shape, settings, false)
			if err != nil {
				err = failure(op, err, nil, a.path, i, nil)
				return writeSlot{}, settings, err
			}
		}
	}
	return slot, settings, nil
}

var errNilWriteOption = errors.New("a nil WriteOption")

func writeOptions(options []WriteOption) (writeSettings, error) {
	if len(options) == 0 {
		return writeSettings{}, nil
	}
	s := writeSettings{}
	for _, option := range options {
		if option == nil {
			return s, errNilWriteOption
		}
		s = option(s)
	}
	return s, nil
}

// owner/key identify a direct assignment or map entry; flush attaches detached
// owners after the terminal change. Direct locations need no setter closure.
// Following an existing pointer/map/slice drops ancestor writeback: the referenced
// storage is already attached. This also avoids overwriting cyclic ancestors
// with stale copies after a descendant reference has been changed. detached
// marks storage inside such a copy: a write to it after flush is lost.
type writeSlot struct {
	value    reflect.Value
	owner    reflect.Value
	key      reflect.Value
	flush    func()
	detached bool
}

func (s writeSlot) canPut() bool {
	canPut := s.owner.IsValid()
	return canPut
}

func (s writeSlot) put(v reflect.Value) {
	if s.key.IsValid() {
		s.owner.SetMapIndex(s.key, v)
	} else {
		s.owner.Set(v)
	}
}

func directSlot(v reflect.Value, flush func()) writeSlot {
	s := writeSlot{value: v, flush: flush}
	if v.CanSet() {
		s.owner = v
	}
	return s
}

// within is the slot of v, a field or array element of s's storage.
func (s writeSlot) within(v reflect.Value) writeSlot {
	child := directSlot(v, s.flush)
	child.detached = s.detached
	return child
}

func (s writeSlot) ownedValue() (writeSlot, error) {
	if s.value.CanAddr() {
		return s, nil
	}
	if !s.canPut() || !s.value.CanInterface() {
		return writeSlot{}, ErrAccess
	}
	copy := reflect.New(s.value.Type()).Elem()
	copy.Set(s.value)
	owned := directSlot(copy, func() {
		s.put(copy)
		if s.flush != nil {
			s.flush()
		}
	})
	owned.detached = true
	return owned, nil
}

func (s writeSlot) mapEntry(key reflect.Value, allocate, terminal bool) (writeSlot, error) {
	m := s.value
	if !m.CanInterface() {
		return writeSlot{}, ErrAccess
	}
	var flush func()
	if m.IsNil() {
		if !allocate {
			return writeSlot{}, ErrNil
		}
		if !s.canPut() {
			return writeSlot{}, ErrAccess
		}
		m = reflect.MakeMap(m.Type())
		flush = func() {
			s.put(m)
			if s.flush != nil {
				s.flush()
			}
		}
	}
	v := m.MapIndex(key)
	if !v.IsValid() {
		if !terminal && !allocate {
			return writeSlot{}, ErrMissing
		}
		v = reflect.Zero(m.Type().Elem())
	}
	mapEntry := writeSlot{value: v, owner: m, key: key, flush: flush}
	return mapEntry, nil
}

// followWrite is follow for a write, allocating as settings allow.
func (a *Accessor) followWrite(slot writeSlot, shape *Shape, settings writeSettings, inlined bool) (writeSlot, *Shape, error) {
	var initial [8]pointerID
	seen := initial[:0]
	for depth := 0; slot.value.Kind() == reflect.Pointer || slot.value.Kind() == reflect.Interface; depth++ {
		if depth >= a.schema.engine.settings.limits.MaxDepth {
			return writeSlot{}, nil, ErrLimit
		}
		kind := slot.value.Kind()
		if kind == reflect.Pointer && !slot.value.IsNil() {
			id := pointerID{slot.value.Type(), slot.value.Pointer()}
			if slices.Contains(seen, id) {
				return writeSlot{}, nil, ErrPath
			}
			seen = append(seen, id)
		}
		var err error
		slot, shape, err = a.derefWrite(slot, shape, settings, inlined)
		if err != nil {
			return writeSlot{}, nil, err
		}
	}
	return slot, shape, nil
}

func (a *Accessor) derefWrite(slot writeSlot, shape *Shape, settings writeSettings, inlined bool) (writeSlot, *Shape, error) {
	if shape.atomic && !inlined {
		return writeSlot{}, nil, ErrPath
	}
	v := slot.value
	kind := v.Kind()
	switch kind {
	case reflect.Pointer:
		if !v.IsNil() {
			w := directSlot(v.Elem(), nil)
			return w, shape.elem, nil
		}
		if !settings.pointers {
			return writeSlot{}, nil, ErrNil
		}
		if !slot.canPut() {
			return writeSlot{}, nil, ErrAccess
		}
		p := reflect.New(v.Type().Elem())
		pType := p.Type()
		vType := v.Type()
		if pType != vType {
			p = p.Convert(v.Type())
		}
		w := directSlot(p.Elem(), func() {
			slot.put(p)
			if slot.flush != nil {
				slot.flush()
			}
		})
		return w, shape.elem, nil
	case reflect.Interface:
		if v.IsNil() {
			return writeSlot{}, nil, ErrNil
		}
		child, err := a.elementShape(shape, v.Elem())
		if err != nil {
			return writeSlot{}, nil, err
		}
		w := writeSlot{value: v.Elem(), owner: slot.owner, key: slot.key, flush: slot.flush, detached: slot.detached}
		return w, child, nil
	default:
		return writeSlot{}, nil, ErrPath
	}
}

var errUntypedNil = errors.New("the input is an untyped nil")

// assignment prepares input for a location of type target: the result has that
// type or, when target is an interface, one that implements it. When it
// refuses, kind is the sentinel that classifies the failure and cause names the
// input's type, never its value, which can be a secret.
func assignment(input reflect.Value, target reflect.Type, checked bool) (prepared reflect.Value, kind, cause error) {
	if !input.IsValid() {
		return reflect.Value{}, ErrType, errUntypedNil
	}
	if !input.CanInterface() {
		return reflect.Value{}, ErrAccess, nil
	}
	inputType := input.Type()
	if inputType.AssignableTo(target) {
		targetKind := target.Kind()
		if inputType == target || targetKind == reflect.Interface {
			return input, nil, nil
		}
		// A slot inside an interface is stored through the interface, which
		// would take the input's own type in place of the one it holds.
		held := input.Convert(target)
		return held, nil, nil
	}
	converted, exact := convertNumber(input, target)
	if checked && exact {
		return converted, nil, nil
	}
	refused := "the input is " + TypeText(inputType)
	if checked {
		cause = errors.New(refused)
		return reflect.Value{}, ErrConversion, cause
	}
	if exact {
		refused += "; WithCheckedNumbers allows exact numeric conversion"
	}
	cause = errors.New(refused)
	return reflect.Value{}, ErrType, cause
}

// convertNumber converts a number to target, and reports whether target is
// numeric and holds exactly the same value.
func convertNumber(input reflect.Value, target reflect.Type) (reflect.Value, bool) {
	matched := !numeric(input.Kind()) || !numeric(target.Kind()) || !input.Type().ConvertibleTo(target)
	if matched {
		return reflect.Value{}, false
	}
	before, ok := exactNumber(input)
	if !ok {
		return reflect.Value{}, false
	}
	// Numeric conversions are defined even when they overflow or round. Compare
	// exact values before accepting the prepared result; round trips through a
	// float64 would lose information for large integers.
	converted := input.Convert(target)
	after, ok := exactNumber(converted)
	matched = !ok || before.real.Cmp(after.real) != 0 || before.imag.Cmp(after.imag) != 0 || before.realNegativeZero != after.realNegativeZero || before.imagNegativeZero != after.imagNegativeZero
	if matched {
		return reflect.Value{}, false
	}
	return converted, true
}

func numeric(kind reflect.Kind) bool {
	ok := kind >= reflect.Int && kind <= reflect.Complex128
	return ok
}

type number struct {
	real, imag                         *big.Rat
	realNegativeZero, imagNegativeZero bool
}

func exactNumber(v reflect.Value) (number, bool) {
	n := number{real: new(big.Rat), imag: new(big.Rat)}
	kind := v.Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n.real.SetInt64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n.real.SetInt(new(big.Int).SetUint64(v.Uint()))
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		setFloat64 := n.real.SetFloat64(f)
		if setFloat64 == nil {
			return number{}, false
		}
		n.realNegativeZero = f == 0 && math.Signbit(f)
	case reflect.Complex64, reflect.Complex128:
		c := v.Complex()
		matched := n.real.SetFloat64(real(c)) == nil || n.imag.SetFloat64(imag(c)) == nil
		if matched {
			return number{}, false
		}
		n.realNegativeZero = real(c) == 0 && math.Signbit(real(c))
		n.imagNegativeZero = imag(c) == 0 && math.Signbit(imag(c))
	default:
		return number{}, false
	}
	return n, true
}
