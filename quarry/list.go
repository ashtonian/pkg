package quarry

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
)

// ListRequest is a list request validated against its resource: what the
// caller asked for. Nothing in it is trusted — the server's decisions travel
// in a Scope. Only a resource's parsers make one (ParseList, ParseListInput,
// ParseListBody, ParseListRequest or ParseListPost), only that resource's BuildList compiles it
// (ErrForeign), and its fields are read through methods: a server that
// wants another request parses another ListInput.
type ListRequest struct {
	filter   *filter.ParsedFilter
	sort     *filter.SortResult
	cursor   string
	pageSize int
	// noRows is a request for no rows, only its facets and total
	// (NoRows); pageSize stays the default the list composes with.
	noRows bool
	total  filter.Total
	// countUpTo is the most rows a count of the request reads: the
	// resource's TotalsUpTo for a request its parsers read, or Count's
	// UpTo; 0 counts every row.
	countUpTo      int64
	includeDeleted bool
	search         string
	facets         []string
	include        []string
	fields         []string
	// members are the JSON members fields encode as (FieldMembers).
	members []string
	// expand are the relations whose related rows the page carries
	// (Expand).
	expand []listExpansion
	// now is the instant the request was parsed at: its filter's
	// relative-time tokens resolved against it, and BuildList resolves its
	// policy's, the related tables' policies' and its includes' against it.
	now time.Time
	// schema is the filter schema of the resource that parsed the request.
	schema *filter.ResourceSchema
}

// Filter is the JSON filter parameter ANDed with the flat field
// parameters, bounded as one expression; nil filters nothing.
func (req *ListRequest) Filter() *filter.ParsedFilter { return req.filter }

// WithFilter returns a copy of the request filtered by f instead: another
// filter its resource parsed; nil filters nothing. A filter parsed for
// another schema is ErrForeign.
func (req *ListRequest) WithFilter(f *filter.ParsedFilter) (*ListRequest, error) {
	if f != nil && !f.ParsedFor(req.schema) {
		err := fmt.Errorf("quarry: %s: list request filter: %w", req.schema.Name, ErrForeign)
		return nil, err
	}
	out := *req
	out.filter = f
	listRequest := &out
	return listRequest, nil
}

// Sort is the requested order; nil orders by the key.
func (req *ListRequest) Sort() *filter.SortResult {
	if req.sort == nil {
		return nil
	}
	sort := &filter.SortResult{Fields: slices.Clone(req.sort.Fields)}
	return sort
}

// Cursor is the opaque cursor the request resumes after; empty is the first
// page.
func (req *ListRequest) Cursor() string { return req.cursor }

// PageSize is the page size: the request's, clamped to the maximum, or the
// default when it names none; 0 for a request for no rows (NoRows). Both are
// the resource's, or the PageBounds' it was parsed under.
func (req *ListRequest) PageSize() int {
	if req.noRows {
		return 0
	}
	return req.pageSize
}

// NoRows reports whether the request asks for no rows, only its facets or
// its total (ListInput.NoRows, page_size=0): a list reads no page, and
// answers no items and no cursors.
func (req *ListRequest) NoRows() bool { return req.noRows }

// Total is how the request asks for the matched population's size:
// filter.TotalNone for none.
func (req *ListRequest) Total() filter.Total { return req.total }

// IncludeDeleted reports whether the request asks for soft-deleted rows too;
// Scope.IncludeDeleted decides whether the caller gets them.
func (req *ListRequest) IncludeDeleted() bool { return req.includeDeleted }

// Search is the free-text search, trimmed; empty searches nothing.
func (req *ListRequest) Search() string { return req.search }

// Facets names facetable fields to count by.
func (req *ListRequest) Facets() []string {
	facets := slices.Clone(req.facets)
	return facets
}

// Include names relation fields whose IDs to project beside the page.
func (req *ListRequest) Include() []string {
	include := slices.Clone(req.include)
	return include
}

// Expand names the Expandable relations whose related rows the page
// carries beside their keys, which it names in its Relations whether or
// not Include names them.
func (req *ListRequest) Expand() []string {
	names := make([]string, len(req.expand))
	for i, e := range req.expand {
		names[i] = e.name
	}
	return names
}

// ExpandFields is the field mask of an expanded relation's rows
// (`fields[relation]`): the fields of the related resource each row
// carries, by name under its field-name tag; empty is every field.
func (req *ListRequest) ExpandFields(relation string) []string {
	for _, e := range req.expand {
		if e.name == relation {
			expandFields := slices.Clone(e.fields)
			return expandFields
		}
	}
	return nil
}

// expansions are the request's expansions; none for a nil request.
func (req *ListRequest) expansions() []listExpansion {
	if req == nil {
		return nil
	}
	return req.expand
}

// Fields is the response field mask: the fields each item returns, by name
// under the field-name tag; empty is every field. Each is a field a
// response carries, one whose column the resource reads or one with no
// column, which the service fills. ListPartial reads only the columns the
// mask and the page need, and its items carry the masked fields alone;
// List reads every column whatever the mask names, and a service that
// answers a List page applies the mask to the items it writes
// (FieldMembers).
func (req *ListRequest) Fields() []string {
	fields := slices.Clone(req.fields)
	return fields
}

// FieldMembers is the field mask as the JSON members its fields encode as,
// the names a JSON response narrows each item to. They
// are the Fields when the field-name tag is json. Under another tag each is
// the name encoding/json gives the same struct field, and a field it writes
// no member for has none, so a mask can name fields and have no members.
func (req *ListRequest) FieldMembers() []string {
	fieldMembers := slices.Clone(req.members)
	return fieldMembers
}

