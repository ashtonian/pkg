package quarry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/url"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
	"github.com/ashtonian/pkg/quarry/internal/reqbody"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The patch media types ParsePatchRequest reads.
const (
	// MediaTypeMergePatch is a JSON Merge Patch (RFC 7396).
	MediaTypeMergePatch = "application/merge-patch+json"
	// MediaTypeJSONPatch is a JSON Patch (RFC 6902).
	MediaTypeJSONPatch = "application/json-patch+json"
)

// ECodeUnsupportedMediaType is a request body whose Content-Type names a
// media type its parser does not read, or names none: ParsePatchRequest's,
// ParseCreateRequest's, ParseReplaceRequest's and ParseListPost's.
// Details[core.DetailAccept] lists the types it reads, in the order it
// prefers them; exchange answers it 415 with them as Accept.
const ECodeUnsupportedMediaType = core.CodeUnsupportedMediaType

// requestMedia is the media type contentType, a request's Content-Type,
// names, when it is one of accepted, the types the request's body is read
// in; any other, or none, is E2123 listing them. request names the body
// in the refusal: "patch".
func requestMedia(contentType, request string, accepted ...string) (string, error) {
	media, _, err := mime.ParseMediaType(contentType)
	if err == nil && slices.Contains(accepted, media) {
		return media, nil
	}
	message := fmt.Sprintf("a %s body is %s", request, accepted[0])
	if len(accepted) > 1 {
		message = fmt.Sprintf("a %s body is one of %s", request, strings.Join(accepted, ", "))
	}
	refused := core.NewError(ECodeUnsupportedMediaType, message, core.WithDetail(core.DetailAccept, slices.Clone(accepted)))
	return "", refused
}

// ParsePatchRequest validates a patch request: the value of its
// Content-Type header and its body, as a transport hands them over
// (exchange's update routes read a patch with it). The media type names
// the grammar: MediaTypeMergePatch, or
// application/json as clients send by default, is a JSON Merge Patch
// (ParseMergePatch), and MediaTypeJSONPatch a JSON Patch (ParsePatch). Any
// other media type, or none, is E2123, so a body is never read in a grammar
// its sender did not name.
//
// The body is read no further than its limit (core.ParserConfig's
// PatchBodyLimit): MaxInputSize, the size the patch parsers hold a body to,
// or 1 MiB when MaxInputSize is unlimited, and a longer one is E2063. A
// read that fails is a *BodyReadError.
func (a *resourceAPI) ParsePatchRequest(contentType string, body io.Reader, opts ...PatchOption) (*patch.ParsedPatch, error) {
	r := a.core
	media, err := requestMedia(contentType, "patch", MediaTypeMergePatch, MediaTypeJSONPatch, httpjson.MediaType)
	if err != nil {
		return nil, err
	}
	grammar := a.ParseMergePatch
	if media == MediaTypeJSONPatch {
		grammar = a.ParsePatch
	}
	data, err := r.readBody(body, r.cfg.PatchBodyLimit(), "patch")
	if err != nil {
		return nil, err
	}
	patchRequest, err := grammar(data, opts...)
	return patchRequest, err
}

// readBody reads body up to limit bytes, which is positive (a request body
// is always bounded: ListBodyLimit, PatchBodyLimit), without reading past
// it (reqbody.Read). A body over limit is E2063; a read that fails is a
// *BodyReadError.
func (r *resourceCore) readBody(body io.Reader, limit int, request string) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	data, err := reqbody.Read(body, limit)
	if errors.Is(err, reqbody.ErrTooLarge) {
		err = core.NewError(filter.ECodeInputTooLarge, fmt.Sprintf("%s body exceeds maximum %d bytes", request, limit))
		return nil, err
	}
	if err != nil {
		err = &BodyReadError{Table: r.table, Request: request, Err: err}
		return nil, err
	}
	return data, nil
}

