package client

import "strings"

// Order is one sort key of T's rows and its direction, from a SortKey's Asc
// or Desc.
type Order[T any] struct {
	field string
	desc  bool
}

// String is the order as the sort parameter spells it: field, or -field.
func (o Order[T]) String() string {
	if o.desc {
		s := "-" + o.field
		return s
	}
	return o.field
}

// Sort is a list of T's sort order, most significant key first.
type Sort[T any] []Order[T]

// String is the sort parameter: the orders joined by commas.
func (s Sort[T]) String() string {
	parts := make([]string, len(s))
	for i, o := range s {
		parts[i] = o.String()
	}
	joined := strings.Join(parts, ",")
	return joined
}