// ListInput is a list request in transport-neutral form: the parameters
// ParseList reads from a query string, already typed and split.
// ParseListInput validates it as ParseList validates a query, with the same
// limits and error codes, so an RPC or message handler serves the same lists
// as an HTTP endpoint.
type ListInput struct {
	// Filter is a filter document in the JSON grammar; empty filters nothing.
	Filter string
	// FieldFilters are flat filters, ANDed with Filter: a filterable field's
	// name, or the name with an operator suffix (rank_gte, tags_in), to its
	// values as text. Several values on an equality key match any of them.
	// Every key names a field; none is read as a list parameter.
	FieldFilters map[string][]string
	// Sort is the sort grammar: comma-separated fields, '-' for descending.
	Sort   string
	Cursor string
	// PageSize zero takes the resource's default; a size above its maximum is
	// clamped, and a negative one is E2067. PageBounds replaces the default
	// and may lower the maximum.
	PageSize int
	// NoRows asks for no rows, only the facets and the total, and needs one
	// of them (page_size=0 in a query or a body). A page size, cursor,
	// sort, include, field mask or expansion shapes rows, so each is E2067
	// beside it, as is NoRows without facets or a total.
	NoRows bool
	// IncludeTotal asks for the matched population's size, counted
	// (filter.TotalExact) or estimated (filter.TotalEstimated); the zero
	// value asks for none, and another value is E2067, as is TotalExact
	// on a resource that answers estimated totals alone
	// (EstimatedTotalsOnly). A count reads at most the resource's
	// TotalsUpTo rows.
	IncludeTotal   filter.Total
	IncludeDeleted bool
	Search         string
	// Facets, Include, Fields and Expand are field names. Each name is
	// trimmed, and empty and repeated names are dropped.
	Facets  []string
	Include []string
	Fields  []string
	Expand  []string
	// ExpandFields is the field mask of each expanded relation's rows, by
	// relation (`fields[relation]`): names of the related resource's
	// response fields, trimmed, empty and repeated ones dropped. Each
	// relation must be one Expand names.
	ExpandFields map[string][]string
}

// ListParseOption configures how one client's list request is read:
// ParseList, ParseListInput, ParseListBody, ParseListRequest and
// ParseListPost take them.
type ListParseOption func(*listParse)

// listParse is the page sizes a list request is read under. maxPageSize is
// the least maximum in force, the resource's among them. pageSize is the
// least default the PageBounds read so far give, 0 for none: the resource's
// joins only after every option, so their order decides nothing. err is a
// bound the server misdeclared.
type listParse struct {
	pageSize, maxPageSize int
	err                   error
}

// PageBounds gives the request being read a page of def rows when it names
// no size, and one of at most max when it does, a larger size being clamped
// as it is to the resource's own maximum. def replaces the resource's default
// (PageSize), smaller or larger: a client may ask for any page up to the
// maximum anyway. max only lowers the resource's maximum, and def is held to
// the lower of the two. Of several PageBounds the least def and the least max
// hold, whatever their order. The bound is the endpoint's, not the resource's:
// a list the server reads for itself (Query, GetMany, a parse without
// PageBounds) keeps the resource's sizes, and the schema document states
// them. A def that is not positive or is above max is the server's mistake,
// a plain error of the parse.
func PageBounds(def, max int) ListParseOption {
	pageBounds := func(p *listParse) {
		if def <= 0 || max < def {
			p.err = fmt.Errorf("PageBounds(%d, %d): the default must be positive and at most the maximum", def, max)
			return
		}
		p.maxPageSize = min(p.maxPageSize, max)
		if p.pageSize == 0 || def < p.pageSize {
			p.pageSize = def
		}
	}
	return pageBounds
}

// listParse is r's page sizes under opts.
func (r *resourceCore) listParse(opts []ListParseOption) (listParse, error) {
	parse := listParse{maxPageSize: r.maxPageSize}
	for _, opt := range opts {
		opt(&parse)
	}
	if parse.err != nil {
		err := fmt.Errorf("quarry: %s: %w", r.table, parse.err)
		return listParse{}, err
	}
	if parse.pageSize == 0 {
		parse.pageSize = r.pageSize
	}
	parse.pageSize = min(parse.pageSize, parse.maxPageSize)
	return parse, nil
}

// ParseListInput validates a list request against its resource: the JSON and
// flat filters, bounded as one expression, sort, cursor, page size, the total,
// deleted rows, search, facets, includes, the field mask and the expansions
// with their field masks. A negative page size, a total neither exact nor
// estimated, an exact total of a resource that answers estimated totals
// alone (EstimatedTotalsOnly), deleted rows of a resource without them, or
// search on a resource without search fields is E2067; a
// field filter, facet, include, expansion or field mask name that names no
// field it can serve is E2071 (an include or expansion that is no such
// relation, E2083). The expansions are bounded as parseExpand bounds them.
func (a *resourceAPI) ParseListInput(in ListInput, opts ...ListParseOption) (*ListRequest, error) {
	r := a.core
	now := r.cfg.Now()
	req, err := r.parseListInputAt(in, now, opts...)
	return req, err
}

