package jsonmask

import (
	"encoding/json"
	"fmt"

	"github.com/ashtonian/pkg/quarry/filter"
)

// MaskPage returns page with each item narrowed to the JSON members names
// lists, as a Partial item of the same mask encodes: each item is encoded
// as encoding/json encodes it and keeps the members of that object names
// lists, in the order they were written. The cursors, total, includes,
// expanded rows and facets are page's. A page of no items has items []. An
// item that does not encode as a JSON object is an error. quarry's tests
// hold ListPartial's pages to it.
func MaskPage[T any](page *filter.Page[T], names []string) (*filter.Page[json.RawMessage], error) {
	masked := &filter.Page[json.RawMessage]{
		Items:     make([]json.RawMessage, len(page.Items)),
		PageInfo:  page.PageInfo,
		Relations: page.Relations,
		Truncated: page.Truncated,
		Expanded:  page.Expanded,
		Facets:    page.Facets,
	}
	mask := New(names)
	var encoded []byte
	ends := make([]int, len(page.Items))
	for i := range page.Items {
		var err error
		encoded, err = mask.Append(encoded, &page.Items[i], json.DefaultOptionsV1())
		if err != nil {
			err = fmt.Errorf("jsonmask: list item %d: %w", i, err)
			return nil, err
		}
		ends[i] = len(encoded)
	}
	start := 0
	for i, end := range ends {
		masked.Items[i] = encoded[start:end:end]
		start = end
	}
	return masked, nil
}
