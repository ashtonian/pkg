package quarryopenapi

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
)

// The media types quarry's routes read and write.
const (
	mediaJSON       = "application/json"
	mediaMergePatch = quarry.MediaTypeMergePatch
	mediaJSONPatch  = quarry.MediaTypeJSONPatch
)

// The header fields quarry's routes read and send.
const (
	headerETag              = "ETag"
	headerLocation          = "Location"
	headerPreferenceApplied = "Preference-Applied"
	headerCacheControl      = "Cache-Control"
	headerIfMatch           = "If-Match"
	headerIfNoneMatch       = "If-None-Match"
	headerPrefer            = "Prefer"
)

// The statuses of quarry's answers that are no refusal.
const (
	statusOK          = "200"
	statusCreated     = "201"
	statusNoContent   = "204"
	statusNotModified = "304"
)

// tagSchemas tags the schema routes' operations.
const tagSchemas = "schemas"

// describeResource adds the operations of p's routes, r's.
func (b *builder) describeResource(p Part, r *resource) error {
	b.doc.Tags = append(b.doc.Tags, Tag{Name: r.table})
	for _, route := range p.routes {
		kind, err := resourceKind(route)
		if err != nil {
			return err
		}
		op, err := b.resourceOperation(r, kind, route)
		if err != nil {
			err = fmt.Errorf("%s %s: %w", route.Method, route.Path, err)
			return err
		}
		at := joinPath(p.path, route.Path)
		err = b.add(at, route.Method, op)
		if err != nil {
			return err
		}
	}
	return nil
}

// resourceOperation is the operation of route, of kind, on r.
func (b *builder) resourceOperation(r *resource, kind routeKind, route exchange.Route) (*Operation, error) {
	op := &Operation{Tags: []string{r.table}, OperationID: kind.operationID(r.name), Responses: make(map[string]*Response)}
	op.Parameters = append(op.Parameters, pathParameters(route.Params)...)
	op.Parameters = append(op.Parameters, preferHeader(kind.writes()))
	var err error
	switch kind {
	case kindList, kindQuery, kindHTTPQuery:
		err = b.list(op, r, kind, route)
	case kindGet:
		err = b.get(op, r, route)
	case kindCreate:
		err = b.create(op, r, route)
	case kindReplace:
		err = b.replace(op, r, route)
	case kindUpdateOne, kindUpdateMany:
		err = b.update(op, r, kind, route)
	case kindDeleteOne, kindDeleteMany:
		err = b.remove(op, r, kind, route)
	case kindRestore:
		err = b.restore(op, r, route)
	}
	if err != nil {
		return nil, err
	}
	err = b.refusals(op, kind, route)
	if err != nil {
		return nil, err
	}
	return op, nil
}

// list describes a list by URL or by document.
func (b *builder) list(op *Operation, r *resource, kind routeKind, route exchange.Route) error {
	page, err := b.pageRef(r)
	if err != nil {
		return err
	}
	op.Responses[statusOK] = &Response{Description: "A page of rows.", Content: jsonContent(page)}
	if kind == kindQuery || kind == kindHTTPQuery {
		op.Summary = "List " + r.table + " by a JSON body"
		op.Description = "A list whose parameters are one JSON document, for a filter too long for a URL. Cursors work across GET, QUERY and POST."
		body, err := b.listBodyRef(r)
		if err != nil {
			return err
		}
		op.RequestBody = &RequestBody{Required: true, Content: jsonContent(body)}
		if kind == kindHTTPQuery {
			match := ifMatchHeader(false)
			match.Description = "Require the selected page to match this ETag or * (412 otherwise)."
			op.Parameters = append(op.Parameters, ifNoneMatchHeader(), match)
			headers := map[string]*Header{
				headerETag:         {Description: "The selected representation of the page.", Schema: &Schema{Type: Types{"string"}}},
				"Accept-Query":     {Description: "Supported query document types.", Schema: &Schema{Type: Types{"string"}}},
				headerCacheControl: {Description: "Caching policy for the scoped result.", Schema: &Schema{Type: Types{"string"}}},
			}
			op.Responses[statusOK].Headers = headers
			op.Responses[statusNotModified] = &Response{Description: "If-None-Match matches the selected page.", Headers: headers}
			op.Responses["406"] = &Response{Description: "No acceptable page representation."}
		}
		return nil
	}
	op.Summary = "List " + r.table
	op.Description = "A page of rows the filter matches, in the sort's order, under the field mask; with page_size=0, the facets or the total alone."
	params, err := b.listParameters(r, route.PageSize)
	if err != nil {
		return err
	}
	op.Parameters = append(op.Parameters, params...)
	op.Parameters = append(op.Parameters, ifNoneMatchHeader())
	op.Responses[statusNotModified] = &Response{Description: "If-None-Match is \"*\": the list is withheld."}
	return nil
}

