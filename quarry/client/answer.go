package client

import "encoding/json"

// FacetsAnswer is the counts a list for no rows answers beside its
// total (page_size=0 with facets): the buckets by field.
type FacetsAnswer struct {
	Facets map[string][]FacetBucket `json:"facets"`
}

// MarshalJSON writes Facets as {} when it is nil.
func (a FacetsAnswer) MarshalJSON() ([]byte, error) {
	facets := a.Facets
	if facets == nil {
		facets = map[string][]FacetBucket{}
	}
	answer := struct {
		Facets map[string][]FacetBucket `json:"facets"`
	}{facets}
	data, err := json.Marshal(answer)
	return data, err
}

// CreateAnswer is a create's answer, for one row or a batch: the rows as
// the create wrote them, in the request's order. A nil Created is written
// as [], never null.
type CreateAnswer[T any] struct {
	Created []T `json:"created"`
	// ETag and Location are the answer's ETag and Location fields, which
	// its body does not carry: a Go client reads them from a one-row
	// create's answer, the ETag from routes that tag rows. A batch's
	// answer sends neither.
	ETag     string `json:"-"`
	Location string `json:"-"`
}

// MarshalJSON writes Created as [] when it is nil, as the server does.
func (a CreateAnswer[T]) MarshalJSON() ([]byte, error) {
	created := a.Created
	if created == nil {
		created = []T{}
	}
	answer := struct {
		Created []T `json:"created"`
	}{created}
	data, err := json.Marshal(answer)
	return data, err
}

// PatchAnswer is the answer of a write that leaves its rows in place: a
// patch, a replace or a restore, for one row or the rows a batch names.
// Updated holds the rows the write matched, as it left them. Failed holds,
// for a batch, the keys that matched no row.
type PatchAnswer[T any] struct {
	Updated []T       `json:"updated"`
	Failed  []Failure `json:"failed,omitempty"`
	// ETag is the answer's ETag field, which its body does not carry: a Go
	// client reads it from a one-row write's answer, from routes that tag
	// rows. A batch's answer sends none.
	ETag string `json:"-"`
}

// MarshalJSON writes Updated as [] when it is nil, as the server does.
func (a PatchAnswer[T]) MarshalJSON() ([]byte, error) {
	updated := a.Updated
	if updated == nil {
		updated = []T{}
	}
	answer := struct {
		Updated []T       `json:"updated"`
		Failed  []Failure `json:"failed,omitempty"`
	}{updated, a.Failed}
	data, err := json.Marshal(answer)
	return data, err
}

// DeleteAnswer is a delete's answer, for one row or the rows a batch
// names: Deleted holds the rows as they were before the delete, and
// Failed, for a batch, the keys that matched no row.
type DeleteAnswer[T any] struct {
	Deleted []T       `json:"deleted"`
	Failed  []Failure `json:"failed,omitempty"`
}

// MarshalJSON writes Deleted as [] when it is nil, as the server does.
func (a DeleteAnswer[T]) MarshalJSON() ([]byte, error) {
	deleted := a.Deleted
	if deleted == nil {
		deleted = []T{}
	}
	answer := struct {
		Deleted []T       `json:"deleted"`
		Failed  []Failure `json:"failed,omitempty"`
	}{deleted, a.Failed}
	data, err := json.Marshal(answer)
	return data, err
}

// Failure is one key of a batch write that matched no row: the key's
// text as the request named it, and the code and message it failed with
// (E2101 for a key the scope reaches no row with, from quarry's routes).
type Failure struct {
	ID    string `json:"id"`
	Code  string `json:"code"`
	Error string `json:"error"`
}
