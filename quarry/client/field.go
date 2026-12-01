package client

// The field types follow the operators each value type can declare on the
// server. A field the server declares with fewer operators refuses the
// others (E2072), as it refuses any operator it does not allow.
//
// Every handle carries the row type T of the resource it belongs to, the
// row as the SDK declares it, and builds conditions of that row (Cond[T]):
// a condition on another resource's field does not compile where one of T
// is asked for.

// Field is a filterable field of T whose values have type V, compared for
// equality, membership and null: a key, an enum, a boolean.
type Field[T, V any] struct{ name string }

// NewField returns T's field named name.
func NewField[T, V any](name string) Field[T, V] {
	field := Field[T, V]{name: name}
	return field
}

// Name is the field's name in the grammar.
func (f Field[T, V]) Name() string { return f.name }

// Eq matches rows whose field equals v.
func (f Field[T, V]) Eq(v V) Cond[T] {
	eq := condition[T](f.name, opEq, v)
	return eq
}

// Ne matches rows whose field differs from v.
func (f Field[T, V]) Ne(v V) Cond[T] {
	ne := condition[T](f.name, opNe, v)
	return ne
}

// In matches rows whose field is one of vs.
func (f Field[T, V]) In(vs ...V) Cond[T] {
	matched := condition[T](f.name, opIn, list(vs))
	return matched
}

// Nin matches rows whose field is none of vs.
func (f Field[T, V]) Nin(vs ...V) Cond[T] {
	nin := condition[T](f.name, opNin, list(vs))
	return nin
}

// Null matches rows whose field is null.
func (f Field[T, V]) Null() Cond[T] {
	null := isNull[T](f.name)
	return null
}

// NotNull matches rows whose field is not null.
func (f Field[T, V]) NotNull() Cond[T] {
	null := notNull[T](f.name)
	return null
}

func isNull[T any](name string) Cond[T] {
	null := condition[T](name, opNull, true)
	return null
}

func notNull[T any](name string) Cond[T] {
	null := condition[T](name, opNotNull, true)
	return null
}

// Ordered is a field whose values have an order: a number, a decimal (any
// type that marshals as its exact text, such as shopspring's), a timestamp.
type Ordered[T, V any] struct{ Field[T, V] }

// NewOrdered returns T's ordered field named name.
func NewOrdered[T, V any](name string) Ordered[T, V] {
	ordered := Ordered[T, V]{Field[T, V]{name: name}}
	return ordered
}

// Gt matches rows whose field is greater than v.
func (f Ordered[T, V]) Gt(v V) Cond[T] {
	gt := condition[T](f.name, opGt, v)
	return gt
}

// Gte matches rows whose field is at least v.
func (f Ordered[T, V]) Gte(v V) Cond[T] {
	gte := condition[T](f.name, opGte, v)
	return gte
}

// Lt matches rows whose field is less than v.
func (f Ordered[T, V]) Lt(v V) Cond[T] {
	lt := condition[T](f.name, opLt, v)
	return lt
}

// Lte matches rows whose field is at most v.
func (f Ordered[T, V]) Lte(v V) Cond[T] {
	lte := condition[T](f.name, opLte, v)
	return lte
}

// Text is a string field of T, matched by pattern and substring as well.
type Text[T any] struct{ Ordered[T, string] }

// NewText returns T's text field named name.
func NewText[T any](name string) Text[T] {
	text := Text[T]{NewOrdered[T, string](name)}
	return text
}

// Like matches rows whose field matches the SQL LIKE pattern (% any run, _
// one character, \ escapes).
func (f Text[T]) Like(pattern string) Cond[T] {
	like := condition[T](f.name, opLike, pattern)
	return like
}

// ILike is Like, ignoring case.
func (f Text[T]) ILike(pattern string) Cond[T] {
	iLike := condition[T](f.name, opILike, pattern)
	return iLike
}

// Contains matches rows whose field contains s.
func (f Text[T]) Contains(s string) Cond[T] {
	contains := condition[T](f.name, opContains, s)
	return contains
}

// Time is a timestamp field of T. Its operands are Moments: an absolute
// time, or one relative to the server's clock.
type Time[T any] = Ordered[T, Moment]

// NewTime returns T's timestamp field named name.
func NewTime[T any](name string) Time[T] {
	time := NewOrdered[T, Moment](name)
	return time
}

// SortKey sorts T's rows by a field. A sort-only field is a SortKey; the
// Sortable field types embed one.
type SortKey[T any] struct{ key string }

// NewSortKey returns the sort key of T's field named name.
func NewSortKey[T any](name string) SortKey[T] {
	sortKey := SortKey[T]{key: name}
	return sortKey
}

// Asc sorts by the field, ascending.
func (k SortKey[T]) Asc() Order[T] {
	asc := Order[T]{field: k.key}
	return asc
}

// Desc sorts by the field, descending.
func (k SortKey[T]) Desc() Order[T] {
	desc := Order[T]{field: k.key, desc: true}
	return desc
}

// SortableField is a Field the server also sorts by.
type SortableField[T, V any] struct {
	Field[T, V]
	SortKey[T]
}

// NewSortableField returns T's sortable field named name.
func NewSortableField[T, V any](name string) SortableField[T, V] {
	sortableField := SortableField[T, V]{NewField[T, V](name), NewSortKey[T](name)}
	return sortableField
}

// SortableOrdered is an Ordered field the server also sorts by.
type SortableOrdered[T, V any] struct {
	Ordered[T, V]
	SortKey[T]
}

// NewSortableOrdered returns T's sortable ordered field named name.
func NewSortableOrdered[T, V any](name string) SortableOrdered[T, V] {
	sortableOrdered := SortableOrdered[T, V]{NewOrdered[T, V](name), NewSortKey[T](name)}
	return sortableOrdered
}

// SortableText is a Text field the server also sorts by.
type SortableText[T any] struct {
	Text[T]
	SortKey[T]
}

// NewSortableText returns T's sortable text field named name.
func NewSortableText[T any](name string) SortableText[T] {
	sortableText := SortableText[T]{NewText[T](name), NewSortKey[T](name)}
	return sortableText
}

// SortableTime is a Time field the server also sorts by.
type SortableTime[T any] = SortableOrdered[T, Moment]

// NewSortableTime returns T's sortable timestamp field named name.
func NewSortableTime[T any](name string) SortableTime[T] {
	sortableTime := NewSortableOrdered[T, Moment](name)
	return sortableTime
}