// get describes the get of one row.
func (b *builder) get(op *Operation, r *resource, route exchange.Route) error {
	op.Summary = "Get one of " + r.table
	op.Description = "One row by its key, with the related keys and rows the request includes and expands."
	params, err := b.maskParameters(r)
	if err != nil {
		return err
	}
	op.Parameters = append(op.Parameters, params...)
	op.Parameters = append(op.Parameters, ifNoneMatchHeader(), ifMatchHeader(false))
	row, err := b.rowRef(r)
	if err != nil {
		return err
	}
	headers := tagHeaders(route.Tagged)
	op.Responses[statusOK] = &Response{Description: "The row.", Headers: headers, Content: jsonContent(row)}
	op.Responses[statusNotModified] = &Response{Description: "If-None-Match names the row's state: it is unchanged.", Headers: headers}
	return nil
}

// create describes the create of one row or of a batch.
func (b *builder) create(op *Operation, r *resource, route exchange.Route) error {
	op.Summary = "Create " + r.table
	op.Description = "One row, or a JSON array of rows as one batch. With on_conflict and resolution, a row whose key or unique value is held already is merged into or left as it is."
	body, err := b.createBody(r)
	if err != nil {
		return err
	}
	op.RequestBody = &RequestBody{Required: true, Content: jsonContent(body)}
	op.Parameters = append(op.Parameters, b.conflictParameters(r)...)
	answer, err := b.ref(r.name+suffixCreated, func() (*Schema, error) {
		extra := map[string]*Schema{memberIndexes: RefTo(componentCreateIndexes)}
		rows := []string{memberCreated, memberUpdated, memberExisting}
		created, err := b.answerSchema(r, suffixCreated, fmt.Sprintf("The rows of %s a create made, merged into and left.", r.table), rows, extra)
		return created, err
	})
	if err != nil {
		return err
	}
	headers := writeHeaders(route.Tagged)
	created := writeHeaders(route.Tagged)
	created[headerLocation] = &Header{Description: "The created row's URL, when the create made one row.", Schema: &Schema{Type: Types{"string"}}}
	op.Responses[statusCreated] = &Response{
		Description: "The create made every row it names. Under Prefer: return=minimal it has no body.",
		Headers:     created, Content: jsonContent(answer),
	}
	op.Responses[statusOK] = &Response{
		Description: "The create merged into or left a row it names, or names none.",
		Headers:     headers, Content: jsonContent(answer),
	}
	op.Responses[statusNoContent] = &Response{Description: "As 200, under Prefer: return=minimal.", Headers: headers}
	return nil
}

// createBody is a create's body: one row, or a batch of rows, as many as
// the resource writes at once. Each is a component, so a generator names
// the body's alternatives after them.
func (b *builder) createBody(r *resource) (*Schema, error) {
	row, err := b.ref(r.name+suffixCreate, func() (*Schema, error) {
		schema, err := b.createSchema(r)
		return schema, err
	})
	if err != nil {
		return nil, err
	}
	batch, err := b.ref(r.name+suffixCreateBatch, func() (*Schema, error) {
		rows := &Schema{Description: fmt.Sprintf("The rows a create of %s writes at once.", r.table), Type: Types{"array"}, Items: row}
		if r.doc.Write != nil && r.doc.Write.MaxRows > 0 {
			rows.MaxItems = &r.doc.Write.MaxRows
		}
		named, err := b.component(r.name+suffixCreateBatch, rows)
		return named, err
	})
	if err != nil {
		return nil, err
	}
	body := &Schema{AnyOf: []*Schema{row, batch}}
	return body, nil
}

