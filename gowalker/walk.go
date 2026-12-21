package gowalker

import (
	"errors"
	"reflect"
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