func (r *resourceCore) parseListInputAt(in ListInput, now time.Time, opts ...ListParseOption) (*ListRequest, error) {
	parse, err := r.listParse(opts)
	if err != nil {
		return nil, err
	}
	req := &ListRequest{
		cursor: in.Cursor, pageSize: parse.pageSize,
		total: in.IncludeTotal, countUpTo: r.totals.upTo, includeDeleted: in.IncludeDeleted,
		now: now, schema: r.filterSchema,
	}
	switch {
	case in.PageSize < 0:
		err = listParamError(filter.ParamPageSize, fmt.Sprintf("page_size must not be negative, got %d", in.PageSize))
		return nil, err
	case in.PageSize > 0:
		req.pageSize = min(in.PageSize, parse.maxPageSize)
	}
	if !in.IncludeTotal.Known() {
		err = listParamError(filter.ParamIncludeTotal, fmt.Sprintf("include_total must be %s or %s, got %q", filter.TotalExact, filter.TotalEstimated, in.IncludeTotal))
		return nil, err
	}
	if !r.totals.accepts(in.IncludeTotal) {
		err = listParamError(filter.ParamIncludeTotal, fmt.Sprintf("%s answers estimated totals alone: include_total must be %s, got %q", r.table, filter.TotalEstimated, in.IncludeTotal))
		return nil, err
	}
	if in.NoRows {
		err = checkNoRows(in)
		if err != nil {
			return nil, err
		}
		req.noRows = true
	}
	if req.includeDeleted && r.deleted == "" {
		err = listParamError(filter.ParamIncludeDeleted, r.table+" has no deleted rows")
		return nil, err
	}
	req.search = strings.TrimSpace(in.Search)
	if req.search != "" && !r.searchable() {
		err = listParamError(filter.ParamSearch, r.table+" has no search fields")
		return nil, err
	}
	if req.search != "" {
		err = filter.CheckSearchQuery(r.searchSchema, req.search, r.cfg)
		if err != nil {
			return nil, err
		}
	}

	req.filter, err = r.parseListFilter(in.Filter, in.FieldFilters, req.now)
	if err != nil {
		return nil, err
	}
	if in.Sort != "" {
		req.sort, err = filter.ParseSort(r.sortSchema, in.Sort)
		if err != nil {
			return nil, err
		}
	}
	req.include, err = filter.ParseIncludeNames(r.filterSchema, in.Include)
	if err != nil {
		return nil, err
	}
	req.facets, err = listNames(in.Facets, r.facetName)
	if err != nil {
		return nil, err
	}
	req.fields, err = listNames(in.Fields, r.maskName)
	if err != nil {
		return nil, err
	}
	for _, name := range req.fields {
		member := r.maskable[name].member
		if member != "" {
			req.members = append(req.members, member)
		}
	}
	req.expand, err = r.parseExpand(in.Expand, in.ExpandFields, req.include, req.pageSize)
	if err != nil {
		return nil, err
	}
	return req, nil
}

func (r *resourceCore) facetName(name string) error {
	f, ok := r.filterSchema.Fields[name]
	if ok && f.Facetable {
		return nil
	}
	err := unknownListField(fmt.Sprintf("facet field '%s' does not exist or is not facetable", name), name)
	return err
}

// maskName refuses a field mask name that is no field of the response,
// without saying whether T has a field by that name its response withholds.
func (r *resourceCore) maskName(name string) error {
	_, ok := r.maskable[name]
	if ok {
		return nil
	}
	err := unknownListField(fmt.Sprintf("response field '%s' does not exist", name), name)
	return err
}

func unknownListField(msg, name string) *core.Error {
	listField := core.NewError(filter.ECodeUnknownField, msg, core.WithField(name))
	return listField
}

// ParseList reads a list request's query parameters (filter.Param*) into a
// ListInput and validates it with ParseListInput. A list parameter given
// more than once, a page size that is not a positive integer, or a flag that
// is not a boolean, is E2067: facets, include, fields, expand and each
// expanded relation's fields[relation] are one comma-separated value, as
// the body form takes one member each. The search
// is read from filter.ParamSearch or from the parameter the search schema
// advertises (core.WithSearchParam), and a request naming both is E2067.
// Every other parameter that AcceptParams does not name is a field filter,
// so a misspelt filter is E2071 and cannot widen a list.
func (a *resourceAPI) ParseList(q url.Values, opts ...ListParseOption) (*ListRequest, error) {
	r := a.core
	in, err := r.listInput(q)
	if err != nil {
		return nil, err
	}
	listInput, err := a.ParseListInput(in, opts...)
	return listInput, err
}

// checkNoRows refuses a request for no rows (ListInput.NoRows) that asks
// for neither facets nor a total, or that names a parameter shaping rows.
func checkNoRows(in ListInput) error {
	shaping := []struct {
		name  string
		named bool
	}{
		{filter.ParamPageSize, in.PageSize != 0},
		{filter.ParamCursor, in.Cursor != ""},
		{filter.ParamSort, in.Sort != ""},
		{filter.ParamInclude, len(in.Include) > 0},
		{filter.ParamFields, len(in.Fields) > 0},
		{filter.ParamExpand, len(in.Expand) > 0 || len(in.ExpandFields) > 0},
	}
	for _, p := range shaping {
		if p.named {
			err := listParamError(p.name, fmt.Sprintf("page_size=0 asks for no rows, and %s shapes rows", p.name))
			return err
		}
	}
	if len(in.Facets) == 0 && in.IncludeTotal == filter.TotalNone {
		err := listParamError(filter.ParamPageSize, "page_size=0 asks for no rows, and needs facets or include_total to answer anything")
		return err
	}
	return nil
}

// listInput is the transport half of ParseList: text to numbers and booleans,
// comma-separated names to lists, and the remaining parameters to field
// filters.
func (r *resourceCore) listInput(q url.Values) (ListInput, error) {
	err := r.listParamsOnce(q)
	if err != nil {
		return ListInput{}, err
	}
	search, err := r.searchValue(q)
	if err != nil {
		return ListInput{}, err
	}
	in := ListInput{
		Filter:  q.Get(filter.ParamFilter),
		Sort:    q.Get(filter.ParamSort),
		Cursor:  q.Get(filter.ParamCursor),
		Search:  search,
		Facets:  splitNames(q.Get(filter.ParamFacets)),
		Include: splitNames(q.Get(filter.ParamInclude)),
		Fields:  splitNames(q.Get(filter.ParamFields)),
		Expand:  splitNames(q.Get(filter.ParamExpand)),
	}
	raw := q.Get(filter.ParamPageSize)
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			err = listParamError(filter.ParamPageSize, fmt.Sprintf("page_size must be a positive integer, or 0 for no rows, got %q", raw))
			return ListInput{}, err
		}
		in.PageSize = n
		in.NoRows = n == 0
	}
	in.IncludeTotal = filter.Total(q.Get(filter.ParamIncludeTotal))
	in.IncludeDeleted, err = boolParam(q, filter.ParamIncludeDeleted)
	if err != nil {
		return ListInput{}, err
	}
	for key, values := range q {
		relation, masks := filter.ExpandFieldsRelation(key)
		if masks && len(values) > 0 {
			if in.ExpandFields == nil {
				in.ExpandFields = map[string][]string{}
			}
			in.ExpandFields[relation] = splitNames(values[0])
			continue
		}
		if len(values) == 0 || r.isListParam(key) || slices.Contains(r.accepted, key) {
			continue
		}
		if in.FieldFilters == nil {
			in.FieldFilters = make(map[string][]string, len(q))
		}
		in.FieldFilters[key] = values
	}
	return in, nil
}