// replace describes the replace of one row.
func (b *builder) replace(op *Operation, r *resource, route exchange.Route) error {
	op.Summary = "Replace one of " + r.table
	op.Description = "The row whole: a writable member the body leaves out resets to its default, or to null."
	op.Parameters = append(op.Parameters, ifMatchHeader(route.RequiresPrecondition))
	body, err := b.ref(r.name+suffixReplace, func() (*Schema, error) {
		schema, err := b.replaceSchema(r)
		return schema, err
	})
	if err != nil {
		return err
	}
	op.RequestBody = &RequestBody{Required: true, Content: jsonContent(body)}
	err = b.updated(op, r, route.Tagged)
	return err
}

// update describes the patch of one row, or of a batch's (kind).
func (b *builder) update(op *Operation, r *resource, kind routeKind, route exchange.Route) error {
	if r.doc.Patch == nil {
		err := fmt.Errorf("its schema document states no patch")
		return err
	}
	op.Summary = "Patch one of " + r.table
	op.Description = "A JSON Merge Patch, or a JSON Patch, of the row."
	if kind == kindUpdateMany {
		op.Summary = "Patch " + r.table + " by key"
		op.Description = "One patch of every row the id[] keys name; a key that names none is a failed entry."
		op.Parameters = append(op.Parameters, idsParameter())
	} else {
		op.Parameters = append(op.Parameters, ifMatchHeader(route.RequiresPrecondition))
	}
	merge, err := b.ref(r.name+suffixMergePatch, func() (*Schema, error) {
		schema, err := b.mergePatchSchema(r)
		return schema, err
	})
	if err != nil {
		return err
	}
	operations, err := b.ref(r.name+suffixJSONPatch, func() (*Schema, error) {
		schema, err := b.jsonPatchSchema(r)
		return schema, err
	})
	if err != nil {
		return err
	}
	op.RequestBody = &RequestBody{Required: true, Content: map[string]*MediaType{
		mediaMergePatch: {Schema: merge},
		mediaJSON:       {Schema: merge},
		mediaJSONPatch:  {Schema: operations},
	}}
	tagged := route.Tagged && kind == kindUpdateOne
	err = b.updated(op, r, tagged)
	return err
}

// restore describes the restore of one soft-deleted row.
func (b *builder) restore(op *Operation, r *resource, route exchange.Route) error {
	op.Summary = "Restore one of " + r.table
	op.Description = "Un-deletes a soft-deleted row."
	err := b.updated(op, r, route.Tagged)
	return err
}

// updated describes the answers of a write that leaves its rows in place.
func (b *builder) updated(op *Operation, r *resource, tagged bool) error {
	answer, err := b.ref(r.name+suffixUpdated, func() (*Schema, error) {
		extra := map[string]*Schema{memberFailed: failures()}
		updated, err := b.answerSchema(r, suffixUpdated, fmt.Sprintf("The rows of %s as the write left them, and the keys of a batch that matched none.", r.table), []string{memberUpdated}, extra)
		return updated, err
	})
	if err != nil {
		return err
	}
	headers := writeHeaders(tagged)
	op.Responses[statusOK] = &Response{Description: "The rows as the write left them.", Headers: headers, Content: jsonContent(answer)}
	op.Responses[statusNoContent] = &Response{Description: "As 200, under Prefer: return=minimal.", Headers: headers}
	return nil
}

// remove describes the delete of one row, or of a batch's (kind).
func (b *builder) remove(op *Operation, r *resource, kind routeKind, route exchange.Route) error {
	op.Summary = "Delete one of " + r.table
	op.Description = "Deletes the row: soft-deletes it where the resource keeps deleted rows."
	if kind == kindDeleteMany {
		op.Summary = "Delete " + r.table + " by key"
		op.Description = "Deletes every row the id[] keys name; a key that names none is a failed entry."
		op.Parameters = append(op.Parameters, idsParameter())
	} else {
		op.Parameters = append(op.Parameters, ifMatchHeader(route.RequiresPrecondition))
	}
	answer, err := b.ref(r.name+suffixDeleted, func() (*Schema, error) {
		extra := map[string]*Schema{memberFailed: failures()}
		deleted, err := b.answerSchema(r, suffixDeleted, fmt.Sprintf("The rows of %s as they were, and the keys of a batch that matched none.", r.table), []string{memberDeleted}, extra)
		return deleted, err
	})
	if err != nil {
		return err
	}
	headers := writeHeaders(false)
	op.Responses[statusOK] = &Response{Description: "The rows as they were.", Headers: headers, Content: jsonContent(answer)}
	op.Responses[statusNoContent] = &Response{Description: "As 200, under Prefer: return=minimal.", Headers: headers}
	return nil
}

