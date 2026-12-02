package quarryhttp

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/jsonmask"
)

// WriteList answers a list request with its page, as WriteJSON answers a
// value with status 200. Under a field mask (quarry.ListRequest.Fields) each
// item is narrowed, as MaskPage narrows it, to the JSON members the mask's
// fields encode as (FieldMembers). A nil req, or a request without a mask,
// writes the page as it is. A page that cannot be encoded is returned with
// nothing written.
func WriteList[T any](w http.ResponseWriter, r *http.Request, req *quarry.ListRequest, page *filter.Page[T], opts ...Option) error {
	matched := req == nil || len(req.Fields()) == 0
	if matched {
		err := WriteJSON(w, r, http.StatusOK, page, opts...)
		return err
	}
	masked, err := MaskPage(page, req.FieldMembers())
	if err != nil {
		return err
	}
	err = WriteJSON(w, r, http.StatusOK, masked, opts...)
	return err
}

// MaskPage returns page with each item narrowed to the JSON members names
// lists, for a handler that encodes the page itself; a field mask's are
// quarry.ListRequest.FieldMembers. Each item is encoded as encoding/json
// encodes it, through its MarshalJSON, its members' encoders and their tag
// options, and keeps the members of that object names lists, in the order
// they were written; a member the encoder leaves out (omitempty) stays out.
// The cursors, total, includes, expanded rows and facets are page's,
// whatever names lists: each expanded relation's rows are masked by its own
// field mask when they are read. A page of no items has items []. An item
// that does not encode as a JSON object is an error. Each item is masked by
// the encoding a quarry.Partial item of the same mask writes.
func MaskPage[T any](page *filter.Page[T], names []string) (*filter.Page[json.RawMessage], error) {
	masked := &filter.Page[json.RawMessage]{
		Items:     make([]json.RawMessage, len(page.Items)),
		PageInfo:  page.PageInfo,
		Relations: page.Relations,
		Truncated: page.Truncated,
		Expanded:  page.Expanded,
		Facets:    page.Facets,
	}
	mask := jsonmask.New(names)
	var encoded []byte
	ends := make([]int, len(page.Items))
	for i := range page.Items {
		var err error
		encoded, err = mask.Append(encoded, &page.Items[i], json.DefaultOptionsV1())
		if err != nil {
			err = fmt.Errorf("quarryhttp: list item %d: %w", i, err)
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