// parseListFilter is the JSON filter ANDed with the field filters, strictly:
// a field filter naming no field is E2071.
func (r *resourceCore) parseListFilter(doc string, fields map[string][]string, now time.Time) (*filter.ParsedFilter, error) {
	fp := filter.NewFilterParser(r.filterSchema, r.cfg).At(now)
	jsonAST, err := fp.Parse(doc)
	if err != nil {
		return nil, err
	}
	qp, err := filter.NewQueryParamParser(r.filterSchema, filter.QueryParamFieldsOnly(), filter.QueryParamConfig(r.cfg))
	if err != nil {
		return nil, err
	}
	flatAST, err := qp.At(now).Parse(fields)
	if err != nil {
		return nil, err
	}
	ast, err := fp.And(jsonAST, flatAST)
	if err != nil {
		return nil, err
	}
	if ast == nil || ast.Root == nil {
		return nil, nil
	}
	listFilter := filter.NewParsedFilterFor(r.filterSchema, ast)
	return listFilter, nil
}

func (r *declaration) searchable() bool {
	searchable := r.searchSchema != nil && len(r.searchSchema.Fields) > 0
	return searchable
}

// isListParam reports whether a query parameter is one of r's list
// parameters: filter.Param*, or the search parameter its search schema
// advertises.
func (r *declaration) isListParam(name string) bool {
	isListParam := filter.IsListParam(name) || (r.searchParam != "" && name == r.searchParam)
	return isListParam
}

// listParamsOnce refuses a list parameter (isListParam) given more than
// once. q.Get reads the first, so a second filter, sort or page size would
// be dropped without a word; flat field filters give a repeat its meaning, a
// set, and are not checked here.
func (r *resourceCore) listParamsOnce(q url.Values) error {
	for _, name := range slices.Sorted(maps.Keys(q)) {
		n := len(q[name])
		if n > 1 && r.isListParam(name) {
			err := listParamError(name, fmt.Sprintf("%s is given %d times; a list parameter is given once", name, n))
			return err
		}
	}
	return nil
}

// searchValue reads the free-text search from q: from filter.ParamSearch,
// the parameter every client sends, or from the parameter the search schema
// advertises in its place (core.WithSearchParam). A request that names both
// gives the search twice, which is E2067, as a repeated list parameter is.
func (r *resourceCore) searchValue(q url.Values) (string, error) {
	if r.searchParam == "" {
		searchValue := q.Get(filter.ParamSearch)
		return searchValue, nil
	}
	_, canonical := q[filter.ParamSearch]
	_, advertised := q[r.searchParam]
	switch {
	case canonical && advertised:
		err := listParamError(r.searchParam, fmt.Sprintf("%s and %s are the one search parameter; give it once", r.searchParam, filter.ParamSearch))
		return "", err
	case advertised:
		searchValue := q.Get(r.searchParam)
		return searchValue, nil
	}
	searchValue := q.Get(filter.ParamSearch)
	return searchValue, nil
}

// setSearchParam takes the query parameter the search schema advertises
// (core.WithSearchParam; empty is filter.ParamSearch), which ParseList reads
// as well as filter.ParamSearch.
func (r *declaration) setSearchParam() {
	if r.searchSchema == nil {
		return
	}
	if r.searchSchema.Param == "" {
		r.searchSchema.Param = filter.ParamSearch
	}
	if r.searchSchema.Param != filter.ParamSearch {
		r.searchParam = r.searchSchema.Param
	}
}

// checkQueryParams refuses a query parameter ParseList reads other than as
// a field filter that it would otherwise read as something else: the
// search parameter, or one the endpoint reads itself (AcceptParams), that
// is a list parameter or a flat filter on a request field of fs. ParseList
// would read the one meaning and drop the other: a flat filter it skipped
// would list every row its schema document says it narrows.
func (r *declaration) checkQueryParams(fs *filter.ResourceSchema) error {
	p := r.searchParam
	if p != "" && slices.Contains(r.accepted, p) {
		err := fmt.Errorf("search parameter %q is a parameter the endpoint reads itself (AcceptParams %q)", p, p)
		return err
	}
	for _, own := range r.ownParams() {
		err := filter.CheckAcceptedParam(fs, own.name)
		if err == nil {
			continue
		}
		collision, ok := errors.AsType[*filter.AcceptedParamError](err)
		switch {
		case !ok:
			err = fmt.Errorf("%s: %w", own, err)
			return err
		case collision.Field == "":
			err = fmt.Errorf("%s is the list parameter %s", own, own.name)
			return err
		}
		err = fmt.Errorf("%s is a flat filter on field %q", own, collision.Field)
		return err
	}
	return nil
}

// An ownParam is a query parameter ParseList reads other than as a field
// filter, named as what declares it.
type ownParam struct {
	name string
	// accepted is an AcceptParams name; otherwise it is the search
	// parameter.
	accepted bool
}

func (p ownParam) String() string {
	if p.accepted {
		s := fmt.Sprintf("accepted parameter %q (AcceptParams)", p.name)
		return s
	}
	s := fmt.Sprintf("search parameter %q", p.name)
	return s
}

// ownParams are r's search parameter, when its search schema advertises one
// other than filter.ParamSearch, and its AcceptParams names.
func (r *declaration) ownParams() []ownParam {
	params := make([]ownParam, 0, len(r.accepted)+1)
	if r.searchParam != "" {
		params = append(params, ownParam{name: r.searchParam})
	}
	for _, name := range r.accepted {
		params = append(params, ownParam{name: name, accepted: true})
	}
	return params
}

