package quarry

import "github.com/ashtonian/pkg/quarry/client"

// The query vocabulary is quarry/client's: the field handles a catalog
// declares for a resource's row type T, the conditions they build and the
// sort orders. These aliases name the same types, so a condition server
// code builds is the value the Go client sends, and one of another
// resource's rows does not compile where T's is asked for.
//
// Two of the client's names are this package's own: client.Relation, a
// to-many relation's handle, is not Relation, a declared relation, and
// client.Operation, a JSON Patch operation, is not Operation, a request's
// kind. Server code names those two through quarry/client.
type (
	// Cond is a condition on T's rows (client.Cond).
	Cond[T any] = client.Cond[T]
	// Field is T's field with values of type V (client.Field).
	Field[T, V any] = client.Field[T, V]
	// Ordered is T's field whose values have an order (client.Ordered).
	Ordered[T, V any] = client.Ordered[T, V]
	// Text is T's string field (client.Text).
	Text[T any] = client.Text[T]
	// Time is T's timestamp field (client.Time).
	Time[T any] = client.Time[T]
	// SortKey sorts T's rows by a field (client.SortKey).
	SortKey[T any] = client.SortKey[T]
	// SortableField is a Field T's rows also sort by (client.SortableField).
	SortableField[T, V any] = client.SortableField[T, V]
	// SortableOrdered is an Ordered field T's rows also sort by
	// (client.SortableOrdered).
	SortableOrdered[T, V any] = client.SortableOrdered[T, V]
	// SortableText is a Text field T's rows also sort by
	// (client.SortableText).
	SortableText[T any] = client.SortableText[T]
	// SortableTime is a Time field T's rows also sort by
	// (client.SortableTime).
	SortableTime[T any] = client.SortableTime[T]
	// Order is one of T's sort keys and its direction (client.Order).
	Order[T any] = client.Order[T]
	// Sort is a sort order of T's rows (client.Sort).
	Sort[T any] = client.Sort[T]
	// Array is T's array of scalars of type E (client.Array).
	Array[T, E any] = client.Array[T, E]
	// OrderedArray is T's array of ordered scalars (client.OrderedArray).
	OrderedArray[T, E any] = client.OrderedArray[T, E]
	// TextArray is T's array of strings (client.TextArray).
	TextArray[T any] = client.TextArray[T]
	// ArrayElement is the row type of an array element's conditions
	// (client.ArrayElement).
	ArrayElement[E any] = client.ArrayElement[E]
	// Document is T's JSON document field (client.Document).
	Document[T, V any] = client.Document[T, V]
	// Elements is T's JSON array of objects of type E (client.Elements).
	Elements[T, E, V any] = client.Elements[T, E, V]
	// Reference is T's to-one relation to R's rows (client.Reference).
	Reference[T, R, K any] = client.Reference[T, R, K]
	// Geo is T's geographic field (client.Geo).
	Geo[T any] = client.Geo[T]
)

// And matches the rows every condition matches (client.And).
func And[T any](conds ...Cond[T]) Cond[T] {
	and := client.And(conds...)
	return and
}

// Or matches the rows any condition matches (client.Or).
func Or[T any](conds ...Cond[T]) Cond[T] {
	or := client.Or(conds...)
	return or
}

// Not matches the rows c does not (client.Not).
func Not[T any](c Cond[T]) Cond[T] {
	not := client.Not(c)
	return not
}