// ParseListBody validates a list request sent as one JSON document, a POST
// body beside the query string ParseList reads. Its members are the list
// parameters (filter.Param*): filter is the filter document itself, an
// object; sort, cursor and search are strings in their grammars; page_size
// is a positive integer; include_total is "exact" or "estimated";
// include_deleted is a boolean;
// facets, include, fields, expand and each expanded relation's
// fields[relation] are arrays of names. It is validated as
// ParseListInput validates, with the same limits and error codes. The
// search is the member search whatever query parameter the search schema
// advertises (core.WithSearchParam); the schema document states both.
//
// The filter member is bounded by MaxInputSize, as the filter parameter is.
// The whole body is bounded by the parser's list body limit
// (core.WithMaxListBodySize; by default MaxInputSize plus room for the
// other members), and a body over it is E2063, read no further. A body that
// is not one JSON object, or names a member twice, is E2086. An unknown
// member, or a member of the wrong JSON type, is E2067, so a misspelt member
// cannot widen a list. Flat field filters do not apply: a body has filter.
// A read that fails is a *BodyReadError, not a request error.
func (a *resourceAPI) ParseListBody(body io.Reader) (*ListRequest, error) {
	r := a.core
	data, err := r.readBody(body, r.cfg.ListBodyLimit(), "list")
	if err != nil {
		return nil, err
	}
	var members map[string]json.RawMessage
	err = r.decoder.Decode(data, &members)
	if err != nil || members == nil {
		err = core.NewError(filter.ECodeInvalidJSON, "a list body is one JSON object, each member named once",
			core.WithCause(err))
		return nil, err
	}
	var in ListInput
	// Sorted, so a body with several bad members reports the same one each
	// time.
	for _, name := range slices.Sorted(maps.Keys(members)) {
		err = r.listMember(&in, name, members[name])
		if err != nil {
			return nil, err
		}
	}
	listBody, err := a.ParseListInput(in)
	return listBody, err
}

// listMember decodes one member of a list body into in; null is an absent
// member.
func (r *resourceCore) listMember(in *ListInput, name string, raw json.RawMessage) error {
	if !filter.IsListParam(name) {
		err := listParamError(name, fmt.Sprintf("a list body has no member %q", name))
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	decode := func(v any, want string) error {
		err := r.decoder.Decode(raw, v)
		if err != nil {
			err = listParamError(name, fmt.Sprintf("%s must be %s", name, want))
			return err
		}
		return nil
	}
	switch name {
	case filter.ParamFilter:
		var doc map[string]json.RawMessage
		err := decode(&doc, "a filter document (an object)")
		if err != nil {
			return err
		}
		in.Filter = string(raw)
		return nil
	case filter.ParamSort:
		err := decode(&in.Sort, "a string")
		return err
	case filter.ParamCursor:
		err := decode(&in.Cursor, "a string")
		return err
	case filter.ParamSearch:
		err := decode(&in.Search, "a string")
		return err
	case filter.ParamPageSize:
		var size int64
		err := decode(&size, "a positive integer, or 0 for no rows")
		if err != nil {
			return err
		}
		if size < 0 || int64(int(size)) != size {
			err = listParamError(name, fmt.Sprintf("page_size must be a positive integer, or 0 for no rows, got %d", size))
			return err
		}
		in.PageSize = int(size)
		in.NoRows = size == 0
		return nil
	case filter.ParamIncludeTotal:
		err := decode(&in.IncludeTotal, `"exact" or "estimated"`)
		return err
	case filter.ParamIncludeDeleted:
		err := decode(&in.IncludeDeleted, "a boolean")
		return err
	case filter.ParamFacets:
		err := decode(&in.Facets, "an array of field names")
		return err
	case filter.ParamInclude:
		err := decode(&in.Include, "an array of field names")
		return err
	case filter.ParamFields:
		err := decode(&in.Fields, "an array of field names")
		return err
	case filter.ParamExpand:
		err := decode(&in.Expand, "an array of field names")
		return err
	}
	relation, masks := filter.ExpandFieldsRelation(name)
	if masks {
		var fields []string
		err := decode(&fields, "an array of field names")
		if err != nil {
			return err
		}
		if in.ExpandFields == nil {
			in.ExpandFields = map[string][]string{}
		}
		in.ExpandFields[relation] = fields
	}
	return nil
}

// ParseListPost validates a list request a POST sends: its query string,
// the value of its Content-Type header and its body, as a transport hands
// them over (exchange's POST {collection}/query reads one with it). The
// body is read with
// ParseListBody. The query string carries only the parameters the endpoint
// reads itself (AcceptParams), so one request cannot carry two filters, and
// the body is application/json: another query parameter is E2067, and
// another media type E2123.
func (a *resourceAPI) ParseListPost(query url.Values, contentType string, body io.Reader) (*ListRequest, error) {
	r := a.core
	for _, name := range slices.Sorted(maps.Keys(query)) {
		switch {
		case a.Accepts(name):
			continue
		case name == r.searchParam:
			err := listParamError(name, fmt.Sprintf("a POST list takes its search in the body member %q, not the query parameter %q", filter.ParamSearch, name))
			return nil, err
		}
		err := listParamError(name, fmt.Sprintf("a POST list takes %q in its body, not its query string", name))
		return nil, err
	}
	_, err := requestMedia(contentType, "POST list", httpjson.MediaType)
	if err != nil {
		return nil, err
	}
	listPost, err := a.ParseListBody(body)
	return listPost, err
}

// Accepts reports whether the endpoint reads query parameter name itself
// (AcceptParams), so ParseList leaves it alone.
func (a *resourceAPI) Accepts(name string) bool {
	r := a.core
	accepts := slices.Contains(r.accepted, name)
	return accepts
}