func boolParam(q url.Values, name string) (bool, error) {
	raw := q.Get(name)
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		err = listParamError(name, fmt.Sprintf("%s must be true or false, got %q", name, raw))
		return false, err
	}
	return b, nil
}

// splitNames splits a comma-separated parameter; an absent one is no names.
func splitNames(raw string) []string {
	if raw == "" {
		return nil
	}
	names := strings.Split(raw, ",")
	return names
}

// listNames trims names and drops empty and repeated ones, refusing a name
// check refuses. Each name is checked before it is kept, so the kept names,
// and the search for repeats among them, are bounded by the fields check
// admits rather than by the request.
func listNames(names []string, check func(name string) error) ([]string, error) {
	var out []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || slices.Contains(out, name) {
			continue
		}
		err := check(name)
		if err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, nil
}

// listTotals are the totals a resource's list requests may ask for
// (EstimatedTotalsOnly) and the most rows their counts read (TotalsUpTo).
type listTotals struct {
	estimatedOnly bool
	// upTo is the most rows a total's count reads; 0 counts every row.
	upTo int64
}

// accepts reports whether a request may ask for total: none, or one the
// resource answers.
func (t listTotals) accepts(total filter.Total) bool {
	accepted := total != filter.TotalExact || !t.estimatedOnly
	return accepted
}

// offered are the include_total values a request may give, as the schema
// document's list.totals names them.
func (t listTotals) offered() []filter.Total {
	if t.estimatedOnly {
		estimated := []filter.Total{filter.TotalEstimated}
		return estimated
	}
	both := []filter.Total{filter.TotalExact, filter.TotalEstimated}
	return both
}

func listParamError(param, msg string) *core.Error {
	paramError := core.NewError(filter.ECodeInvalidListParam, msg, core.WithParameter(param))
	return paramError
}

// Scope is what the server decides about a list; nothing in it comes from
// the request.
type Scope struct {
	// Tenant holds rows, and tenant-scoped relation junctions, to one tenant.
	// Required for a resource with a tenant column, unless Governance is
	// set. It is the tenant key's text, normalized once to the type of
	// every tenant column the resource reaches: the key of a string column,
	// a UUID's canonical text, or an integer's decimal digits ("44"). Text
	// one of them cannot hold is ErrTenantInvalid.
	Tenant string
	// Governance, when set and not empty (filter.PolicyConstraints.IsEmpty:
	// no constraint at any depth), replaces the tenant floor: it
	// decides which rows of which tenants the list reads, grants included
	// (filter.ComposeConstraints). A row's relations are its own tenant's:
	// relation predicates, counts, facets and includes hold every
	// tenant-scoped related row, at every depth, to the tenant of the
	// listed row it hangs from (filter.RelationScope.RowTenant), so a granted row of
	// another tenant is filtered and included by its own related rows.
	// Tenant is then not used; on a resource without a tenant column,
	// whose rows have no tenant, relations stay held to Tenant.
	Governance *filter.PolicyConstraints
	// Policy is the authorization constraint, ANDed with everything else.
	// A constraint names a system field, or exactly one of a request field
	// by name, a field without the filter capability by external name, or
	// any field by its column, hidden ones included; a name designating
	// more than one is filter.ErrAmbiguousPolicyField
	// (filter.ResourceSchema.PolicyField).
	Policy *filter.PolicyConstraints
	// Related is the caller's policy for the target table of each
	// policy-scoped relation (PolicyScoped), keyed by table: the related
	// rows a relation predicate may reach. A predicate on such a relation
	// without its table's policy is filter.ErrRelatedPolicyRequired.
	Related map[string]*filter.PolicyConstraints
	// IncludeDeleted shows soft-deleted rows.
	IncludeDeleted bool
}

// governed reports whether Governance replaces the tenant floor, as
// filter.ComposeConstraints decides: a nil or empty tree does not.
func (s Scope) governed() bool {
	governed := s.Governance != nil && !s.Governance.IsEmpty()
	return governed
}

// lookupTables are the tables s's policies read through their membership
// lookups (filter.PolicyConstraints.LookupTables), its governance's, its
// policy's and each related table's, sorted, each once: tables no resource
// need name, whose catalog a request reads before it compiles
// (resourceCore.ready).
func (s Scope) lookupTables() []string {
	tables := slices.Concat(s.Governance.LookupTables(), s.Policy.LookupTables())
	for _, related := range s.Related {
		tables = append(tables, related.LookupTables()...)
	}
	slices.Sort(tables)
	tables = slices.Compact(tables)
	return tables
}

// Statement is one parameterized SQL statement.
type Statement struct {
	SQL  string
	Args []any
}

// ListPlan is a list request compiled for its resource's provider
// (BuildList), or a count (BuildCount).
type ListPlan struct {
	// Page selects Columns for the page: up to Limit+1 rows, in keyset order.
	Page Statement
	// Fragment is Page's `WHERE … ORDER BY … LIMIT n` alone, with Page.Args,
	// for a caller that selects its own projection from the resource's table.
	Fragment string
	// Count is the matched population's size — filter, policy and search,
	// no cursor — when the request asked for it: a count's own statement,
	// which reads at most the count's bound of rows when it has one
	// (TotalsUpTo, UpTo).
	Count *Statement
	// Estimate reads the planner's estimate of Count's population, when the
	// request asks for an estimated total and the dialect estimates
	// (filter.Dialect.EstimateRows, read by filter.ScanEstimate). List
	// runs Count after it only for an estimate below EstimateThreshold.
	Estimate          *Statement
	EstimateThreshold int64
	// Facets counts the same population by the requested fields.
	Facets *filter.FacetQuery
	// Include names the relation fields to read once the page's keys are
	// known (IncludeQueries).
	Include []string
	// NoRows is a plan for no rows (ListRequest.NoRows), as a count's is:
	// Page, Fragment and Include are empty, and only Count, Estimate and
	// Facets run.
	NoRows bool
	// Keyset turns the fetched rows into a page (Page).
	Keyset filter.CursorPlan
	Limit  int

	table string
	// request is the composed list the plan compiled, which its includes
	// read with (IncludeQueries).
	request backend.ListRequest
}

