package client

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
)

// Page is a list answer, as quarry's handlers write it: a page of items in
// the order the request sorted them, the page's position among the matched
// rows, and the includes, expansions and facet counts the request asked
// for. T is the item: the resource's row type, a narrower one for a field
// mask (each item then holds the masked members only), or json.RawMessage.
type Page[T any] struct {
	// Items are the page's rows. A list that matches nothing answers [].
	Items    []T      `json:"items"`
	PageInfo PageInfo `json:"page_info"`
	// Relations are the keys of the related rows the request's include and
	// expand named: by relation, then by the owning row's key text.
	Relations map[string]map[string][]string `json:"_relations,omitempty"`
	// Truncated names, by relation, the owners whose related keys were cut
	// at the server's per-owner cap.
	Truncated map[string][]string `json:"_truncated,omitempty"`
	// Expanded are the rows of each relation the request expanded, by
	// relation, then by the key text Relations names them by: each related
	// row once, however many items name it, holding the members of the
	// relation's mask (ListParams.ExpandFields). ExpandedRows decodes them.
	Expanded map[string]map[string]json.RawMessage `json:"_expanded,omitempty"`
	// Facets are the matched rows' counts by each field the request's
	// facets named.
	Facets map[string][]FacetBucket `json:"facets,omitempty"`
}

// MarshalJSON writes Items as [] when it is nil, as the server does.
func (p Page[T]) MarshalJSON() ([]byte, error) {
	type page Page[T]
	if p.Items == nil {
		p.Items = []T{}
	}
	data, err := json.Marshal(page(p))
	return data, err
}

// UnmarshalJSONFrom decodes a list's answer, a number an any
// receives as the digits sent (Unmarshal).
func (p *Page[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type page Page[T]
	err := unmarshalAnswer(dec, (*page)(p))
	return err
}

// ExpandedRows decodes the rows page expanded for relation (Page.Expanded)
// into U, the relation's target row type or a narrower one for its mask, by
// the key text Page.Relations names them by. It is nil when the page holds
// no rows of relation.
func ExpandedRows[U, T any](page Page[T], relation string) (map[string]U, error) {
	rows, err := ExpandedRowsOf[U](page.Expanded, relation)
	return rows, err
}

// ExpandedRowsOf decodes the rows of relation that expanded holds (a
// Page's or a Row's Expanded) into U, by their key text, as ExpandedRows
// decodes a page's. It is nil when expanded holds no rows of relation.
func ExpandedRowsOf[U any](expanded map[string]map[string]json.RawMessage, relation string) (map[string]U, error) {
	rows := expanded[relation]
	if rows == nil {
		return nil, nil
	}
	out := make(map[string]U, len(rows))
	for key, row := range rows {
		var v U
		err := Unmarshal(row, &v)
		if err != nil {
			err = fmt.Errorf("client: decode expanded %s row %s: %w", relation, key, err)
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

// PageInfo is a page's position among the matched rows.
type PageInfo struct {
	HasNextPage bool `json:"has_next_page"`
	HasPrevPage bool `json:"has_prev_page"`
	// StartCursor, sent as ListParams.Cursor, fetches the page before this
	// one; it is set when HasPrevPage is.
	StartCursor string `json:"start_cursor,omitempty"`
	// EndCursor, sent as ListParams.Cursor, fetches the page after this
	// one; it is set when HasNextPage is.
	EndCursor string `json:"end_cursor,omitempty"`
	// TotalCount is the number of matched rows, when the request set
	// IncludeTotal.
	TotalCount *int64 `json:"total_count,omitempty"`
	// TotalCountEstimated is a TotalCount the database estimated, which
	// only TotalEstimated asks for; false for a count.
	TotalCountEstimated bool `json:"total_count_estimated,omitempty"`
	// TotalCountAtLeast is a counted TotalCount the resource's bound
	// stopped at (ListSchema.TotalsUpTo): the list matches TotalCount rows
	// or more. False for a count of every matching row and for an
	// estimate.
	TotalCountAtLeast bool `json:"total_count_at_least,omitempty"`
}

// FacetBucket is one value of a faceted field and the number of matched
// rows that hold it. A range facet's Key is the range's name.
type FacetBucket struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}
