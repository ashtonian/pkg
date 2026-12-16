package quarry

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
)

// A get reads rows by key on the list executor: the list of a filter on
// the keys under the floor a list in the same scope reads, its page size
// the number of keys. Its field mask, includes and expansions are a
// list's, so the executors take no operation of their own for it.

// GetInput is a get request in transport-neutral form: the parameters
// ParseGet reads from a query string, already split. ParseGetInput
// validates it as ParseGet validates a query, with the same limits and
// error codes, so an RPC or message handler serves the same gets as an
// HTTP endpoint.
type GetInput struct {
	// Include, Fields and Expand are field names, as ListInput's are: each
	// trimmed, and empty and repeated names dropped.
	Include []string
	Fields  []string
	Expand  []string
	// ExpandFields is the field mask of each expanded relation's rows, by
	// relation, as ListInput's is.
	ExpandFields map[string][]string
}

// GetRequest is a get request validated against its resource: the field
// mask, includes and expansions a list request reads, and nothing that
// shapes a page. Only a resource's parsers make one (ParseGet,
// ParseGetInput), and only that resource's gets read it (ErrForeign).
type GetRequest struct {
	// list is the request as a list of one row reads it.
	list *ListRequest
}

// Include names the relation fields whose related keys the row carries.
func (req *GetRequest) Include() []string {
	include := req.list.Include()
	return include
}

// Expand names the Expandable relations whose related rows the row
// carries beside their keys.
func (req *GetRequest) Expand() []string {
	expand := req.list.Expand()
	return expand
}

// ExpandFields is the field mask of an expanded relation's rows, as
// ListRequest.ExpandFields is.
func (req *GetRequest) ExpandFields(relation string) []string {
	expandFields := req.list.ExpandFields(relation)
	return expandFields
}

// Fields is the response field mask, as ListRequest.Fields is; empty is
// every field.
func (req *GetRequest) Fields() []string {
	fields := req.list.Fields()
	return fields
}

// FieldMembers is the field mask as the JSON members its fields encode as,
// as ListRequest.FieldMembers is.
func (req *GetRequest) FieldMembers() []string {
	members := req.list.FieldMembers()
	return members
}

// ParseGetInput validates a get request against its resource as
// ParseListInput validates a list's: the includes, the field mask and the
// expansions with their field masks, for a page of one row.
func (a *resourceAPI) ParseGetInput(in GetInput) (*GetRequest, error) {
	list, err := a.ParseListInput(ListInput{Include: in.Include, Fields: in.Fields, Expand: in.Expand, ExpandFields: in.ExpandFields, PageSize: 1})
	if err != nil {
		return nil, err
	}
	req := &GetRequest{list: list}
	return req, nil
}

// ParseGet reads a get request's query parameters into a GetInput and
// validates it with ParseGetInput: include, fields, expand and each
// expanded relation's fields[relation], each one comma-separated value
// given once, as ParseList reads them. A get reads one row by its key, so
// any other parameter, a list's (filter, sort, cursor, page_size…) or a
// field filter, is E2067 naming it, as is one given twice. The parameters
// AcceptParams names are the server's own, and read by it.
func (a *resourceAPI) ParseGet(q url.Values) (*GetRequest, error) {
	r := a.core
	var in GetInput
	for _, name := range slices.Sorted(maps.Keys(q)) {
		values := q[name]
		if len(values) == 0 || slices.Contains(r.accepted, name) {
			continue
		}
		relation, masks := filter.ExpandFieldsRelation(name)
		var dst *[]string
		switch {
		case masks:
		case name == filter.ParamInclude:
			dst = &in.Include
		case name == filter.ParamFields:
			dst = &in.Fields
		case name == filter.ParamExpand:
			dst = &in.Expand
		default:
			err := listParamError(name, fmt.Sprintf("a get reads one row by its key and takes no %s parameter", name))
			return nil, err
		}
		if len(values) > 1 {
			err := listParamError(name, fmt.Sprintf("%s is given %d times; a get parameter is given once", name, len(values)))
			return nil, err
		}
		names := splitNames(values[0])
		if dst != nil {
			*dst = names
			continue
		}
		if in.ExpandFields == nil {
			in.ExpandFields = map[string][]string{}
		}
		in.ExpandFields[relation] = names
	}
	req, err := a.ParseGetInput(in)
	return req, err
}