// BuildList compiles req under scope s into the statements List runs: the
// tenant floor (or governance), soft-delete masking and policy ANDed with
// the request's filter, the request's sort with the key as the final keyset
// column, the cursor's seek, search, and the count and facets when asked.
// The SQL is the provider's dialect's, its parameters typed by the catalog
// the provider's checks have read (Provider.Check), so that CockroachDB
// takes them in every pgx execution mode: on CockroachDB, a resource whose
// tables no check has read yet is ErrCatalogUnchecked, never a statement
// binding parameters CockroachDB types itself, so call Provider.Check once
// every resource is bound, then build. A nil req is a first page
// with no filter; a request another resource parsed, a WithPaths view's or
// its base's included, is ErrForeign. A request that expands relations
// (Expand) is refused: List and ListPartial read an expansion's rows,
// which BuildList compiles no statement for.
func (a *resourceAPI) BuildList(req *ListRequest, s Scope) (*ListPlan, error) {
	r := a.core
	expansions := req.expansions()
	if len(expansions) > 0 {
		err := fmt.Errorf("quarry: %s: BuildList: the list request expands %s, whose rows List and ListPartial read", r.table, strings.Join(req.Expand(), ", "))
		return nil, err
	}
	listPlan, err := r.buildList(req, s)
	return listPlan, err
}

// buildList is BuildList of every request, its expansions left unread.
func (r *resourceCore) buildList(req *ListRequest, s Scope) (*ListPlan, error) {
	list, err := r.composeList(req, s)
	if err != nil {
		return nil, err
	}
	plan, err := r.listPlan(list)
	return plan, err
}

// listPlan compiles list, a composed list or count, into its plan.
func (r *resourceCore) listPlan(list backend.ListRequest) (*ListPlan, error) {
	compiled, err := sqlplan.CompileList(r.dialect, list)
	if err != nil {
		return nil, err
	}
	plan := &ListPlan{
		Page:              Statement(compiled.Page),
		Fragment:          compiled.Fragment,
		Count:             (*Statement)(compiled.Count),
		Estimate:          (*Statement)(compiled.Estimate),
		EstimateThreshold: list.EstimateThreshold,
		Facets:            compiled.Facets,
		Include:           list.Include,
		Keyset:            list.List.Plan(),
		Limit:             list.List.Limit(),
		NoRows:            list.NoRows,
		table:             r.table,
		request:           list,
	}
	if list.NoRows {
		plan.Page, plan.Fragment, plan.Include = Statement{}, "", nil
	}
	return plan, nil
}

// composeList composes req under scope s (BuildList) as the provider's
// executor runs it: the floor, governance and policy merged into the
// request's filter (filter.ComposeConstraints), the keyset, cursor, limit,
// search, count and facets, at the request's instant, the scope its
// relations are reached under, and the catalog its statements are typed
// by, what the provider's checks have read so far (Provider.typing).
func (r *resourceCore) composeList(req *ListRequest, s Scope) (backend.ListRequest, error) {
	if req == nil {
		req = &ListRequest{pageSize: r.pageSize, now: r.cfg.Now(), schema: r.filterSchema}
	}
	if req.schema != r.filterSchema {
		err := fmt.Errorf("quarry: %s: list request: %w", r.table, ErrForeign)
		return backend.ListRequest{}, err
	}
	composed, err := r.composeListOf(req, s, nil)
	return composed, err
}

// composeListOf is composeList of req, the resource's own, with target,
// when not nil, ANDed with the floor, governance and policy: a get's keys.
func (r *resourceCore) composeListOf(req *ListRequest, s Scope, target *filter.PolicyConstraint) (backend.ListRequest, error) {
	// A governed list's rows span tenants; a resource with a tenant column
	// holds each row's relations to the row's own.
	rowTenant := s.governed() && r.tenant != ""
	var tenant any
	if !rowTenant {
		bound, err := r.bindTenant(s)
		if err != nil {
			return backend.ListRequest{}, err
		}
		tenant = bound
	}
	policy := filter.ComposeConstraints(filter.RepositoryScope{
		TenantColumn: r.tenant, TenantID: tenant,
		DeleteColumn: r.deleted, IncludeDeleted: s.IncludeDeleted && r.deleted != "",
	}, s.Governance, s.Policy)
	if target != nil {
		// ComposeConstraints returns a new root, so the target extends no
		// caller's policy tree.
		policy.And = append(policy.And, &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{target}})
	}

	relations := filter.RelationScope{Tenant: tenant, Related: s.Related, Now: req.now}
	if rowTenant {
		relations.RowTenant = r.tenant
	}
	opts := []filter.ListOption{
		filter.ListLimit(req.pageSize),
		filter.ListMaxLimit(max(r.maxPageSize, req.pageSize)),
		filter.ListPolicy(policy),
		filter.ListNow(req.now),
		filter.ListCursor(req.cursor),
		filter.ListSearch(req.search),
		filter.ListWithTotal(req.total),
		filter.ListRelationScope(relations),
	}
	if req.filter != nil {
		opts = append(opts, filter.ListFilterAST(req.filter.AST()))
	}
	if req.sort != nil {
		opts = append(opts, filter.ListSortResult(req.sort))
	}
	if len(req.facets) > 0 {
		opts = append(opts, filter.ListFacets(req.facets...))
	}
	if req.countUpTo > 0 && req.total != filter.TotalNone {
		opts = append(opts, filter.ListCountUpTo(req.countUpTo))
	}
	lq, err := newListQuery(r.filterSchema, r.sortSchema, r.searchSchema, r.dialect, r.cfg)
	if err != nil {
		return backend.ListRequest{}, err
	}
	list, err := lq.Compose(opts...)
	if err != nil {
		return backend.ListRequest{}, err
	}
	// An expanded relation's keys are its expansion's, at its own cap.
	include := slices.DeleteFunc(slices.Clone(req.include), func(name string) bool {
		del := slices.ContainsFunc(req.expand, func(e listExpansion) bool {
			ok := e.name == name
			return ok
		})
		return del
	})
	composed := backend.ListRequest{
		Resource: r.desc, List: list, Include: include, Expand: backendExpansions(req.expand),
		Catalog: r.provider.typing(), NoRows: req.noRows, EstimateThreshold: r.estimateThreshold,
	}
	return composed, nil
}

