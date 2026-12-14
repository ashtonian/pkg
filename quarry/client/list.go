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
	// TotalExact counts every matching row, at most the resource's
	// ListSchema.TotalsUpTo; a resource whose ListSchema.Totals leaves it
	// out refuses it (E2067).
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

// listFilter is a list's filter, which its row type types (Cond[T]).
type listFilter interface {
	IsZero() bool
	json.Marshaler
}

// listWire is a list request as either transport sends it: ListParams'
// members, the filter left to encode. Values and Body build it and leave
// the rest to it, so the work that does not need T is compiled once rather
// than for each row type: quarry's Query[T] instantiates ListParams for
// every row type an application binds, and quarry's TestStencilsPerRowType
// bounds what each costs. Each builds it in place for the same reason: a
// method of ListParams that built it would be compiled per row type too.
type listWire struct {
	filter         listFilter
	sort           string
	cursor         string
	pageSize       int
	noRows         bool
	includeTotal   Total
	includeDeleted bool
	search         string
	facets         []string
	include        []string
	fields         []string
	expand         []string
	expandFields   map[string][]string
}

// checkNoRows refuses a list for no rows (NoRows) as quarry's list
// parsing does: beside a parameter that shapes rows, naming the first in
// the server's order, or asking for neither facets nor a total. A name
// list names something when either transport sends it (wireNames).
func (w listWire) checkNoRows() error {
	if !w.noRows {
		return nil
	}
	shaping := []struct {
		name  string
		named bool
	}{
		{paramPageSize, w.pageSize != 0},
		{paramCursor, w.cursor != ""},
		{paramSort, w.sort != ""},
		{paramInclude, wireNames(w.include) != nil},
		{paramFields, wireNames(w.fields) != nil},
		{paramExpand, wireNames(w.expand) != nil || len(expandMasks(w.expandFields)) > 0},
	}
	for _, param := range shaping {
		if param.named {
			refused := noRowsError(param.name, fmt.Sprintf("page_size=0 asks for no rows, and %s shapes rows", param.name))
			return refused
		}
	}
	facets := wireNames(w.facets)
	if facets == nil && w.includeTotal == "" {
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

// filterDocument is the filter's JSON, nil for none.
func (w listWire) filterDocument() ([]byte, error) {
	if w.filter.IsZero() {
		return nil, nil
	}
	doc, err := json.Marshal(w.filter)
	if err != nil {
		err = fmt.Errorf("client: encode filter: %w", err)
		return nil, err
	}
	return doc, nil
}

// Values encodes p as query parameters. It fails with the filter's error
// (Cond.Err), and with the *Error the server answers a list for no rows it
// refuses (NoRows).
func (p ListParams[T]) Values() (url.Values, error) {
	w := listWire{
		filter: p.Filter, sort: p.Sort.String(), cursor: p.Cursor, pageSize: p.PageSize, noRows: p.NoRows,
		includeTotal: p.IncludeTotal, includeDeleted: p.IncludeDeleted, search: p.Search,
		facets: p.Facets, include: p.Include, fields: p.Fields, expand: p.Expand, expandFields: p.ExpandFields,
	}
	q, err := w.values()
	return q, err
}

// values is Values' query.
func (w listWire) values() (url.Values, error) {
	err := w.checkNoRows()
	if err != nil {
		return nil, err
	}
	doc, err := w.filterDocument()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if doc != nil {
		q.Set(paramFilter, string(doc))
	}
	setNonEmpty(q, paramSort, w.sort)
	setNonEmpty(q, paramCursor, w.cursor)
	if w.pageSize != 0 {
		q.Set(paramPageSize, strconv.Itoa(w.pageSize))
	}
	if w.noRows {
		q.Set(paramPageSize, "0")
	}
	setNonEmpty(q, paramIncludeTotal, string(w.includeTotal))
	if w.includeDeleted {
		q.Set(paramIncludeDeleted, "true")
	}
	setNonEmpty(q, paramSearch, w.search)
	setNonEmpty(q, paramFacets, strings.Join(w.facets, ","))
	rows := GetParams{Include: w.include, Fields: w.fields, Expand: w.expand, ExpandFields: w.expandFields}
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
	w := listWire{
		filter: p.Filter, sort: p.Sort.String(), cursor: p.Cursor, pageSize: p.PageSize, noRows: p.NoRows,
		includeTotal: p.IncludeTotal, includeDeleted: p.IncludeDeleted, search: p.Search,
		facets: p.Facets, include: p.Include, fields: p.Fields, expand: p.Expand, expandFields: p.ExpandFields,
	}
	body, err := w.body()
	return body, err
}

// body is Body's document.
func (w listWire) body() ([]byte, error) {
	err := w.checkNoRows()
	if err != nil {
		return nil, err
	}
	filterDoc, err := w.filterDocument()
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
	b.Filter = filterDoc
	b.Sort, b.Cursor = w.sort, w.cursor
	if w.pageSize != 0 || w.noRows {
		size := w.pageSize
		b.PageSize = &size
	}
	b.IncludeTotal, b.IncludeDeleted, b.Search = w.includeTotal, w.includeDeleted, w.search
	b.Facets, b.Include, b.Fields, b.Expand = wireNames(w.facets), wireNames(w.include), wireNames(w.fields), wireNames(w.expand)
	doc, err := json.Marshal(b)
	masks := expandMasks(w.expandFields)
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
