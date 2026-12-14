package client

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// The server's list parameters (quarry/filter's Param constants), held equal
// to the names quarry records in its testdata/sdk_wire.json by this module's
// tests.
const (
	paramFilter         = "filter"
	paramSort           = "sort"
	paramCursor         = "cursor"
	paramPageSize       = "page_size"
	paramIncludeTotal   = "include_total"
	paramIncludeDeleted = "include_deleted"
	paramSearch         = "search"
	paramFacets         = "facets"
	paramFields         = "fields"
	paramInclude        = "include"
	paramExpand         = "expand"
)

// Total is how a list asks for the number of rows it matches
// (ListParams.IncludeTotal), the include_total parameter's value.
type Total string

// The totals a list asks for.
const (
	// TotalExact counts every matching row.
	TotalExact Total = "exact"
	// TotalEstimated answers the database planner's estimate where the
	// server estimates (PostgreSQL) and the estimate is at or above the
	// resource's threshold, flagged PageInfo.TotalCountEstimated, and the
	// count otherwise.
	TotalEstimated Total = "estimated"
)

// expandFieldsParam is the parameter naming the field mask of an expanded
// relation's rows (quarry/filter's ExpandFieldsParam).
func expandFieldsParam(relation string) string {
	fieldsParam := paramFields + "[" + relation + "]"
	return fieldsParam
}

// ListParams is one list request of T's rows: what quarry's
// Resource.ParseList reads from a query string. Zero members are left out,
// so the server applies its defaults.
type ListParams[T any] struct {
	Filter Cond[T]
	Sort   Sort[T]
	// Cursor is a cursor from an earlier page's page_info: its end_cursor
	// fetches the page after it, its start_cursor the page before it.
	// Empty fetches the first page.
	Cursor string
	// PageSize is the number of rows per page; 0 is the server's default.
	PageSize int
	// NoRows asks for no rows, only the facets and the total
	// (page_size=0), so the server reads no page. It needs Facets or
	// IncludeTotal, and a PageSize, Cursor, Sort, Include, Fields, Expand or
	// ExpandFields beside it shapes rows: Values and Body refuse each as the
	// server does, with E2067 naming the parameter.
	NoRows bool
	// IncludeTotal asks for the number of matching rows, counted
	// (TotalExact) or, on a large population, the database's estimate
	// (TotalEstimated); the zero value asks for none.
	IncludeTotal Total
	// IncludeDeleted lists soft-deleted rows too.
	IncludeDeleted bool
	// Search is free text matched against the resource's search fields.
	Search string
	// Facets names the fields to count values of.
	Facets []string
	// Include names the relations to return with each row.
	Include []string
	// Fields names the members each row returns, the response field mask. A
	// name that is no field of the response is E2071; the schema document
	// lists the names it takes (Schema.Mask). A server that lists with
	// quarry's ListPartial selects only the columns the mask and the page
	// need; one that lists with List reads every column and narrows the
	// rows it writes.
	Fields []string
	// Expand names the relations whose rows the page returns beside its
	// items (Page.Expanded), each declared expandable (the schema field's
	// Expandable), one hop from the resource. Together with Include, at
	// most three relations. The server caps the rows per item and per page:
	// an item whose rows were cut is in Page.Truncated, and a page too
	// large to carry one row per item is E2067 on page_size.
	Expand []string
	// ExpandFields is the field mask of each expanded relation's rows, by
	// relation: the members each of its rows returns, names of the target
	// resource's mask (Schema.Mask). A relation it does not name returns
	// every member; one the request does not expand is E2067.
	ExpandFields map[string][]string
}

// checkNoRows refuses a list for no rows (NoRows) as quarry's list
// parsing does: beside a parameter that shapes rows, naming the first in
// the server's order, or asking for neither facets nor a total. A name
// list names something when either transport sends it (wireNames).
func (p ListParams[T]) checkNoRows() error {
	if !p.NoRows {
		return nil
	}
	shaping := []struct {
		name  string
		named bool
	}{
		{paramPageSize, p.PageSize != 0},
		{paramCursor, p.Cursor != ""},
		{paramSort, p.Sort.String() != ""},
		{paramInclude, wireNames(p.Include) != nil},
		{paramFields, wireNames(p.Fields) != nil},
		{paramExpand, wireNames(p.Expand) != nil || len(expandMasks(p.ExpandFields)) > 0},
	}
	for _, param := range shaping {
		if param.named {
			refused := noRowsError(param.name, fmt.Sprintf("page_size=0 asks for no rows, and %s shapes rows", param.name))
			return refused
		}
	}
	facets := wireNames(p.Facets)
	if facets == nil && p.IncludeTotal == "" {
		refused := noRowsError(paramPageSize, "page_size=0 asks for no rows, and needs facets or include_total to answer anything")
		return refused
	}
	return nil
}

// noRowsError is the server's refusal of a list for no rows, naming
// param, as it answers it.
func noRowsError(param, message string) *Error {
	refused := &Error{Code: CodeInvalidListParam, Message: message, Details: map[string]any{"parameter": param}}
	return refused
}

