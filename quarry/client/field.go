package client

// The field types follow the operators each value type can declare on the
// server. A field the server declares with fewer operators refuses the
// others (E2072), as it refuses any operator it does not allow.

// Field is a filterable field whose values have type V, compared for
// equality, membership and null: a key, an enum, a boolean.
type Field[V any] struct{ name string }

// NewField returns the field named name.
func NewField[V any](name string) Field[V] {
	field := Field[V]{name: name}
	return field
}

// Name is the field's name in the grammar.
func (f Field[V]) Name() string { return f.name }

// Eq matches rows whose field equals v.
func (f Field[V]) Eq(v V) Filter {
	eq := condition(f.name, opEq, v)
	return eq
}

// Ne matches rows whose field differs from v.
func (f Field[V]) Ne(v V) Filter {
	ne := condition(f.name, opNe, v)
	return ne
}

// In matches rows whose field is one of vs.
func (f Field[V]) In(vs ...V) Filter {
	matched := condition(f.name, opIn, list(vs))
	return matched
}

// Nin matches rows whose field is none of vs.
func (f Field[V]) Nin(vs ...V) Filter {
	nin := condition(f.name, opNin, list(vs))
	return nin
}

// Null matches rows whose field is null.
func (f Field[V]) Null() Filter {
	null := isNull(f.name)
	return null
}

// NotNull matches rows whose field is not null.
func (f Field[V]) NotNull() Filter {
	null := notNull(f.name)
	return null
}

func isNull(name string) Filter {
	null := condition(name, opNull, true)
	return null
}
func notNull(name string) Filter {
	null := condition(name, opNotNull, true)
	return null
}

// Ordered is a field whose values have an order: a number, a decimal (any
// type that marshals as its exact text, such as shopspring's), a timestamp.
type Ordered[V any] struct{ Field[V] }

// NewOrdered returns the ordered field named name.
func NewOrdered[V any](name string) Ordered[V] {
	ordered := Ordered[V]{Field[V]{name: name}}
	return ordered
}

// Gt matches rows whose field is greater than v.
func (f Ordered[V]) Gt(v V) Filter {
	gt := condition(f.name, opGt, v)
	return gt
}

// Gte matches rows whose field is at least v.
func (f Ordered[V]) Gte(v V) Filter {
	gte := condition(f.name, opGte, v)
	return gte
}

// Lt matches rows whose field is less than v.
func (f Ordered[V]) Lt(v V) Filter {
	lt := condition(f.name, opLt, v)
	return lt
}

// Lte matches rows whose field is at most v.
func (f Ordered[V]) Lte(v V) Filter {
	lte := condition(f.name, opLte, v)
	return lte
}

// Text is a string field, matched by pattern and substring as well.
type Text struct{ Ordered[string] }

// NewText returns the text field named name.
func NewText(name string) Text {
	text := Text{NewOrdered[string](name)}
	return text
}

// Like matches rows whose field matches the SQL LIKE pattern (% any run, _
// one character, \ escapes).
func (f Text) Like(pattern string) Filter {
	like := condition(f.name, opLike, pattern)
	return like
}

// ILike is Like, ignoring case.
func (f Text) ILike(pattern string) Filter {
	iLike := condition(f.name, opILike, pattern)
	return iLike
}

// Contains matches rows whose field contains s.
func (f Text) Contains(s string) Filter {
	contains := condition(f.name, opContains, s)
	return contains
}

// Time is a timestamp field. Its operands are Moments: an absolute time, or
// one relative to the server's clock.
type Time = Ordered[Moment]

// NewTime returns the timestamp field named name.
func NewTime(name string) Time {
	time := NewOrdered[Moment](name)
	return time
}

// SortKey sorts by a field. A sort-only field is a SortKey; the Sortable
// field types embed one.
type SortKey struct{ key string }

// NewSortKey returns the sort key of the field named name.
func NewSortKey(name string) SortKey {
	sortKey := SortKey{key: name}
	return sortKey
}

// Asc sorts by the field, ascending.
func (k SortKey) Asc() Order {
	asc := Order{field: k.key}
	return asc
}

// Desc sorts by the field, descending.
func (k SortKey) Desc() Order {
	desc := Order{field: k.key, desc: true}
	return desc
}

// SortableField is a Field the server also sorts by.
type SortableField[V any] struct {
	Field[V]
	SortKey
}

// NewSortableField returns the sortable field named name.
func NewSortableField[V any](name string) SortableField[V] {
	sortableField := SortableField[V]{NewField[V](name), NewSortKey(name)}
	return sortableField
}

// SortableOrdered is an Ordered field the server also sorts by.
type SortableOrdered[V any] struct {
	Ordered[V]
	SortKey
}

// NewSortableOrdered returns the sortable ordered field named name.
func NewSortableOrdered[V any](name string) SortableOrdered[V] {
	sortableOrdered := SortableOrdered[V]{NewOrdered[V](name), NewSortKey(name)}
	return sortableOrdered
}

// SortableText is a Text field the server also sorts by.
type SortableText struct {
	Text
	SortKey
}

// NewSortableText returns the sortable text field named name.
func NewSortableText(name string) SortableText {
	sortableText := SortableText{NewText(name), NewSortKey(name)}
	return sortableText
}

// SortableTime is a Time field the server also sorts by.
type SortableTime = SortableOrdered[Moment]

// NewSortableTime returns the sortable timestamp field named name.
func NewSortableTime(name string) SortableTime {
	sortableTime := NewSortableOrdered[Moment](name)
	return sortableTime
}