// describeSchemas adds the schema routes' operations.
func (b *builder) describeSchemas(p Part) error {
	b.doc.Tags = append(b.doc.Tags, Tag{Name: tagSchemas, Description: "Each resource's native schema document."})
	for _, route := range p.routes {
		kind, err := schemaKind(route)
		if err != nil {
			return err
		}
		op := &Operation{Tags: []string{tagSchemas}, OperationID: kind.operationID(""), Responses: make(map[string]*Response)}
		op.Parameters = append(op.Parameters, preferHeader(false))
		switch kind {
		case kindSchema:
			op.Summary = "Get a resource's schema document"
			resources := make([]any, 0)
			for _, name := range b.reg.ResourceNames() {
				resources = append(resources, name)
			}
			resource := &Parameter{Name: "resource", In: "path", Required: true, Schema: &Schema{Type: Types{"string"}, Enum: resources}}
			op.Parameters = append(op.Parameters, resource, ifNoneMatchHeader(), ifMatchHeader(false))
			headers := map[string]*Header{
				headerETag:         {Description: "The document's revision.", Schema: &Schema{Type: Types{"string"}}},
				headerCacheControl: {Description: "no-store for a resource whose document depends on the request's view.", Schema: &Schema{Type: Types{"string"}}},
			}
			op.Responses[statusOK] = &Response{Description: "The schema document.", Headers: headers, Content: jsonContent(RefTo(componentSchemaDocument))}
			op.Responses[statusNotModified] = &Response{Description: "If-None-Match names the document's revision: it is unchanged.", Headers: headers}
		case kindSchemas:
			op.Summary = "List every resource's schema document"
			op.Responses[statusOK] = &Response{Description: "Every schema document.", Content: jsonContent(RefTo(componentSchemaList))}
		}
		err = b.refusals(op, kind, route)
		if err != nil {
			return err
		}
		at := joinPath(p.path, route.Path)
		err = b.add(at, route.Method, op)
		if err != nil {
			return err
		}
	}
	return nil
}

// ref is the reference to the component name, built by build on first
// use.
func (b *builder) ref(name string, build func() (*Schema, error)) (*Schema, error) {
	if b.doc.Components.Schemas[name] != nil {
		ref := RefTo(name)
		return ref, nil
	}
	ref, err := build()
	return ref, err
}

// pageRef, rowRef and listBodyRef are r's page, row and list body
// components.
func (b *builder) pageRef(r *resource) (*Schema, error) {
	ref, err := b.ref(r.name+suffixPage, func() (*Schema, error) {
		schema, err := b.pageSchema(r)
		return schema, err
	})
	return ref, err
}

func (b *builder) rowRef(r *resource) (*Schema, error) {
	ref, err := b.ref(r.name+suffixRow, func() (*Schema, error) {
		schema, err := b.rowSchema(r)
		return schema, err
	})
	return ref, err
}

func (b *builder) listBodyRef(r *resource) (*Schema, error) {
	ref, err := b.ref(r.name+suffixListBody, func() (*Schema, error) {
		schema, err := b.listBodySchema(r)
		return schema, err
	})
	return ref, err
}

// failures is a batch's failed keys.
func failures() *Schema {
	array := &Schema{Type: Types{"array"}, Items: RefTo(componentFailure)}
	return array
}

// jsonContent is a body of schema in JSON.
func jsonContent(schema *Schema) map[string]*MediaType {
	content := map[string]*MediaType{mediaJSON: {Schema: schema}}
	return content
}