// Values encodes p as query parameters. It fails with the filter's error
// (Cond.Err), and with the *Error the server answers a list for no rows it
// refuses (NoRows).
func (p ListParams[T]) Values() (url.Values, error) {
	err := p.checkNoRows()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if !p.Filter.IsZero() {
		doc, filterErr := json.Marshal(p.Filter)
		if filterErr != nil {
			err = fmt.Errorf("client: encode filter: %w", filterErr)
			return nil, err
		}
		q.Set(paramFilter, string(doc))
	}
	setNonEmpty(q, paramSort, p.Sort.String())
	setNonEmpty(q, paramCursor, p.Cursor)
	if p.PageSize != 0 {
		q.Set(paramPageSize, strconv.Itoa(p.PageSize))
	}
	if p.NoRows {
		q.Set(paramPageSize, "0")
	}
	setNonEmpty(q, paramIncludeTotal, string(p.IncludeTotal))
	if p.IncludeDeleted {
		q.Set(paramIncludeDeleted, "true")
	}
	setNonEmpty(q, paramSearch, p.Search)
	setNonEmpty(q, paramFacets, strings.Join(p.Facets, ","))
	rows := GetParams{Include: p.Include, Fields: p.Fields, Expand: p.Expand, ExpandFields: p.ExpandFields}
	rows.setOn(q)
	return q, nil
}

// Body encodes p as a list body: the JSON document a server reads from a
// POST (quarry's Resource.ParseListBody), for a request too large for a URL.
// Its members are the query parameters Values sets, with the filter as a
// document and the name lists as arrays of the names the query lists
// (wireNames), each of ExpandFields under its parameter's name
// (fields[relation]); zero members are left out, and NoRows is page_size
// 0. It fails as Values does.
func (p ListParams[T]) Body() ([]byte, error) {
	err := p.checkNoRows()
	if err != nil {
		return nil, err
	}
	var b struct {
		Filter         json.RawMessage `json:"filter,omitempty"`
		Sort           string          `json:"sort,omitempty"`
		Cursor         string          `json:"cursor,omitempty"`
		PageSize       *int            `json:"page_size,omitempty"`
		IncludeTotal   Total           `json:"include_total,omitempty"`
		IncludeDeleted bool            `json:"include_deleted,omitempty"`
		Search         string          `json:"search,omitempty"`
		Facets         []string        `json:"facets,omitempty"`
		Include        []string        `json:"include,omitempty"`
		Fields         []string        `json:"fields,omitempty"`
		Expand         []string        `json:"expand,omitempty"`
	}
	if !p.Filter.IsZero() {
		filterDoc, filterErr := json.Marshal(p.Filter)
		if filterErr != nil {
			err = fmt.Errorf("client: encode filter: %w", filterErr)
			return nil, err
		}
		b.Filter = filterDoc
	}
	b.Sort, b.Cursor = p.Sort.String(), p.Cursor
	if p.PageSize != 0 || p.NoRows {
		size := p.PageSize
		b.PageSize = &size
	}
	b.IncludeTotal, b.IncludeDeleted, b.Search = p.IncludeTotal, p.IncludeDeleted, p.Search
	b.Facets, b.Include, b.Fields, b.Expand = wireNames(p.Facets), wireNames(p.Include), wireNames(p.Fields), wireNames(p.Expand)
	doc, err := json.Marshal(b)
	masks := expandMasks(p.ExpandFields)
	if err != nil || len(masks) == 0 {
		return doc, err
	}
	// A mask's member is named by its relation, so it has no struct field.
	members := map[string]json.RawMessage{}
	err = json.Unmarshal(doc, &members)
	if err != nil {
		err = fmt.Errorf("client: encode list body: %w", err)
		return nil, err
	}
	for relation, fields := range masks {
		mask, maskErr := json.Marshal(fields)
		if maskErr != nil {
			err = fmt.Errorf("client: encode fields of %s: %w", relation, maskErr)
			return nil, err
		}
		members[expandFieldsParam(relation)] = mask
	}
	body, marshalErr := json.Marshal(members)
	return body, marshalErr
}

// wireNames are names as either transport carries them: the query's value,
// the elements joined by commas, split at its commas as the server splits
// it, so Body names what Values' query names and the transport a client
// picks by URL length never changes the request. Names that join to
// nothing are nil: neither transport sends them.
func wireNames(names []string) []string {
	joined := strings.Join(names, ",")
	if joined == "" {
		return nil
	}
	split := strings.Split(joined, ",")
	return split
}

// expandMasks are the expanded relations' masks either transport sends, by
// relation: those whose names are sent (wireNames).
func expandMasks(masks map[string][]string) map[string][]string {
	sent := map[string][]string{}
	for relation, fields := range masks {
		names := wireNames(fields)
		if names != nil {
			sent[relation] = names
		}
	}
	return sent
}

func setNonEmpty(q url.Values, name, value string) {
	if value != "" {
		q.Set(name, value)
	}
}
