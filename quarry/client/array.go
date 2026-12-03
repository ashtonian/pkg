package client

// Array is T's array of scalars of type E whose elements compare for
// equality and membership: keys, enums, booleans. Contains and the NULL
// tests take the array whole; Some and None test its elements, one at a
// time, against a condition built from Element.
//
// An array declared as a document member holds, as its value, its elements
// of type E: elements of another JSON kind are no elements, and a member
// with none is null.
type Array[T, E any] struct{ name string }

// NewArray returns T's array named name.
func NewArray[T, E any](name string) Array[T, E] {
	array := Array[T, E]{name: name}
	return array
}

// ArrayElement is the row type of the conditions on an array's element of
// type E: an array's Element builds them, And, Or and Not combine them, and
// its Some and None take them. They name no field, so a list's filter and a
// row's conditions take none.
type ArrayElement[E any] struct{}

// Name is the field's name in the grammar.
func (a Array[T, E]) Name() string { return a.name }

// Element is the array's element. Its comparisons, combined by And, Or and
// Not, build the conditions Some and None take.
func (a Array[T, E]) Element() Field[ArrayElement[E], E] {
	return Field[ArrayElement[E], E]{}
}

// Contains matches rows whose array holds every one of es. Contains of
// nothing matches every row whose array is not null.
func (a Array[T, E]) Contains(es ...E) Cond[T] {
	contains := condition[T](a.name, opContains, list(es))
	return contains
}

// Null matches rows whose array is null.
func (a Array[T, E]) Null() Cond[T] {
	null := isNull[T](a.name)
	return null
}

// NotNull matches rows whose array is not null.
func (a Array[T, E]) NotNull() Cond[T] {
	null := notNull[T](a.name)
	return null
}

// Append appends e to the array, as a JSON Patch operation (array_append).
// The server takes it on an array column, not on a document member.
func (a Array[T, E]) Append(e E) Operation {
	operation := Append(Pointer(a.name), e)
	return operation
}

// Some matches rows with an element c holds for, every comparison in c
// holding for that one element. The empty filter matches rows with any
// element.
func (a Array[T, E]) Some(c Cond[ArrayElement[E]]) Cond[T] {
	some := nested[T](a.name, opSome, c)
	return some
}

// None matches rows with no element c holds for. The empty filter matches
// rows with no element.
func (a Array[T, E]) None(c Cond[ArrayElement[E]]) Cond[T] {
	none := nested[T](a.name, opNone, c)
	return none
}

// Every matches rows with no element c is not true for: an element c is
// unknown on fails it, as one c is false on does. A row with no element
// matches. The empty filter is ErrEmptyEvery.
func (a Array[T, E]) Every(c Cond[ArrayElement[E]]) Cond[T] {
	quantified := every[T](a.name, c)
	return quantified
}

// OrderedArray is an Array whose elements have an order: numbers,
// decimals, timestamps.
type OrderedArray[T, E any] struct{ Array[T, E] }

// NewOrderedArray returns T's ordered array named name.
func NewOrderedArray[T, E any](name string) OrderedArray[T, E] {
	orderedArray := OrderedArray[T, E]{NewArray[T, E](name)}
	return orderedArray
}

// Element is the array's element; see Array.Element.
func (a OrderedArray[T, E]) Element() Ordered[ArrayElement[E], E] {
	return Ordered[ArrayElement[E], E]{}
}

// TextArray is an Array of strings, whose elements match by pattern and
// substring as well.
type TextArray[T any] struct{ OrderedArray[T, string] }

// NewTextArray returns T's text array named name.
func NewTextArray[T any](name string) TextArray[T] {
	textArray := TextArray[T]{NewOrderedArray[T, string](name)}
	return textArray
}

// Element is the array's element; see Array.Element.
func (a TextArray[T]) Element() Text[ArrayElement[string]] {
	return Text[ArrayElement[string]]{}
}