// Row is a row a get read (Get, GetPartial), with what its request
// includes and expands of it, as a page carries them of its items
// (filter.Page): the related keys of each relation it includes or expands,
// the relations whose keys were cut at their cap, and each expanded
// relation's rows by their keys' text (ExpandedRowsOf). It encodes as
// Item's JSON object followed by the members _relations, _truncated and
// _expanded, each only when not empty (MarshalJSONTo).
type Row[T any] struct {
	Item T
	// Relations are the related keys of each relation the request
	// includes or expands, by relation, each key by its text.
	Relations map[string][]string
	// Truncated names the relations whose keys were cut at the per-owner
	// cap (filter.WithMaxIncludePerRelation, ExpandLimit).
	Truncated []string
	// Expanded holds each expanded relation's rows, by relation and then
	// the related key's text, as Relations names them. Each row is the
	// related resource's, as it encodes under the relation's field mask.
	Expanded map[string]map[string]any
}

// GetResult is what GetMany reports: the rows the scope reaches, in the
// order of the keys that name them, each once, and the keys it reaches no
// row for, with what the request includes and expands of the rows, as a
// page carries them, by the owner's key text.
type GetResult[T any] struct {
	// Found are the rows, in the order their keys were first named.
	Found []T
	// Missing are the keys, as given and each once, that name no row the
	// scope reaches.
	Missing []Key
	// Relations, Truncated and Expanded are a page's (filter.Page), by
	// relation and then the owner's key text.
	Relations map[string]map[string][]string
	Truncated map[string][]string
	Expanded  map[string]map[string]any
}

// Get reads the row with key under scope s, exactly as a list in the same
// scope reaches it: its tenant, or its governance; live rows unless
// s.IncludeDeleted; its policy. A key the scope reaches no row for is
// ErrNotFound, whether no row has it or the scope hides it, which the
// error does not tell apart, so a caller outside the scope learns nothing
// of the row; one it reaches several rows for, as UnverifiedKey admits, is
// ErrKeyRepeated. The row carries every field (List reads every column whatever
// the mask names) and what req includes and expands of it; a nil req reads
// the row alone. A key its columns cannot hold is ErrKeyInvalid. Outside a
// transaction it reads on the provider's reader when it was opened with
// one, unless the get asks for the writer (Primary).
func (r *Resource[T]) Get(ctx context.Context, req *GetRequest, key Key, s Scope, opts ...GetOption) (Row[T], error) {
	read, err := r.core.get(ctx, req, []Key{key}, s, opts, false)
	if err != nil {
		return Row[T]{}, err
	}
	items := pageItems[T](read.page)
	row, err := oneRow(r.core.table, read, items)
	return row, err
}

// GetPartial reads the row as Get does under the request's field mask
// (GetRequest.Fields), selecting only the columns of the fields it names
// and the key's, as ListPartial does: the item carries those fields alone
// (Partial). Without a mask it reads every column, and the item carries
// every field.
func (r *Resource[T]) GetPartial(ctx context.Context, req *GetRequest, key Key, s Scope, opts ...GetOption) (Row[Partial[T]], error) {
	read, err := r.core.get(ctx, req, []Key{key}, s, opts, true)
	if err != nil {
		return Row[Partial[T]]{}, err
	}
	items := partialItems(pageItems[T](read.page), read.mask)
	row, err := oneRow(r.core.table, read, items)
	return row, err
}

// GetMany reads the rows with keys under scope s, as Get reads one, in one
// list of a filter on the keys: at most the resource's maximum page size of
// keys (PageSize), each counted once, and, for a request that expands
// relations, as many as each owner's share of the related rows a read
// expands (MaxExpandRows) holds one row for; ErrTooManyRows beyond either,
// before anything is read. A key named twice is one row's, found or
// missing once; a key several rows have fails the get with ErrKeyRepeated.
// No keys read nothing.
func (r *Resource[T]) GetMany(ctx context.Context, req *GetRequest, keys []Key, s Scope, opts ...GetOption) (GetResult[T], error) {
	read, err := r.core.get(ctx, req, keys, s, opts, false)
	if err != nil {
		return GetResult[T]{}, err
	}
	found, missing := read.split(keys)
	res := GetResult[T]{
		Found:     typedRows[T](found),
		Missing:   missing,
		Relations: read.page.Relations,
		Truncated: read.page.Truncated,
		Expanded:  read.page.Expanded,
	}
	return res, nil
}

