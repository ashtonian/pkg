package client

import (
	"encoding/json"
	"encoding/json/jsontext"
)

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
// the create wrote them, in the request's order. A create that names a
// conflict target (on_conflict) also answers, each in the request's
// order, the existing rows of the rows that conflicted: Updated, those
// its merge changed, as it left them, and Existing, those it left as they
// stood; and Indexes, each row's position among the request's rows. Its
// Indexes is never nil, and a plain create's always is. A nil Created,
// Updated or Existing is written as [], never null.
type CreateAnswer[T any] struct {
	Created  []T            `json:"created"`
	Updated  []T            `json:"updated,omitempty"`
	Existing []T            `json:"existing,omitempty"`
	Indexes  *CreateIndexes `json:"indexes,omitempty"`
	// ETag and Location are the answer's ETag and Location fields, which
	// its body does not carry: a Go client reads them from a one-row
	// create's answer, the ETag from routes that tag rows. A batch's
	// answer sends neither, and Location names a created row alone.
	ETag     string `json:"-"`
	Location string `json:"-"`
}

// CreateIndexes are the positions among a create's rows of the rows of
// each part of its answer (CreateAnswer), each in ascending order.
type CreateIndexes struct {
	Created  []int `json:"created"`
	Updated  []int `json:"updated"`
	Existing []int `json:"existing"`
}

// MarshalJSON writes Created as [] when it is nil, as the server does, and
// for a create that names a conflict target (Indexes set) Updated,
// Existing and each of Indexes' lists so too.
func (a CreateAnswer[T]) MarshalJSON() ([]byte, error) {
	if a.Indexes == nil {
		answer := struct {
			Created []T `json:"created"`
		}{orEmpty(a.Created)}
		data, err := json.Marshal(answer)
		return data, err
	}
	indexes := CreateIndexes{Created: orEmpty(a.Indexes.Created), Updated: orEmpty(a.Indexes.Updated), Existing: orEmpty(a.Indexes.Existing)}
	answer := struct {
		Created  []T           `json:"created"`
		Updated  []T           `json:"updated"`
		Existing []T           `json:"existing"`
		Indexes  CreateIndexes `json:"indexes"`
	}{orEmpty(a.Created), orEmpty(a.Updated), orEmpty(a.Existing), indexes}
	data, err := json.Marshal(answer)
	return data, err
}

// UnmarshalJSONFrom decodes a create's answer, a number an any
// receives as the digits sent (Unmarshal).
func (a *CreateAnswer[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type answer CreateAnswer[T]
	err := unmarshalAnswer(dec, (*answer)(a))
	return err
}

// orEmpty is s, or an empty slice for nil, which JSON writes as [].
func orEmpty[E any](s []E) []E {
	if s == nil {
		empty := []E{}
		return empty
	}
	return s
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

// UnmarshalJSONFrom decodes a patch's, replace's or restore's answer, a number an any
// receives as the digits sent (Unmarshal).
func (a *PatchAnswer[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type answer PatchAnswer[T]
	err := unmarshalAnswer(dec, (*answer)(a))
	return err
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

// UnmarshalJSONFrom decodes a delete's answer, a number an any
// receives as the digits sent (Unmarshal).
func (a *DeleteAnswer[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type answer DeleteAnswer[T]
	err := unmarshalAnswer(dec, (*answer)(a))
	return err
}

// Failure is one key of a batch write that matched no row: the key's
// text as the request named it, and the code and message it failed with
// (E2101 for a key the scope reaches no row with, from quarry's routes).
type Failure struct {
	ID    string `json:"id"`
	Code  string `json:"code"`
	Error string `json:"error"`
}