// tagHeaders are the header fields a one-row read sends: its ETag when the
// routes tag rows.
func tagHeaders(tagged bool) map[string]*Header {
	if !tagged {
		return nil
	}
	headers := map[string]*Header{headerETag: {Description: "The row's state, for If-Match and If-None-Match.", Schema: &Schema{Type: Types{"string"}}}}
	return headers
}

// writeHeaders are the header fields a write sends: the preference it
// applied, and for one row its ETag when the routes tag rows.
func writeHeaders(tagged bool) map[string]*Header {
	headers := tagHeaders(tagged)
	if headers == nil {
		headers = make(map[string]*Header)
	}
	headers[headerPreferenceApplied] = &Header{Description: "The return preference the answer applied.", Schema: &Schema{Type: Types{"string"}}}
	return headers
}

// refusals adds the refusals route, of kind, answers to op, quarry's
// (routeKind.codes, each answered with exchange.Status) and the
// application's (Refusals): a response per status, each a component the
// routes of kind share, whose problem's code is one of those the status
// answers. A status's codes depend on the kind alone, RequiresPrecondition
// adding a status of its own (428), so every route of a kind shares each
// status's component; one that would answer a status with other codes is
// refused rather than described by another route's.
func (b *builder) refusals(op *Operation, kind routeKind, route exchange.Route) error {
	byStatus := make(map[int][]Refusal)
	for _, code := range kind.codes(route.RequiresPrecondition) {
		status := exchange.Status(code)
		refusal := Refusal{Status: status, Code: code.String(), Message: code.ErrorMessage()}
		if code == quarry.ECodeUnsupportedMediaType {
			refusal.Headers = acceptHeaders(route.Method)
		}
		byStatus[status] = append(byStatus[status], refusal)
	}
	for _, refusal := range b.applicationRefusals {
		byStatus[refusal.Status] = append(byStatus[refusal.Status], refusal)
	}
	if b.doc.Components.Responses == nil {
		b.doc.Components.Responses = make(map[string]*Response)
	}
	for _, status := range slices.Sorted(maps.Keys(byStatus)) {
		text := strconv.Itoa(status)
		name := exported(kind.verb()) + text
		refused := problemResponse(byStatus[status])
		existing, shared := b.doc.Components.Responses[name]
		if shared && existing.Description != refused.Description {
			err := fmt.Errorf("%s answers %d with other codes than another %s route", op.OperationID, status, kind.verb())
			return err
		}
		b.doc.Components.Responses[name] = refused
		op.Responses[text] = &Response{Ref: "#/components/responses/" + name}
	}
	return nil
}

// acceptHeaders are the fields a 415 (E2123) to a request of method
// lists the media types its route reads in, named as exchange sends them
// (exchange.Accepted).
func acceptHeaders(method string) map[string]*Header {
	sent := exchange.ResponseHeader{Accepted: exchange.Accepted{Method: method, Media: []string{mediaJSON}}}
	headers := make(map[string]*Header)
	for name := range sent.All() {
		headers[name] = &Header{Description: "The media types the route reads a request body in.", Schema: &Schema{Type: Types{"string"}}}
	}
	return headers
}

// problemResponse is the refusal of a request with one of refusals'
// codes, sending the header fields each names.
func problemResponse(refusals []Refusal) *Response {
	enum := make([]any, len(refusals))
	lines := make([]string, len(refusals))
	var headers map[string]*Header
	for i, refusal := range refusals {
		enum[i] = refusal.Code
		lines[i] = fmt.Sprintf("- %s: %s", refusal.Code, refusal.Message)
		if len(refusal.Headers) > 0 && headers == nil {
			headers = make(map[string]*Header)
		}
		maps.Copy(headers, refusal.Headers)
	}
	// The codes narrow the shared Problem beside its reference, so a
	// generator types every refusal as Problem.
	schema := RefTo(componentProblem)
	schema.Properties = map[string]*Schema{"code": {Enum: enum}}
	description := "Refused:\n" + strings.Join(lines, "\n")
	refused := &Response{Description: description, Headers: headers, Content: jsonContent(schema)}
	return refused
}