// GetPlan is a get compiled for its resource's provider (BuildGet,
// BuildExists): the statement Get, GetMany or Exists runs, and the
// relations to read once its rows' keys are known.
type GetPlan struct {
	// Rows selects the rows of Keys the scope reaches, each key's at most
	// once unless the resource is declared UnverifiedKey,
	// under the floor a list in the scope reads: the resource's Columns, or
	// an existence check's key columns alone. Under ForUpdate it carries
	// the dialect's row lock (filter.Dialect.RowLock), which holds the rows
	// until the transaction it runs in ends. Nil for a get of no keys,
	// which reads nothing.
	Rows *Statement
	// Keys are the distinct keys the get reads, as the database holds
	// them, in the order first named: a key whose row Rows does not return
	// is one the scope reaches no row of (ErrNotFound, GetResult.Missing).
	Keys []Key
	// Include names the relation fields to read once the rows' keys are
	// known (IncludeQueries): the request's includes and IncludeKeys'.
	Include []string

	table     string
	operation Operation
	// request is the composed get the plan compiled, which its includes
	// read with (IncludeQueries).
	request backend.ListRequest
}

func (p *GetPlan) read() plannedRead {
	if p == nil {
		unbuilt := plannedRead{kind: "get"}
		return unbuilt
	}
	list := p.request
	list.Include = p.Include
	read := plannedRead{kind: "get", built: true, table: p.table, request: list}
	return read
}

// BuildGet compiles a get of keys under scope s into the statements Get
// and GetMany run, composed as they compose it, with opts: Rows, then
// IncludeQueries for Include once Rows' keys are known. ForUpdate locks
// the rows Rows returns until the transaction the caller runs it in ends.
// Get reads every column whatever req's field mask names, as BuildList's
// page does; a request that expands relations is refused, as BuildList
// refuses one, since Get reads an expansion's rows itself. More distinct
// keys than the resource's maximum page size is ErrTooManyRows, a key its
// columns cannot hold ErrKeyInvalid, a request another resource parsed
// ErrForeign. The SQL is the provider's dialect's, typed as BuildList's
// is by the catalog the provider's checks have read.
func (a *resourceAPI) BuildGet(req *GetRequest, keys []Key, s Scope, opts ...GetOption) (*GetPlan, error) {
	r := a.core
	var expanded []string
	if req != nil {
		expanded = req.Expand()
	}
	if len(expanded) > 0 {
		err := fmt.Errorf("quarry: %s: BuildGet: the get request expands %s, whose rows Get and GetMany read", r.table, strings.Join(expanded, ", "))
		return nil, err
	}
	get, target, err := r.composeGet(req, keys, s)
	if err != nil {
		return nil, err
	}
	if len(target.keys) == 0 {
		empty := &GetPlan{table: r.table, operation: OperationGet}
		return empty, nil
	}
	err = r.applyGetConfig(&get.composed, getConfigOf(opts))
	if err != nil {
		return nil, err
	}
	plan, err := r.getPlan(get.composed, target.keys)
	return plan, err
}

// getPlan compiles list, a composed get or existence check of keys, into
// its plan.
func (r *resourceCore) getPlan(list backend.ListRequest, keys []Key) (*GetPlan, error) {
	compiled, err := sqlplan.CompileList(r.dialect, list)
	if err != nil {
		return nil, err
	}
	rows := Statement(compiled.Page)
	plan := &GetPlan{
		Rows:      &rows,
		Keys:      keys,
		Include:   list.Include,
		table:     r.table,
		operation: list.Operation(),
		request:   list,
	}
	return plan, nil
}

// getRead is a get's page, read for its target.
type getRead struct {
	target keyTarget
	page   rowsPage
	// rowIDs are the identities (keyColumns.identity) of the page's items'
	// keys, in the page's order.
	rowIDs []string
	// mask is the field mask a partial get read the page under; nil for
	// every field.
	mask *fieldMask
}

// positions are the page's items by their keys' identities.
func (g getRead) positions() map[string]int {
	at := make(map[string]int, len(g.rowIDs))
	for i, id := range g.rowIDs {
		at[id] = i
	}
	return at
}

// split is the page's rows of keys, the get's, in the order their keys
// were first named, each once, and the keys, as given and each once, it
// read no row of (GetMany).
func (g getRead) split(keys []Key) (found rowSlice, missing []Key) {
	at := g.positions()
	for i, id := range g.target.ids {
		pos, ok := at[id]
		if ok {
			found.push(g.page.rows.at(pos))
			continue
		}
		missing = append(missing, keys[g.target.named[i]])
	}
	return found, missing
}

