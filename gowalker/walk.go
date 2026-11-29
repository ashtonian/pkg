package gowalker

import (
	"errors"
	"reflect"
)

// Control governs traversal after a callback. Stop succeeds without emitting
// further callbacks. SkipChildren still emits a Leave when leave events are on.
type Control uint8

const (
	Continue Control = iota
	SkipChildren
	Stop
)

// VisitKind distinguishes entry/leave events from terminal recursion references.
// Reference is emitted by type walking; Cycle by value walking. Neither has a
// paired Leave. Stop or callback errors can leave ancestor entries unpaired.
type VisitKind uint8

const (
	Enter VisitKind = iota
	Leave
	Reference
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
	less      func(reflect.Value, reflect.Value) bool
	declared  bool
}

// WalkOption configures a single traversal, without changing the engine's view.
type WalkOption func(*walkSettings) error

// WithWalkLimits replaces the complete depth/node budget for one traversal.
func WithWalkLimits(limits WalkLimits) WalkOption {
	walkOption := func(s *walkSettings) error {
		if limits.MaxDepth < 0 || limits.MaxNodes < 1 {
			return ErrLimit
		}
		s.limits = limits
		return nil
	}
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
func WithUnorderedMaps() WalkOption {
	walkOption := func(s *walkSettings) error { s.unordered = true; return nil }
	return walkOption
}

// WithMapKeyOrder supplies a strict weak ordering for non-string map keys. String
// map keys use lexical order regardless of this option. The comparator must not
// mutate traversed values. Panics/side effects in callbacks are caller behavior.
func WithMapKeyOrder(less func(reflect.Value, reflect.Value) bool) WalkOption {
	walkOption := func(s *walkSettings) error {
		if less == nil {
			return ErrKey
		}
		s.less = less
		return nil
	}
	return walkOption
}

func walkOptions(options []WalkOption) (walkSettings, error) {
	if len(options) == 0 {
		w := walkSettings{limits: DefaultWalkLimits()}
		return w, nil
	}
	s := walkSettings{limits: DefaultWalkLimits()}
	for _, option := range options {
		if option == nil {
			return s, ErrType
		}
		err := option(&s)
		if err != nil {
			return s, err
		}
	}
	if s.unordered && s.less != nil {
		return s, ErrKey
	}
	return s, nil
}

var errWalkStopped = errors.New("walk stopped")

func controlError(control Control) error {
	switch control {
	case Continue, SkipChildren:
		return nil
	case Stop:
		return errWalkStopped
	default:
		return ErrType
	}
}