// pathParameters are an item route's key segments, one per key column.
func pathParameters(columns []string) []*Parameter {
	params := make([]*Parameter, len(columns))
	for i, column := range columns {
		params[i] = &Parameter{
			Name: column, In: "path", Required: true,
			Description: "The key column's text; text the column cannot hold names no row (404).",
			Schema:      &Schema{Type: Types{"string"}},
		}
	}
	return params
}

// preferHeader is the Prefer field a route reads: return=minimal or
// representation on a write, and handling=strict, which refuses a
// preference the route cannot apply.
func preferHeader(write bool) *Parameter {
	description := "handling=strict refuses a preference the route does not apply (E2102)."
	if write {
		description = "return=minimal answers without the rows (204, or 201 with no body); " + description
	}
	param := &Parameter{Name: headerPrefer, In: "header", Description: description, Schema: &Schema{Type: Types{"string"}}}
	return param
}

// ifMatchHeader is If-Match on a one-row route: the write or read holds
// only while the row's state is one it names. required on routes that
// require a precondition (exchange.RequirePreconditions).
func ifMatchHeader(required bool) *Parameter {
	param := &Parameter{
		Name: headerIfMatch, In: "header", Required: required,
		Description: "Holds the request to the row's state an ETag names, or \"*\" for any (412 otherwise).",
		Schema:      &Schema{Type: Types{"string"}},
	}
	return param
}

// ifNoneMatchHeader is If-None-Match on a read: 304 while it names the
// target's state.
func ifNoneMatchHeader() *Parameter {
	param := &Parameter{
		Name: headerIfNoneMatch, In: "header",
		Description: "Withholds an unchanged answer: 304 while it names the target's state, or is \"*\".",
		Schema:      &Schema{Type: Types{"string"}},
	}
	return param
}

// idsParameter is a batch's keys.
func idsParameter() *Parameter {
	one := 1
	explode := true
	param := &Parameter{
		Name: exchange.ParamIDs, In: "query", Required: true, Style: "form", Explode: &explode,
		Description: "The key of each row, the parameter repeated.",
		Schema:      &Schema{Type: Types{"array"}, Items: &Schema{Type: Types{"string"}}, MinItems: &one},
	}
	return param
}

// conflictParameters are a create's conflict target and resolution.
func (b *builder) conflictParameters(r *resource) []*Parameter {
	targets := []any{quarry.KeyConflict}
	for _, unique := range r.doc.Unique {
		targets = append(targets, unique.Name)
	}
	resolutions := []any{exchange.ResolutionSkip}
	if slices.Contains(r.doc.Operations, string(quarry.OperationUpdate)) {
		resolutions = append(resolutions, exchange.ResolutionMerge)
	}
	onConflict := &Parameter{
		Name: exchange.ParamOnConflict, In: "query",
		Description: "The conflict target, given with resolution: a unique constraint's name, or " + quarry.KeyConflict + " for the key.",
		Schema:      &Schema{Type: Types{"string"}, Enum: targets},
	}
	resolution := &Parameter{
		Name: exchange.ParamResolution, In: "query",
		Description: "What a row whose target is held already does, given with on_conflict: merge into the held row, or skip it.",
		Schema:      &Schema{Type: Types{"string"}, Enum: resolutions},
	}
	params := []*Parameter{onConflict, resolution}
	return params
}

// totalsSchema is include_total's schema: the totals r's lists answer
// (ListSchema.Totals), or both for a document without list bounds.
func totalsSchema(r *resource) *Schema {
	totals := []string{string(filter.TotalExact), string(filter.TotalEstimated)}
	if r.doc.List != nil && len(r.doc.List.Totals) > 0 {
		totals = make([]string, len(r.doc.List.Totals))
		for i, t := range r.doc.List.Totals {
			totals[i] = string(t)
		}
	}
	schema := &Schema{Type: Types{"string"}, Enum: enumOf(totals)}
	return schema
}

// totalsDescription is include_total's description: where the total goes,
// and the most rows its count reads (ListSchema.TotalsUpTo).
func totalsDescription(r *resource) string {
	description := "Counts the rows the list matches in page_info.total_count."
	if r.doc.List == nil || r.doc.List.TotalsUpTo == 0 {
		return description
	}
	bound := r.doc.List.TotalsUpTo
	description = fmt.Sprintf("%s A count reads at most %d rows, so a counted total of %d means %d or more.", description, bound, bound, bound)
	return description
}