// get reads the page of the rows of keys under s (composeGet), under the
// request's field mask when partial, with each item's key identity.
func (r *resourceCore) get(ctx context.Context, req *GetRequest, keys []Key, s Scope, opts []GetOption, partial bool) (getRead, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return getRead{}, err
	}
	list, target, err := r.composeGet(req, keys, s)
	if err != nil {
		return getRead{}, err
	}
	if len(target.keys) == 0 {
		empty := getRead{target: target, page: rowsPage{Page: &filter.Page[int]{}}}
		return empty, nil
	}
	reads, err := r.getOptions(&list.composed, opts)
	if err != nil {
		return getRead{}, err
	}
	var mask *fieldMask
	if partial && req != nil && len(req.list.fields) > 0 {
		mask = newFieldMask(req.list.fields, req.list.members)
		list.composed.Columns = r.maskColumns(req.list.fields, list.composed.List.Plan())
	}
	page, err := r.list(ctx, reads, list.composed, list.expand)
	if err != nil {
		return getRead{}, err
	}
	read := getRead{target: target, page: page, rowIDs: make([]string, page.rows.len()), mask: mask}
	for i := range page.rows.len() {
		var id string
		id, err = r.rowKey(page.rows.at(i))
		if err != nil {
			return getRead{}, err
		}
		read.rowIDs[i] = id
	}
	err = read.unrepeated(r.table)
	if err != nil {
		return getRead{}, err
	}
	return read, nil
}

// unrepeated refuses a page two of whose rows have one key, or with more
// rows than the get has keys: ErrKeyRepeated, naming the key, or how many
// keys the get has when the second row is past the page, which a resource
// not declared UnverifiedKey alone meets (composeGet).
func (g getRead) unrepeated(table string) error {
	seen := make(map[string]bool, len(g.rowIDs))
	for _, id := range g.rowIDs {
		if seen[id] {
			key := g.target.keys[slices.Index(g.target.ids, id)]
			err := fmt.Errorf("quarry: %s: key %s: %w", table, core.KeyText(key), ErrKeyRepeated)
			return err
		}
		seen[id] = true
	}
	if !g.page.PageInfo.HasNextPage {
		return nil
	}
	if len(g.target.keys) == 1 {
		err := fmt.Errorf("quarry: %s: key %s: %w", table, core.KeyText(g.target.keys[0]), ErrKeyRepeated)
		return err
	}
	err := fmt.Errorf("quarry: %s: one of %d keys: %w", table, len(g.target.keys), ErrKeyRepeated)
	return err
}

// oneRow is the row a get of one key read, items being the page's items
// as the get returns them: ErrNotFound when the page holds none.
func oneRow[I any](table string, read getRead, items []I) (Row[I], error) {
	if len(items) == 0 {
		err := fmt.Errorf("quarry: %s: key %s: %w", table, core.KeyText(read.target.keys[0]), ErrNotFound)
		return Row[I]{}, err
	}
	relations, truncated := read.firstRelated()
	row := Row[I]{Item: items[0], Relations: relations, Truncated: truncated, Expanded: read.page.Expanded}
	return row, nil
}

// firstRelated are the related keys of the page's first row, by relation,
// and the relations whose keys were cut for it at their cap, in name
// order (Row).
func (g getRead) firstRelated() (relations map[string][]string, truncated []string) {
	owner := g.rowIDs[0]
	for field, owners := range g.page.Relations {
		keys, named := owners[owner]
		if !named {
			continue
		}
		if relations == nil {
			relations = make(map[string][]string, len(g.page.Relations))
		}
		relations[field] = keys
	}
	for _, field := range slices.Sorted(maps.Keys(g.page.Truncated)) {
		if slices.Contains(g.page.Truncated[field], owner) {
			truncated = append(truncated, field)
		}
	}
	return relations, truncated
}

// keyTarget is a get's keys, or a delete's, as the database holds them,
// each once.
type keyTarget struct {
	// keys are the distinct keys, normalized (keyColumns.requested) and as
	// the database holds them (keyColumns.stored), in the order first
	// named; ids are their identities.
	keys []Key
	ids  []string
	// named is, for each of keys, the index of the caller's key that
	// first named it.
	named []int
}

