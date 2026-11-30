package client

// Document is a JSON document field whose values have type V.
type Document[V any] struct{ name string }

// NewDocument returns the document field named name.
func NewDocument[V any](name string) Document[V] {
	document := Document[V]{name: name}
	return document
}

// Name is the field's name in the grammar.
func (d Document[V]) Name() string { return d.name }

// Eq matches rows whose document equals v.
func (d Document[V]) Eq(v V) Filter {
	eq := condition(d.name, opEq, v)
	return eq
}

// Ne matches rows whose document differs from v.
func (d Document[V]) Ne(v V) Filter {
	ne := condition(d.name, opNe, v)
	return ne
}

// Contains matches rows whose document contains v: every member v encodes,
// at any depth, is in the document with the same value.
func (d Document[V]) Contains(v V) Filter {
	contains := condition(d.name, opContains, v)
	return contains
}

// HasKey matches rows whose document has the top-level member key.
func (d Document[V]) HasKey(key string) Filter {
	hasKey := condition(d.name, opHasKey, key)
	return hasKey
}

// Null matches rows whose document is null.
func (d Document[V]) Null() Filter {
	null := isNull(d.name)
	return null
}

// NotNull matches rows whose document is not null.
func (d Document[V]) NotNull() Filter {
	null := notNull(d.name)
	return null
}

// Elements is a JSON array of objects whose element members the server
// declares; Some and None test one element against a filter over them.
type Elements[V any] struct{ Document[V] }

// NewElements returns the element array named name.
func NewElements[V any](name string) Elements[V] {
	e := Elements[V]{NewDocument[V](name)}
	return e
}

// Some matches rows with an element that f matches. f's fields are the
// element's members.
func (e Elements[V]) Some(f Filter) Filter {
	some := nested(e.name, opSome, f)
	return some
}

// None matches rows with no element that f matches.
func (e Elements[V]) None(f Filter) Filter {
	none := nested(e.name, opNone, f)
	return none
}

// Relation is a to-many relation, has-many or many-to-many, whose target
// keys have type K. Its key comparisons (Eq, In, Null, ...) ask whether a
// related row has that key; Some and None filter by the target's fields.
type Relation[K any] struct{ Field[K] }

// NewRelation returns the relation named name.
func NewRelation[K any](name string) Relation[K] {
	relation := Relation[K]{NewField[K](name)}
	return relation
}

// Some matches rows with a related row that f matches. f's fields are the
// target's; the empty filter matches rows with any related row.
func (r Relation[K]) Some(f Filter) Filter {
	some := nested(r.name, opSome, f)
	return some
}

// None matches rows with no related row that f matches; the empty filter
// matches rows with no related row.
func (r Relation[K]) None(f Filter) Filter {
	none := nested(r.name, opNone, f)
	return none
}

// Replace sets the relation's members to keys, as a JSON Patch operation.
func (r Relation[K]) Replace(keys ...K) Operation {
	operation := Replace(Pointer(r.name), list(keys))
	return operation
}

// Add adds keys to the relation's members, as a JSON Patch operation.
func (r Relation[K]) Add(keys ...K) Operation {
	operation := Add(Pointer(r.name), list(keys))
	return operation
}

// Remove removes keys from the relation's members, as a JSON Patch
// operation. Unlike Remove of a path, it carries the keys.
func (r Relation[K]) Remove(keys ...K) Operation {
	operation := valued(patchRemove, Pointer(r.name), list(keys))
	return operation
}

// Reference is a to-one (belongs-to) relation whose target key has type K.
// Is and IsNot filter by the target's fields.
type Reference[K any] struct{ Field[K] }

// NewReference returns the reference named name.
func NewReference[K any](name string) Reference[K] {
	reference := Reference[K]{NewField[K](name)}
	return reference
}

// Is matches rows whose referenced row f matches. f's fields are the
// target's.
func (r Reference[K]) Is(f Filter) Filter {
	matched := nested(r.name, opIs, f)
	return matched
}

// IsNot matches rows whose referenced row f does not match, or that
// reference none.
func (r Reference[K]) IsNot(f Filter) Filter {
	isNot := nested(r.name, opIsNot, f)
	return isNot
}