// listParameters are a GET list's query parameters: the JSON filter, the
// flat filters, and the list parameters, defaultPageSize the rows of a
// request that names no page size (exchange.Route.PageSize).
func (b *builder) listParameters(r *resource, defaultPageSize int) ([]*Parameter, error) {
	filterName, err := b.filterName(r.table)
	if err != nil {
		return nil, err
	}
	params := []*Parameter{{
		Name: filter.ParamFilter, In: "query",
		Description: "A JSON filter, ANDed with the flat filters.",
		Content:     jsonContent(RefTo(filterName)),
	}}
	flat, err := b.flatParameters(r)
	if err != nil {
		return nil, err
	}
	params = append(params, flat...)
	if r.doc.Sort != nil {
		sorts := make([]string, 0, 2*len(r.doc.Sort.Fields))
		for _, name := range slices.Sorted(maps.Keys(r.doc.Sort.Fields)) {
			sorts = append(sorts, name, "-"+name)
		}
		sort := commaList(filter.ParamSort, "The sort fields, each descending after a \"-\".", nameEnum(sorts, b.open(r)))
		if r.doc.Sort.MaxFields > 0 {
			sort.Schema.MaxItems = &r.doc.Sort.MaxFields
		}
		params = append(params, sort)
	}
	pageSize := &Schema{Type: Types{"integer"}, Minimum: number("0")}
	if defaultPageSize > 0 {
		pageSize.Default = []byte(strconv.Itoa(defaultPageSize))
	}
	params = append(params,
		&Parameter{Name: filter.ParamCursor, In: "query", Description: "A page_info cursor: the page before or after.", Schema: &Schema{Type: Types{"string"}}},
		&Parameter{Name: filter.ParamPageSize, In: "query", Description: "Rows per page; above the list's maximum, its maximum. 0 asks for the facets or the total alone.", Schema: pageSize},
		&Parameter{Name: filter.ParamIncludeTotal, In: "query", Description: totalsDescription(r), Schema: totalsSchema(r)},
	)
	if r.keepsDeletedRows() {
		params = append(params, &Parameter{Name: filter.ParamIncludeDeleted, In: "query", Description: "Lists soft-deleted rows too.", Schema: &Schema{Type: Types{"boolean"}}})
	}
	search := r.doc.Search
	if search != nil && search.Enabled {
		names := []string{search.Param}
		if search.Param != filter.ParamSearch {
			names = append(names, filter.ParamSearch)
		}
		for _, name := range names {
			param := &Parameter{Name: name, In: "query", Description: "Free-text search over " + strings.Join(search.Fields, ", ") + ". Give one of " + strings.Join(names, " and ") + ".", Schema: &Schema{Type: Types{"string"}}}
			params = append(params, param)
		}
	}
	if slices.Contains(r.doc.Operations, string(quarry.OperationFacets)) {
		facets := commaList(filter.ParamFacets, "The fields whose counts the page carries in facets.", nameEnum(r.facetable(), b.open(r)))
		params = append(params, facets)
	}
	masks, err := b.maskParameters(r)
	if err != nil {
		return nil, err
	}
	params = append(params, masks...)
	return params, nil
}

// maskParameters are the parameters a list and a get read to shape rows:
// the field mask, the relations included and expanded, and each expanded
// relation's field mask.
func (b *builder) maskParameters(r *resource) ([]*Parameter, error) {
	open := b.open(r)
	var params []*Parameter
	if r.doc.Mask != nil {
		params = append(params, commaList(filter.ParamFields, "The members each row carries.", nameEnum(r.doc.Mask.Fields, open)))
	}
	included := r.relations(false)
	if len(included) > 0 || open {
		params = append(params, commaList(filter.ParamInclude, "The relations whose related keys the answer carries in _relations.", nameEnum(included, open)))
	}
	expanded := r.relations(true)
	if len(expanded) > 0 || open {
		params = append(params, commaList(filter.ParamExpand, "The relations whose related keys and rows the answer carries in _relations and _expanded.", nameEnum(expanded, open)))
	}
	masks, err := b.expandFields(r)
	if err != nil {
		return nil, err
	}
	for _, param := range slices.Sorted(maps.Keys(masks)) {
		params = append(params, commaList(param, "The members each expanded row of the relation carries.", masks[param]))
	}
	return params, nil
}

