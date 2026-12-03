package client

import (
	"encoding/json"
	"errors"
	"fmt"
)

var (
	// ErrEmptyOr reports an Or of no filters. A disjunction of nothing
	// matches no row, which the grammar cannot express.
	ErrEmptyOr = errors.New("client: Or needs at least one filter")
	// ErrNegatedEmpty reports Not of the empty filter, which would match no
	// row; the grammar cannot express that either.
	ErrNegatedEmpty = errors.New("client: Not of the empty filter matches nothing")
	// ErrEmptyEvery reports Every of the empty filter, which every related
	// row or element satisfies, so it would match every row; the server
	// refuses it (E2086).
	ErrEmptyEvery = errors.New("client: Every of the empty filter matches every row")
	// ErrOperand reports an operand the grammar has no spelling for: a
	// non-finite number, a distance that is not positive, a relative time
	// finer than a second (ErrSubSecond), or a value encoding/json cannot
	// encode. It wraps the cause.
	ErrOperand = errors.New("client: an operand the grammar cannot express")
)

// Cond is a filter expression over the rows of type T in quarry's request
// grammar, sent as a list's filter parameter. The zero value matches every
// row. Conditions are immutable: T's field handles build them, and And, Or
// and Not combine conditions of one row type. A relation's Some, None and
// Every, and a reference's Is and IsNot, take conditions of the target's
// row; an array's Some, None and Every take conditions on its element
// (ArrayElement), which name no field.
//
// A condition the grammar cannot express (an Or of nothing, Not of the empty
// filter, an operand with no spelling in it) carries its error from the
// moment it is built, and encoding it returns that error.
type Cond[T any] struct {
	n   *node
	err error
}

// node is a condition ({field: {op: operand}}) or a logical node ($and and
// $or over children, $not over one child). A condition on an array's
// element names no field ({op: operand}). The operand is encoded when the
// condition is built, so an operand that cannot be encoded is the filter's
// error at once and a filter never aliases the caller's values.
type node struct {
	op       string
	field    string
	operand  json.RawMessage
	children []*node
}

// The operators the builders write, as the server's filter grammar
// (quarry/filter's operator table) names them; quarry's client conformance
// tests read the requests this module records (quarry's
// testdata/client_requests.json) with the server's parser.
const (
	opAnd = "$and"
	opOr  = "$or"
	opNot = "$not"

	opEq         = "$eq"
	opNe         = "$ne"
	opGt         = "$gt"
	opGte        = "$gte"
	opLt         = "$lt"
	opLte        = "$lte"
	opIn         = "$in"
	opNin        = "$nin"
	opLike       = "$like"
	opILike      = "$ilike"
	opContains   = "$contains"
	opHasKey     = "$has_key"
	opNull       = "$null"
	opNotNull    = "$not_null"
	opSome       = "$some"
	opNone       = "$none"
	opEvery      = "$every"
	opIs         = "$is"
	opIsNot      = "$is_not"
	opNear       = "$near"
	opWithin     = "$within"
	opIntersects = "$intersects"
)

// IsZero reports whether c is the empty filter, which matches every row.
func (c Cond[T]) IsZero() bool {
	isZero := c.n == nil && c.err == nil
	return isZero
}

// Err is the error c carries, if the grammar cannot express it.
func (c Cond[T]) Err() error { return c.err }

// MarshalJSON encodes c as a filter document: {} for the empty filter.
func (c Cond[T]) MarshalJSON() ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	data, err := json.Marshal(c.n.document())
	return data, err
}

func (n *node) document() any {
	if n == nil {
		return map[string]any{}
	}
	switch n.op {
	case opAnd, opOr:
		items := make([]any, len(n.children))
		for i, c := range n.children {
			items[i] = c.document()
		}
		document := map[string]any{n.op: items}
		return document
	case opNot:
		document := map[string]any{opNot: n.children[0].document()}
		return document
	}
	if n.field == "" {
		document := map[string]any{n.op: n.operand}
		return document
	}
	document := map[string]any{n.field: map[string]any{n.op: n.operand}}
	return document
}

// And matches the rows every condition matches; And of no conditions is the
// empty filter. Nested Ands are flattened, so a filter built up in a loop
// stays within the server's nesting depth.
func And[T any](conds ...Cond[T]) Cond[T] {
	var kept []*node
	for _, c := range conds {
		switch {
		case c.err != nil:
			return c
		case c.n == nil:
			continue
		case c.n.op == opAnd:
			kept = append(kept, c.n.children...)
		default:
			kept = append(kept, c.n)
		}
	}
	and := logical[T](opAnd, kept)
	return and
}

// Or matches the rows any condition matches. An Or holding the empty filter
// matches every row; an Or of no conditions is ErrEmptyOr. Nested Ors are
// flattened, as And's are.
func Or[T any](conds ...Cond[T]) Cond[T] {
	if len(conds) == 0 {
		invalid := Cond[T]{err: ErrEmptyOr}
		return invalid
	}
	var kept []*node
	matchesAll := false
	for _, c := range conds {
		switch {
		case c.err != nil:
			return c
		case c.n == nil:
			matchesAll = true
		case c.n.op == opOr:
			kept = append(kept, c.n.children...)
		default:
			kept = append(kept, c.n)
		}
	}
	if matchesAll {
		return Cond[T]{}
	}
	or := logical[T](opOr, kept)
	return or
}

// Not matches the rows c does not. Not of the empty filter is
// ErrNegatedEmpty.
func Not[T any](c Cond[T]) Cond[T] {
	switch {
	case c.err != nil:
		return c
	case c.n == nil:
		invalid := Cond[T]{err: ErrNegatedEmpty}
		return invalid
	}
	negated := Cond[T]{n: &node{op: opNot, children: []*node{c.n}}}
	return negated
}

func logical[T any](op string, children []*node) Cond[T] {
	switch len(children) {
	case 0:
		return Cond[T]{}
	case 1:
		only := Cond[T]{n: children[0]}
		return only
	}
	combined := Cond[T]{n: &node{op: op, children: children}}
	return combined
}

func condition[T any](field, op string, operand any) Cond[T] {
	raw, err := json.Marshal(operand)
	if err != nil {
		invalid := Cond[T]{err: fmt.Errorf("%w: %s %s: %w", ErrOperand, field, op, err)}
		return invalid
	}
	c := Cond[T]{n: &node{field: field, op: op, operand: raw}}
	return c
}

// nested is a condition on T's field whose operand is a condition of R: a
// related row, a document array's element or a scalar array's element.
func nested[T, R any](field, op string, c Cond[R]) Cond[T] {
	if c.err != nil {
		invalid := Cond[T]{err: c.err}
		return invalid
	}
	matched := condition[T](field, op, c)
	return matched
}

// every is nested's `$every`: the empty filter is ErrEmptyEvery.
func every[T, R any](field string, c Cond[R]) Cond[T] {
	if c.err == nil && c.n == nil {
		invalid := Cond[T]{err: ErrEmptyEvery}
		return invalid
	}
	quantified := nested[T](field, opEvery, c)
	return quantified
}

// list encodes no values as [] rather than null, and copies vs, so a value
// built from it never shares the caller's backing array.
func list[V any](vs []V) []V {
	values := append(make([]V, 0, len(vs)), vs...)
	return values
}
