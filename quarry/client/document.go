package client

// Document is T's JSON document field whose values have type V.
type Document[T, V any] struct{ name string }

// NewDocument returns T's document field named name.
func NewDocument[T, V any](name string) Document[T, V] {
	document := Document[T, V]{name: name}
	return document
}

// Name is the field's name in the grammar.
func (d Document[T, V]) Name() string { return d.name }

// Eq matches rows whose document equals v.
func (d Document[T, V]) Eq(v V) Cond[T] {
	eq := condition[T](d.name, opEq, v)
	return eq
}

// Ne matches rows whose document differs from v.
func (d Document[T, V]) Ne(v V) Cond[T] {
	ne := condition[T](d.name, opNe, v)
	return ne
}

// Contains matches rows whose document contains v: every member v encodes,
// at any depth, is in the document with the same value.
func (d Document[T, V]) Contains(v V) Cond[T] {
	contains := condition[T](d.name, opContains, v)
	return contains
}

// HasKey matches rows whose document has the top-level member key.
func (d Document[T, V]) HasKey(key string) Cond[T] {
	hasKey := condition[T](d.name, opHasKey, key)
	return hasKey
}

// Null matches rows whose document is null.
func (d Document[T, V]) Null() Cond[T] {
	null := isNull[T](d.name)
	return null
}

// NotNull matches rows whose document is not null.
func (d Document[T, V]) NotNull() Cond[T] {
	null := notNull[T](d.name)
	return null
}

// Elements is T's JSON array of objects whose element members the server
// declares, with values of type V; Some, None and Every test one element
// against a condition of E, the element, whose fields are the element's
// members.
type Elements[T, E, V any] struct{ Document[T, V] }

// NewElements returns T's element array named name.
func NewElements[T, E, V any](name string) Elements[T, E, V] {
	e := Elements[T, E, V]{NewDocument[T, V](name)}
	return e
}

// Some matches rows with an element that c matches.
func (e Elements[T, E, V]) Some(c Cond[E]) Cond[T] {
	some := nested[T](e.name, opSome, c)
	return some
}

// None matches rows with no element that c matches.
func (e Elements[T, E, V]) None(c Cond[E]) Cond[T] {
	none := nested[T](e.name, opNone, c)
	return none
}

// Every matches rows with no element c is not true for, a row with no
// element included. The empty filter is ErrEmptyEvery.
func (e Elements[T, E, V]) Every(c Cond[E]) Cond[T] {
	quantified := every[T](e.name, c)
	return quantified
}

// Relation is T's to-many relation, has-many or many-to-many, to the rows
// of R, whose keys have type K. Its key comparisons (Eq, In, Null, ...) ask
// whether a related row has that key; Some, None and Every filter by R's
// fields.
type Relation[T, R, K any] struct{ Field[T, K] }

// NewRelation returns T's relation to R named name.
func NewRelation[T, R, K any](name string) Relation[T, R, K] {
	relation := Relation[T, R, K]{NewField[T, K](name)}
	return relation
}

// Some matches rows with a related row that c matches; the empty filter
// matches rows with any related row.
func (r Relation[T, R, K]) Some(c Cond[R]) Cond[T] {
	some := nested[T](r.name, opSome, c)
	return some
}

// None matches rows with no related row that c matches; the empty filter
// matches rows with no related row.
func (r Relation[T, R, K]) None(c Cond[R]) Cond[T] {
	none := nested[T](r.name, opNone, c)
	return none
}

// Every matches rows with no visible related row c is not true for: a
// related row c is unknown on (a NULL it compares) fails it, as one c is
// false on does. A row with no related row matches; And it with
// r.NotNull() to require one. The empty filter is ErrEmptyEvery.
func (r Relation[T, R, K]) Every(c Cond[R]) Cond[T] {
	quantified := every[T](r.name, c)
	return quantified
}

// Replace sets the relation's members to keys, as a JSON Patch operation.
func (r Relation[T, R, K]) Replace(keys ...K) Operation {
	operation := Replace(Pointer(r.name), list(keys))
	return operation
}

// Add adds keys to the relation's members, as a JSON Patch operation.
func (r Relation[T, R, K]) Add(keys ...K) Operation {
	operation := Add(Pointer(r.name), list(keys))
	return operation
}

// Remove removes keys from the relation's members, as a JSON Patch
// operation. Unlike Remove of a path, it carries the keys.
func (r Relation[T, R, K]) Remove(keys ...K) Operation {
	operation := valued(patchRemove, Pointer(r.name), list(keys))
	return operation
}

// Reference is T's to-one (belongs-to) relation to the rows of R, whose
// key has type K. Is and IsNot filter by R's fields.
type Reference[T, R, K any] struct{ Field[T, K] }

// NewReference returns T's reference to R named name.
func NewReference[T, R, K any](name string) Reference[T, R, K] {
	reference := Reference[T, R, K]{NewField[T, K](name)}
	return reference
}

// Is matches rows whose referenced row c matches.
func (r Reference[T, R, K]) Is(c Cond[R]) Cond[T] {
	matched := nested[T](r.name, opIs, c)
	return matched
}

// IsNot matches rows whose referenced row c does not match, or that
// reference none.
func (r Reference[T, R, K]) IsNot(c Cond[R]) Cond[T] {
	isNot := nested[T](r.name, opIsNot, c)
	return isNot
}