// Page builds the page from rows fetched with plan.Page, in query order:
// truncated to the limit, restored to presentation order after a backward
// seek, with has-next / has-previous and both cursors read from the rows'
// columns.
func (r *Resource[T]) Page(items []T, plan *ListPlan) (*filter.Page[T], error) {
	read, err := r.core.planPage(rowsOf(items), plan)
	if err != nil {
		return nil, err
	}
	page := typedPage[T](read)
	return page, nil
}

// planPage is the page of rows fetched with plan.Page (Page,
// PagePointers).
func (r *resourceCore) planPage(rows rowSlice, plan *ListPlan) (rowsPage, error) {
	err := r.ownsPlan(plan)
	if err != nil {
		return rowsPage{}, err
	}
	page, err := r.page(rows, plan.Limit, plan.Keyset)
	return page, err
}

// pageCapacity is the rows a list of limit allocates its result for: the
// limit+1 rows the list reads, but no more than a list of the resource's
// default page size reads. A larger page grows its result past that as its
// rows arrive, so a large limit over a short result allocates no more up
// front than a default page does.
func (r *resourceCore) pageCapacity(limit int) int {
	capacity := min(limit, r.pageSize) + 1
	return capacity
}

// page builds the page of rows, fetched for a list of limit over keyset
// (Page), taking rows, which it may cut to the page's length:
// filter.NewPage builds it of the rows' indices, so the page's rules are
// filter's alone, and its rows are then held as filter.NewPage holds a
// page's items (rowsPage): none of rows' array for an empty page, which
// pageItems makes a new []T{}; a new slice in presentation order for a
// page read backward; and a prefix of rows, sharing their array, for one
// read forward.
func (r *resourceCore) page(rows rowSlice, limit int, keyset filter.CursorPlan) (rowsPage, error) {
	page, err := filter.NewPage(indices(rows.len()), limit, keyset, func(at int, column string) (any, error) {
		columnValue, err := r.columnValue(rows.at(at), column)
		return columnValue, err
	})
	if err != nil {
		return rowsPage{}, err
	}
	var held rowSlice
	switch {
	case len(page.Items) == 0:
	case keyset.Reverse:
		held = rows.gather(page.Items)
	default:
		held = rows
		held.truncate(len(page.Items))
	}
	page.Items = nil
	read := rowsPage{rows: held, Page: page}
	return read, nil
}

// PagePointers is Page for rows scanned as pointers.
func (r *Resource[T]) PagePointers(items []*T, plan *ListPlan) (*filter.Page[*T], error) {
	read, err := r.core.planPage(rowsOf(items), plan)
	if err != nil {
		return nil, err
	}
	page := typedPage[*T](read)
	return page, nil
}

// ReadPlan is a compiled read whose rows' related keys are read once the
// rows are known (IncludeQueries): a list's (ListPlan) or a get's
// (GetPlan).
type ReadPlan interface {
	read() plannedRead
}

// plannedRead is what a read plan compiled: the composed read, its
// includes the plan's Include, and the table it reads. built is false for
// a nil plan, of kind.
type plannedRead struct {
	kind    string
	built   bool
	table   string
	request backend.ListRequest
}

func (p *ListPlan) read() plannedRead {
	if p == nil {
		unbuilt := plannedRead{kind: "list"}
		return unbuilt
	}
	list := p.request
	list.Include = p.Include
	read := plannedRead{kind: "list", built: true, table: p.table, request: list}
	return read
}

// IncludeQueries returns, for each relation field plan includes, the
// statement reading its IDs for the owner keys (Key) of the rows plan
// read, a list's page or a get's rows, scoped as the read was. Read each
// one's rows with query.Scan, then attach the result with
// page.SetInclude(query.Field, rows). No keys need no statements.
func (a *resourceAPI) IncludeQueries(plan ReadPlan, ownerKeys []Key) ([]filter.IncludeQuery, error) {
	r := a.core
	list, err := r.ownsRead(plan)
	if err != nil {
		return nil, err
	}
	if len(list.Include) == 0 || len(ownerKeys) == 0 {
		return nil, nil
	}
	owners, err := r.ownerKeys(ownerKeys)
	if err != nil {
		return nil, err
	}
	includeQueries, err := sqlplan.Includes(r.dialect, list, owners)
	return includeQueries, err
}

// facetParam reports whether name is a list parameter a facets request
// reads. The others shape a page, and a facets request has none.
func facetParam(name string) bool {
	switch name {
	case filter.ParamFacets, filter.ParamFilter, filter.ParamSearch, filter.ParamIncludeDeleted:
		return true
	}
	return false
}

// ParseFacets reads a facets request's query parameters: facets, the JSON
// filter and the flat field filters, search and include_deleted, read and
// refused as ParseList reads and refuses them. A list parameter that shapes
// a page (cursor, sort, page_size, include_total, include, expand, fields,
// fields[relation]) is E2067, never accepted and ignored. BuildFacets
// compiles the request.
func (a *resourceAPI) ParseFacets(q url.Values) (*ListRequest, error) {
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if filter.IsListParam(name) && !facetParam(name) {
			err := listParamError(name, fmt.Sprintf("a facets request takes no %s: it counts the filtered rows and has no page", name))
			return nil, err
		}
	}
	facets, err := a.ParseList(q)
	return facets, err
}

