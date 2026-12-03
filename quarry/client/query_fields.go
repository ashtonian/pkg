package client

// FacetField names a facetable field of T with bucket keys of type V.
type FacetField[T, V any] string

// FacetField identifies the facet on a generated or hand-written catalog.
func (f FacetField[T, V]) FacetField() FacetField[T, V] { return f }

// IncludeField names a relation whose keys a list of T may include.
type IncludeField[T any] string

// IncludeField identifies an includable relation.
func (f IncludeField[T]) IncludeField() IncludeField[T] { return f }

// ExpandField names a relation whose rows a list of T may expand.
type ExpandField[T any] string

// ExpandField identifies an expandable relation.
func (f ExpandField[T]) ExpandField() ExpandField[T] { return f }