// keyTarget is keys, a get's or a delete's, as the database holds them,
// each once: a key the key columns cannot hold is ErrKeyInvalid, refused
// as an update's target key is (targetKeys) and named as what, and two
// keys the database holds equal, a timestamp's at its precision, are one
// row's.
func (r *resourceCore) keyTarget(keys []Key, what string) (keyTarget, error) {
	kc := r.keyColumns()
	target := keyTarget{keys: make([]Key, 0, len(keys)), ids: make([]string, 0, len(keys)), named: make([]int, 0, len(keys))}
	seen := make(map[string]bool, len(keys))
	for i, key := range keys {
		normalized, err := kc.requested(key)
		if err == nil {
			normalized, err = kc.stored(r.dialect, normalized)
		}
		var id string
		if err == nil {
			id, err = kc.identity(normalized)
		}
		if err != nil {
			if len(keys) == 1 {
				err = fmt.Errorf("quarry: %s: %s: %w", r.table, what, err)
				return keyTarget{}, err
			}
			err = fmt.Errorf("quarry: %s: %s %d: %w", r.table, what, i, err)
			return keyTarget{}, err
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		target.keys = append(target.keys, normalized)
		target.ids = append(target.ids, id)
		target.named = append(target.named, i)
	}
	return target, nil
}

// composedGet is the list a get composed (composeGet) and the expansions
// its page reads.
type composedGet struct {
	composed backend.ListRequest
	expand   []listExpansion
}

// composeGet composes req's read of the rows of keys under scope s: the
// list of req's includes, mask and expansions, its page the keys' number
// of rows, its filter the keys under the floor a list in the same scope
// reads (composeListOf). More distinct keys than the resource's maximum
// page size, or than its expansions hold a row each for, is
// ErrTooManyRows.
func (r *resourceCore) composeGet(req *GetRequest, keys []Key, s Scope) (composedGet, keyTarget, error) {
	if req != nil && req.list.schema != r.filterSchema {
		err := fmt.Errorf("quarry: %s: get request: %w", r.table, ErrForeign)
		return composedGet{}, keyTarget{}, err
	}
	target, err := r.keyTarget(keys, "get key")
	if err != nil {
		return composedGet{}, keyTarget{}, err
	}
	if len(target.keys) == 0 {
		return composedGet{}, target, nil
	}
	rows := len(target.keys)
	if rows > r.maxPageSize {
		err = fmt.Errorf("quarry: %s: get of %d keys: at most %d, the resource's maximum page size: %w", r.table, rows, r.maxPageSize, ErrTooManyRows)
		return composedGet{}, keyTarget{}, err
	}
	list := ListRequest{now: r.cfg.Now(), schema: r.filterSchema}
	if req != nil {
		list = *req.list
	}
	list.pageSize = rows
	if r.keyUnverified {
		// With room for one row more than keys, the page holds both rows
		// of a key two have (unrepeated).
		list.pageSize++
	}
	list.expand, err = r.expansionsOver(list.expand, rows)
	if err != nil {
		return composedGet{}, keyTarget{}, err
	}
	key := &filter.PolicyConstraint{Fields: r.pk, Operator: filter.OpEq, Value: target.keys[0]}
	if rows > 1 {
		key = &filter.PolicyConstraint{Fields: r.pk, Operator: filter.OpIn, Value: target.keys}
	}
	composed, err := r.composeListOf(&list, s, key)
	if err != nil {
		return composedGet{}, keyTarget{}, err
	}
	composed.Op = OperationGet
	get := composedGet{composed: composed, expand: list.expand}
	return get, target, nil
}

// expansionsOver are expand, a request's expansions, for a page of rows
// rows: each owner's share of the related rows a read expands
// (expandShare), at most its relation's ExpandLimit. ErrTooManyRows when
// the share holds no row an owner.
func (r *resourceCore) expansionsOver(expand []listExpansion, rows int) ([]listExpansion, error) {
	if len(expand) == 0 {
		return nil, nil
	}
	perOwner := r.expandShare(len(expand), rows)
	if perOwner == 0 {
		share := r.maxExpand / len(expand)
		err := fmt.Errorf("quarry: %s: get of %d keys expanding %d relations: at most %d keys, its share of the %d related rows a read expands: %w",
			r.table, rows, len(expand), share, r.maxExpand, ErrTooManyRows)
		return nil, err
	}
	out := slices.Clone(expand)
	for i := range out {
		out[i].perOwner = min(out[i].exp.limit, perOwner)
	}
	return out, nil
}