// commaList is a query parameter whose names are given comma-separated in
// one value.
func commaList(name, description string, schema *Schema) *Parameter {
	explode := false
	param := &Parameter{Name: name, In: "query", Description: description, Style: "form", Explode: &explode, Schema: schema}
	return param
}

// flatParameters are r's flat filters: a parameter per field and operator
// a flat filter applies (filter.FlatParam), each named as the parser reads
// it, and none a list parameter or another field's flat filter takes.
func (b *builder) flatParameters(r *resource) ([]*Parameter, error) {
	reserved := make(map[string]bool)
	if r.doc.Search != nil {
		reserved[r.doc.Search.Param] = true
	}
	var params []*Parameter
	taken := make(map[string]bool)
	for _, name := range r.filterFields() {
		field := r.doc.Filter.Fields[name]
		for _, op := range flatOperators(field) {
			param, ok := filter.FlatParam(name, op)
			if !ok || taken[param] || reserved[param] || filter.IsListParam(param) || !r.reads(param, name) {
				continue
			}
			taken[param] = true
			flat := b.flatParameter(param, name, op, field)
			params = append(params, flat)
		}
	}
	return params, nil
}

// flatOperators are the operators of field a flat parameter may apply, in
// the operator table's order: declaring one null test allows the null
// tests both.
func flatOperators(field client.FilterFieldSchema) []filter.FilterOperator {
	declared := make(map[filter.FilterOperator]bool, len(field.Operators))
	for _, op := range field.Operators {
		declared[filter.FilterOperator(op)] = true
	}
	nullTest := declared[filter.OpNull] || declared[filter.OpNotNull] || declared[filter.OpExists]
	if nullTest {
		declared[filter.OpNull], declared[filter.OpNotNull] = true, true
	}
	var ops []filter.FilterOperator
	for _, key := range filter.OperatorKeys() {
		op := filter.FilterOperator(strings.TrimPrefix(key, "$"))
		if declared[op] {
			ops = append(ops, op)
		}
	}
	return ops
}

// reads reports whether the parser reads param as a flat filter on field:
// the first of the names param may filter that is a field of r's is it
// (filter.FlatParamFields).
func (r *resource) reads(param, field string) bool {
	for _, name := range filter.FlatParamFields(param) {
		_, isField := r.doc.Filter.Fields[name]
		if isField {
			reads := name == field
			return reads
		}
	}
	return false
}

// flatParameter is the flat filter param, applying op to field.
func (b *builder) flatParameter(param, name string, op filter.FilterOperator, field client.FilterFieldSchema) *Parameter {
	operand := operandOf(field)
	if isDocument(field) {
		// A query parameter's value is text, which a document field
		// compares as a JSON string.
		operand = &Schema{Type: Types{"string"}}
	}
	description := fmt.Sprintf("Filters %s by $%s.", name, op)
	explode := false
	switch op {
	case filter.OpEq:
		explode = true
		description = fmt.Sprintf("Filters %s by $eq; given more than once, by $in of every value.", name)
		operand = &Schema{Type: Types{"array"}, Items: operand}
	case filter.OpIn, filter.OpNin:
		operand = &Schema{Type: Types{"array"}, Items: operand}
		description = fmt.Sprintf("Filters %s by $%s of the comma-separated values.", name, op)
	case filter.OpNull, filter.OpNotNull:
		operand = &Schema{Type: Types{"boolean"}}
	case filter.OpLike, filter.OpILike:
		operand = &Schema{Type: Types{"string"}}
	case filter.OpContains:
		if core.FieldType(field.DataType) == core.FieldTypeArray {
			operand = elementOperand(field)
		}
	}
	flat := &Parameter{Name: param, In: "query", Description: description, Schema: operand}
	if operand.Type != nil && operand.Type[0] == "array" {
		flat.Style = "form"
		flat.Explode = &explode
	}
	return flat
}