// BuildFacets compiles a facets request (ParseFacets) under scope s into
// the facet statement Facets runs, the one BuildList compiles for a page
// asking for the same facets: the same filter, search, tenant floor,
// soft-delete masking and policy. A request naming no facets compiles to
// nil.
func (a *resourceAPI) BuildFacets(req *ListRequest, s Scope) (*filter.FacetQuery, error) {
	r := a.core
	plan, err := r.buildList(req, s)
	if err != nil {
		return nil, err
	}
	return plan.Facets, nil
}

// ParseFilter parses a filter query string.
func (a *resourceAPI) ParseFilter(query string) (*filter.ParsedFilter, error) {
	r := a.core
	parsedFilter, err := r.parseFilter(query, r.cfg)
	return parsedFilter, err
}

func (r *resourceCore) parseFilter(query string, cfg *core.ParserConfig) (*filter.ParsedFilter, error) {
	fp := filter.NewFilterParser(r.filterSchema, cfg)
	ast, err := fp.Parse(query)
	if err != nil {
		return nil, err
	}
	parsedFilterFor := filter.NewParsedFilterFor(r.filterSchema, ast)
	return parsedFilterFor, nil
}

// ParseRequestFilter parses a list request's filter: the JSON filter
// parameter (filter.ParamFilter) and the flat field parameters
// (status=active&price_gte=10, see filter.QueryParamParser), ANDed and bounded
// by the parser's limits as one filter. A parameter that is neither a list
// parameter (filter.Param*), a name filter.QueryParamAccept lists, nor a
// filterable field is E2071. An accepted name the parser reads itself, a
// list parameter or a flat filter on a field, is refused with a plain
// error (filter.CheckAcceptedParam). A list parameter given more than once
// is E2067, as in ParseList. The search parameter the search schema
// advertises (core.WithSearchParam) is a list parameter too. The parser's
// own configuration bounds the flat parameters, whatever opts say.
func (a *resourceAPI) ParseRequestFilter(q url.Values, opts ...filter.QueryParamOption) (*filter.ParsedFilter, error) {
	r := a.core
	err := r.listParamsOnce(q)
	if err != nil {
		return nil, err
	}
	now := r.cfg.Now()
	fp := filter.NewFilterParser(r.filterSchema, r.cfg).At(now)
	jsonAST, err := fp.Parse(q.Get(filter.ParamFilter))
	if err != nil {
		return nil, err
	}
	flatOpts := append(slices.Clone(opts), filter.QueryParamConfig(r.cfg))
	if r.searchParam != "" {
		flatOpts = append(flatOpts, filter.QueryParamAccept(r.searchParam))
	}
	qp, err := filter.NewQueryParamParser(r.filterSchema, flatOpts...)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, err
	}
	flatAST, err := qp.At(now).Parse(q)
	if err != nil {
		return nil, err
	}
	ast, err := fp.And(jsonAST, flatAST)
	if err != nil {
		return nil, err
	}
	requestFilter := filter.NewParsedFilterFor(r.filterSchema, ast)
	return requestFilter, nil
}

// ParseFilterMap parses a pre-decoded filter map into a ParsedFilter, skipping
// the JSON marshal/unmarshal roundtrip used by ParseFilter. Prefer this in
// adapter and service code that constructs filters from typed values:
//
//	parsed, err := sessions.ParseFilterMap(map[string]any{"user_id": userID})
//
// instead of
//
//	body, _ := json.Marshal(map[string]any{"user_id": userID})
//	parsed, err := sessions.ParseFilter(string(body))
func (a *resourceAPI) ParseFilterMap(m map[string]any) (*filter.ParsedFilter, error) {
	r := a.core
	fp := filter.NewFilterParser(r.filterSchema, r.cfg)
	ast, err := fp.ParseMap(m)
	if err != nil {
		return nil, err
	}
	filterMap := filter.NewParsedFilterFor(r.filterSchema, ast)
	return filterMap, nil
}

// ParseSort parses a sort parameter string.
func (a *resourceAPI) ParseSort(sortParam string) (*filter.SortResult, error) {
	r := a.core
	sort, err := filter.ParseSort(r.sortSchema, sortParam)
	return sort, err
}

// ListQuery returns a ListQuery builder for the provider's dialect,
// pre-loaded with this type's filter, sort, and search schemas and the
// parser's config, so ListFilter input is held to the same limits, codec
// and clock as ParseFilter. When the type declares `quarry:"...,search"`
// fields, a ListSearch query composes the dialect's search predicate. A
// computed column (ReadExpr) compiles as its expression. Its parameters are
// typed as BuildList's are, by the catalog the provider's checks have read
// when it is called, and on CockroachDB it is ErrCatalogUnchecked until
// Provider.Check has read the resource's tables. The error is otherwise
// filter.NewListQuery's, for a key the list cannot end its keyset on.
func (a *resourceAPI) ListQuery() (*filter.ListQuery, error) {
	r := a.core
	typed, err := sqlplan.Typed(r.dialect, r.provider.typing(), r.desc)
	if err != nil {
		return nil, err
	}
	query, err := newListQuery(r.filterSchema, r.sortSchema, r.searchSchema, typed, r.cfg)
	return query, err
}

func newListQuery(fs *filter.ResourceSchema, ss *filter.SortSchema, search *filter.SearchSchema, d filter.Dialect, cfg *core.ParserConfig) (*filter.ListQuery, error) {
	lq, err := filter.NewListQuery(fs, ss, d)
	if err != nil {
		return nil, err
	}
	listQuery := lq.WithFilterConfig(cfg).WithSearchSchema(search)
	return listQuery, nil
}

// ParseFilterWithCost applies a caller-selected cost budget for this call while
// preserving the resource's schema, codec, clock and other parser limits. The
// positive budget comes from server policy; request parsing uses ParseFilter.
func (a *resourceAPI) ParseFilterWithCost(query string, maxCost int) (*filter.ParsedFilter, error) {
	r := a.core
	if maxCost <= 0 {
		err := fmt.Errorf("quarry: filter cost budget must be positive")
		return nil, err
	}
	cfg := *r.cfg
	cfg.MaxCost = maxCost
	filterWithCost, err := r.parseFilter(query, &cfg)
	return filterWithCost, err
}
