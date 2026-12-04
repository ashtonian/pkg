package quarrymem

import (
	"container/heap"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// List reads the page, the count and the facets in one pass over the
// table's rows, from one snapshot, the page's rows holding the columns the
// list reads (backend.ListRequest.Columns), then, once the page's keys are known
// (backend.ListSink.Keys), the includes and the expansions from the same
// snapshot. A failure names the part that failed, as the SQL providers name
// their statements: page, facets, include <field> or expand <field>; each
// part is a stage of the list.
func (e executor) List(ctx context.Context, req backend.ListRequest, sink backend.ListSink) error {
	defer e.hold()()
	q := queryOf(req.List)
	q.byKey = req.Keys
	l, err := e.lister(req.Resource.Table, q, !req.NoRows)
	if err != nil {
		return err
	}
	op := e.request(l.table, req.Operation())
	if req.NoRows {
		err = l.listNoRows(ctx, op, req, sink)
		return err
	}
	var res passResult
	err = runStage(ctx, op, core.StagePage, "", func(ctx context.Context, span backend.StageSpan) error {
		var err error
		res, err = l.pass(ctx)
		if err != nil {
			return err
		}
		columns := req.Columns
		if columns == nil {
			columns = req.Resource.Columns
		}
		page, err := newRows(l.def, columns, res.page)
		if err != nil {
			return err
		}
		err = sink.Page(span.Rows(page))
		return err
	})
	if err != nil {
		return err
	}
	if req.List.Count() {
		sink.Count(res.count)
	}
	if len(l.facets) > 0 {
		err = runStage(ctx, op, core.StageFacets, "", func(ctx context.Context, _ backend.StageSpan) error {
			results, err := l.facetResults(ctx, res)
			if err != nil {
				return err
			}
			sink.Facets(results)
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(req.Include) == 0 && len(req.Expand) == 0 {
		return nil
	}
	owners, err := sink.Keys()
	if err != nil || len(owners) == 0 {
		return err
	}
	groups, err := l.ownerGroups(owners, res.page)
	if err != nil {
		return err
	}
	err = l.includes(ctx, op, req, groups, sink)
	if err != nil {
		return err
	}
	err = l.expansions(ctx, op, req.Expand, groups, sink)
	return err
}

// listNoRows reads a list for no rows (backend.ListRequest.NoRows): its
// count, the count stage, and its facets, the facets stage, from one pass
// over the table's rows, which the count stage makes when the list counts
// and the facets stage otherwise.
func (l *lister) listNoRows(ctx context.Context, op backend.Request, req backend.ListRequest, sink backend.ListSink) error {
	var res passResult
	passed := false
	if req.List.Count() {
		err := runStage(ctx, op, core.StageCount, "", func(ctx context.Context, _ backend.StageSpan) error {
			var err error
			res, err = l.pass(ctx)
			return err
		})
		if err != nil {
			return err
		}
		passed = true
		sink.Count(res.count)
	}
	if len(l.facets) == 0 {
		return nil
	}
	err := runStage(ctx, op, core.StageFacets, "", func(ctx context.Context, _ backend.StageSpan) error {
		if !passed {
			var err error
			res, err = l.pass(ctx)
			if err != nil {
				return err
			}
		}
		results, err := l.facetResults(ctx, res)
		if err != nil {
			return err
		}
		sink.Facets(results)
		return nil
	})
	return err
}

// Facets counts the population by the request's facets in one pass, as
// List does, the facets stage; a request naming no facets reads nothing.
func (e executor) Facets(ctx context.Context, req backend.ListRequest) ([]filter.FacetResult, error) {
	defer e.hold()()
	facets := req.List.Facets()
	if len(facets) == 0 {
		return nil, nil
	}
	l, err := e.lister(req.Resource.Table, queryOf(req.List), false)
	if err != nil {
		return nil, err
	}
	var results []filter.FacetResult
	err = runStage(ctx, e.request(l.table, core.OperationFacets), core.StageFacets, "", func(ctx context.Context, _ backend.StageSpan) error {
		res, err := l.pass(ctx)
		if err != nil {
			return err
		}
		results, err = l.facetResults(ctx, res)
		return err
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// query is what a list reads, as its resource composed it
// (filter.ComposedList): the filter, policy included, over the table's
// schema, the search, the keyset and the cursor, the page's limit, the
// facets and the scope its relations resolve under.
type query struct {
	schema *filter.ResourceSchema
	filter *filter.FilterAST
	// search is the pattern a field matches under the list's search
	// (filter.SubstringPattern), "" for none, and searchFields the fields
	// it matches.
	search       string
	searchFields []filter.SearchField
	keys         []filter.CursorKey
	cursor       *filter.PageToken
	limit        int
	count        bool
	// countUpTo is the most rows the count reads
	// (filter.ComposedList.CountUpTo); 0 counts every row.
	countUpTo int64
	facets    []filter.FacetRequest
	scope     filter.RelationScope
	// byKey are the keys a keyed read names (backend.ListRequest.Keys): the
	// pass reads each one's row by its key, not the table. Nil for a list.
	byKey []core.Key
}

// queryOf is list as the store reads it; each facet takes its schema's
// limit.
func queryOf(list *filter.ComposedList) query {
	names := list.Facets()
	facets := make([]filter.FacetRequest, len(names))
	for i, name := range names {
		facets[i] = filter.FacetRequest{Field: name}
	}
	q := query{schema: list.Schema(), filter: list.Filter(), keys: list.Keys(), cursor: list.Cursor(), limit: list.Limit(), count: list.Count(), countUpTo: list.CountUpTo(), facets: facets, scope: list.RelationScope()}
	searched := list.Search()
	search := list.SearchSchema()
	if searched != "" && search != nil && len(search.Fields) > 0 {
		q.search = filter.SubstringPattern(searched)
		q.searchFields = search.Fields
	}
	return q
}

// lister is one list request over one view of the tables.
type lister struct {
	table  string
	def    *tableDef
	reader *rowReader
	q      query
	lookup lookup
	// paged reports a list that reads a page, not facets alone.
	paged bool

	keys []filter.CursorKey
	// keyAt is each key's column position and orders its values' order;
	// reverse walks the keyset backward (a page's start cursor), and
	// cursor is the position the page starts past.
	keyAt   []int
	orders  []filter.KeyValueOrder
	reverse bool
	cursor  []filter.SortValue
	scratch []filter.SortValue

	facets  []*filter.FacetCount
	facetAt []int

	// searchAt is the column position of each field a search matches; nil
	// when the list searches nothing.
	searchAt []int

	// where is the filter with its relations and memberships resolved, for
	// a list whose relations are bound to one tenant. A governed list
	// (filter.RelationScope.RowTenant) resolves them per row tenant:
	// tenantAt is the tenant column's position, open the filter with every
	// relation and membership unknown, which decides most rows without
	// resolving them, and byTenant each tenant's resolved filter. Each is
	// compiled once, for every row the list reads.
	where    filter.CompiledFilter
	tenantAt int
	open     filter.CompiledFilter
	byTenant map[tenantGroup]filter.CompiledFilter
}

// tenantGroup names a governed list's row tenant: its canonical text, or
// NULL.
type tenantGroup struct {
	null bool
	text string
}

func (e executor) lister(table string, q query, paged bool) (*lister, error) {
	v, err := e.view()
	if err != nil {
		return nil, err
	}
	def, ok := e.db.catalog.table(table)
	if !ok {
		err = fmt.Errorf("quarrymem: table %q: no resource declares it", table)
		return nil, err
	}
	l := &lister{table: table, def: def, reader: newRowReader(def), q: q, lookup: lookup{catalog: e.db.catalog, view: v}, paged: paged, tenantAt: -1}
	if paged {
		l.keys = q.keys
		l.keyAt = make([]int, len(l.keys))
		l.orders = make([]filter.KeyValueOrder, len(l.keys))
		for i, k := range l.keys {
			at, ok := def.index[k.Column]
			if !ok {
				err = fmt.Errorf("quarrymem: sort key %q reads column %q, which table %q does not hold", k.Name, k.Column, table)
				return nil, err
			}
			l.keyAt[i] = at
			l.orders[i], err = filter.NewKeyValueOrder(k)
			if err != nil {
				err = fmt.Errorf("quarrymem: table %q: %w", table, err)
				return nil, err
			}
		}
		token := q.cursor
		if token != nil {
			l.reverse = token.Reverse
			l.cursor = make([]filter.SortValue, len(token.Fields))
			for i, f := range token.Fields {
				l.cursor[i], err = l.orders[i].ReadCursor(f.Value)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	for _, f := range q.searchFields {
		column := f.RowColumn()
		var at int
		at, ok = def.index[column]
		if f.Expr != "" || !ok {
			err = fmt.Errorf("quarrymem: search field %q reads no column of table %q; the memory provider evaluates no SQL expression", f.Name, table)
			return nil, err
		}
		l.searchAt = append(l.searchAt, at)
	}
	if len(q.facets) > 0 {
		l.facets, err = filter.NewFacetCounts(q.schema, q.facets)
		if err != nil {
			return nil, err
		}
		l.facetAt = make([]int, len(l.facets))
		for i, f := range l.facets {
			l.facetAt[i] = -1
			if f.Relation {
				continue
			}
			at, ok := def.index[f.Field.RowColumn()]
			if !ok {
				err = fmt.Errorf("quarrymem: facet %q reads column %q, which table %q does not hold", f.Field.ExternalName, f.Field.RowColumn(), table)
				return nil, err
			}
			l.facetAt[i] = at
		}
	}
	return l, nil
}

// passResult is what one pass over the table finds: the page's rows, up to
// the limit plus one in walk order, the population's size, and for
// relation facets its rows by tenant.
type passResult struct {
	page       []*record
	count      int64
	population map[tenantGroup][]*record
	// tenants are the row tenants population groups, by group.
	tenants map[tenantGroup]any
	// facetErr is the first value a facet could not count. The facets
	// fail at their own stage, which follows the page's (facetResults), as
	// the SQL providers' facets statement fails after their page.
	facetErr error
}

// pass reads the table's rows once: each the filter selects is counted and
// faceted, and, past the cursor, offered to a bounded selection of the
// first limit plus one rows in walk order, so the page's memory is bounded
// by the limit and no row is sorted that the page does not hold. Each
// row's sort keys are read to their canonical values once. A filter whose
// conjuncts name values of the key or of an index reads only the rows they
// name (tableDef.accessFor), in O(log n) a value. Otherwise, a page in the
// table's key order that facets nothing and counts no filter or search
// reads from the cursor on and stops once it holds its rows (keyOrdered).
func (l *lister) pass(ctx context.Context) (passResult, error) {
	err := ctx.Err()
	if err != nil {
		return passResult{}, err
	}
	err = l.resolve(ctx)
	if err != nil {
		return passResult{}, err
	}
	res := passResult{}
	relationFacets := slices.ContainsFunc(l.facets, func(f *filter.FacetCount) bool { return f.Relation })
	if relationFacets {
		res.population = map[tenantGroup][]*record{}
		res.tenants = map[tenantGroup]any{}
	}
	top := &topK{limit: l.q.limit + 1, less: l.walkLess}
	t := l.lookup.view.rows(l.table)
	if t == nil {
		return res, nil
	}
	keyed := l.q.byKey != nil
	path := scanAccess()
	if !keyed && l.q.filter != nil {
		path = l.def.accessFor(l.lookup.view, t.Len(), filterConjuncts(l.def, l.q.filter.Root))
	}
	// A path reaches its rows in no walk order, so only a scan stops at
	// the page's rows.
	ordered := !keyed && path.scan && l.keyOrdered()
	// A pass that only counts stops at its count's bound, and one of no
	// filter or search reads no row: its count is the table's size.
	countsOnly := !l.paged && len(l.facets) == 0
	bounded := countsOnly && l.q.countUpTo > 0
	sized := !keyed && countsOnly && l.q.filter == nil && l.searchAt == nil
	var passErr error
	n := 0
	visit := func(rec *record) bool {
		n++
		matched := n%checkEvery == 0 && ctx.Err() != nil
		if matched {
			passErr = ctx.Err()
			return false
		}
		passErr = l.offer(ctx, rec, &res, top)
		full := bounded && res.count >= l.q.countUpTo
		visit := passErr == nil && !full && (!ordered || len(top.rows) < top.limit)
		return visit
	}
	switch {
	case keyed:
		err = l.eachKeyed(t, visit)
		if err != nil {
			return passResult{}, err
		}
	case sized:
		res.count = int64(t.Len())
	case !path.scan:
		err = path.each(l.def, t, visit)
		if err != nil {
			return passResult{}, err
		}
	case ordered:
		l.walkKey(t, visit)
		res.count = int64(t.Len())
	default:
		t.Scan(visit)
	}
	if passErr != nil {
		return passResult{}, passErr
	}
	if l.q.countUpTo > 0 {
		res.count = min(res.count, l.q.countUpTo)
	}
	res.page = top.sorted()
	if top.err != nil {
		return passResult{}, top.err
	}
	return res, nil
}

// eachKeyed calls visit with the row of each key a keyed read names that t
// holds, found in O(log n), until visit returns false: a get reads its
// rows, not the table.
func (l *lister) eachKeyed(t *tree, visit func(*record) bool) error {
	for _, key := range l.q.byKey {
		probe, err := l.def.probe(key)
		if err != nil {
			err = fmt.Errorf("quarrymem: table %q: key %s: %w", l.table, core.KeyText(key), err)
			return err
		}
		rec, held := t.Get(probe)
		if !held {
			continue
		}
		more := visit(rec)
		if !more {
			return nil
		}
	}
	return nil
}

// keyOrdered reports a page whose rows the table's tree holds in walk
// order: sorted by the table's key, every column in one direction and in
// its column's own order, with no facet and no count of a filter or a
// search, which read every row; a count of neither is the table's size. Its first
// limit plus one rows past the cursor are the page.
func (l *lister) keyOrdered() bool {
	narrowed := l.q.filter != nil || l.searchAt != nil
	if !l.paged || (l.q.count && narrowed) || len(l.facets) > 0 || len(l.keys) != len(l.def.key) {
		return false
	}
	for i, k := range l.keys {
		typ := l.def.columns[l.def.key[i]].typ
		keyType := core.TypeInfo{Type: k.DataType, NumberKind: k.NumberKind, Enum: k.Enum}
		if l.keyAt[i] != l.def.key[i] || k.Path != nil || k.Direction != l.keys[0].Direction || typ == (core.TypeInfo{}) || !typesAgree(typ, keyType) {
			return false
		}
	}
	return true
}

// walkKey calls visit with t's rows in walk order, the key's or its
// reverse, until visit returns false: from the cursor, which the tree
// finds in O(log n), or from the first row. The cursor's values are read
// in the key columns' own types (keyOrdered), so its Scalars are the
// Scalars the tree keys its rows by.
func (l *lister) walkKey(t *tree, visit func(*record) bool) {
	descending := l.direction(l.keys[0]) == filter.SortDesc
	if l.cursor != nil {
		cursor := make([]core.Scalar, len(l.cursor))
		seeks := true
		for i, v := range l.cursor {
			cursor[i] = v.Scalar()
			seeks = seeks && !v.Null()
		}
		// A NULL, which no key column holds, seeks nothing: the walk then
		// reads from the first row, and past decides each.
		r := scalarRange(cursor)
		if seeks && descending {
			t.Descend(r.probe, visit)
			return
		}
		if seeks {
			t.Ascend(r.probe, visit)
			return
		}
	}
	if descending {
		t.Reverse(visit)
		return
	}
	t.Scan(visit)
}

// offer passes rec, one row, through the list: the filter, the count, the
// facets and the page.
func (l *lister) offer(ctx context.Context, rec *record, res *passResult, top *topK) error {
	if !l.searchMatches(rec) {
		return nil
	}
	selected, group, tenant, err := l.selects(ctx, rec)
	if err != nil || !selected {
		return err
	}
	res.count++
	for i, f := range l.facets {
		if f.Relation || res.facetErr != nil {
			continue
		}
		res.facetErr = f.Add(rec.read(l.facetAt[i]))
	}
	if res.population != nil {
		res.population[group] = append(res.population[group], rec)
		res.tenants[group] = tenant
	}
	if !l.paged {
		return nil
	}
	values, err := l.sortKeys(rec)
	if err != nil {
		return err
	}
	if l.cursor != nil {
		past, err := l.past(values)
		if err != nil {
			return err
		}
		if !past {
			return nil
		}
	}
	if top.wants(values) {
		top.offer(sortRow{rec: rec, values: slices.Clone(values)})
	}
	return nil
}

// searchMatches reports whether rec holds the search's query in one of
// its fields, as the SQL providers' substring search matches: the field
// matching the pattern as `$ilike` does (filter.MatchLike), NULL matching
// nothing. A list without a search matches every row.
func (l *lister) searchMatches(rec *record) bool {
	if l.searchAt == nil {
		return true
	}
	for _, at := range l.searchAt {
		text, ok := rec.read(at).(string)
		if ok && filter.MatchLike(text, l.q.search, true) {
			return true
		}
	}
	return false
}

// resolve resolves the filter's relations and memberships for a list bound
// to one tenant, or prepares a governed list's per-tenant resolution.
func (l *lister) resolve(ctx context.Context) error {
	ast := l.q.filter
	if ast == nil {
		return nil
	}
	err := checkEvaluable(l.table, ast.Root)
	if err != nil {
		err = refuse(err)
		return err
	}
	scope := l.q.scope
	if scope.RowTenant == "" {
		resolved, err := filter.ResolveMemberships(ctx, filter.NewParsedFilterFor(l.q.schema, ast), l.lookup, filter.ResolveRelationScope(scope))
		if err != nil {
			return err
		}
		l.where, err = compiled(l.def, resolved.AST())
		return err
	}
	at, ok := l.def.index[scope.RowTenant]
	if !ok {
		refuseErr := refuse(fmt.Errorf("quarrymem: row tenant column %q is no column of table %q", scope.RowTenant, l.table))
		return refuseErr
	}
	l.tenantAt = at
	l.open, err = compiledRoot(l.def, unresolved(ast.Root))
	if err != nil {
		return err
	}
	l.byTenant = map[tenantGroup]filter.CompiledFilter{}
	return nil
}

// selects reports whether the list's filter selects rec, and for a
// governed list the row's tenant group and tenant.
func (l *lister) selects(ctx context.Context, rec *record) (bool, tenantGroup, any, error) {
	if l.tenantAt < 0 {
		ok, err := l.reader.evaluate(l.where, rec)
		if err != nil {
			return false, tenantGroup{}, nil, err
		}
		return ok, tenantGroup{}, l.q.scope.Tenant, nil
	}
	group, tenant, err := l.rowTenant(rec)
	if err != nil {
		return false, tenantGroup{}, nil, err
	}
	truth, err := l.reader.truth(l.open, rec)
	if err != nil {
		return false, tenantGroup{}, nil, err
	}
	if truth != filter.Unknown {
		ok := truth == filter.True
		return ok, group, tenant, nil
	}
	where, err := l.tenantFilter(ctx, group, tenant)
	if err != nil {
		return false, tenantGroup{}, nil, err
	}
	ok, err := l.reader.evaluate(where, rec)
	if err != nil {
		return false, tenantGroup{}, nil, err
	}
	return ok, group, tenant, nil
}

// rowTenant is rec's tenant in a governed list, and its group: the value
// its relations are bound to, noTenant for NULL.
func (l *lister) rowTenant(rec *record) (tenantGroup, any, error) {
	v := rec.value(l.tenantAt)
	_, null, err := core.StoredValue(v)
	if err != nil {
		return tenantGroup{}, nil, err
	}
	if null {
		group := tenantGroup{null: true}
		return group, noTenant{}, nil
	}
	text, err := core.KeyTextOf([]core.TypeInfo{l.def.columns[l.tenantAt].typ}, core.Key{v})
	if err != nil {
		err = fmt.Errorf("tenant column %s: %w", l.def.columns[l.tenantAt].name, err)
		return tenantGroup{}, nil, err
	}
	group := tenantGroup{text: text}
	return group, v, nil
}

// tenantFilter is the governed list's filter with its relations bound to
// tenant, resolved once per tenant.
func (l *lister) tenantFilter(ctx context.Context, group tenantGroup, tenant any) (filter.CompiledFilter, error) {
	where, ok := l.byTenant[group]
	if ok {
		return where, nil
	}
	resolved, err := filter.ResolveMemberships(ctx, filter.NewParsedFilterFor(l.q.schema, l.q.filter), l.lookup, filter.ResolveRelationScope(tenantScope(l.q.scope, tenant)))
	if err != nil {
		return filter.CompiledFilter{}, err
	}
	where, err = compiled(l.def, resolved.AST())
	if err != nil {
		return filter.CompiledFilter{}, err
	}
	l.byTenant[group] = where
	return where, nil
}

// tenantScope is scope with its relations bound to tenant instead of the
// row's tenant column.
func tenantScope(scope filter.RelationScope, tenant any) filter.RelationScope {
	if scope.RowTenant == "" {
		return scope
	}
	scope.RowTenant, scope.Tenant = "", tenant
	return scope
}

// unresolved is n with every relation and membership predicate unknown,
// which filter.Evaluate reads without a lookup: Kleene logic keeps any
// True or False it decides once they resolve. IS NOT TRUE is no Kleene
// connective, True of an Unknown child that may resolve True, so one over
// such a predicate is unknown as a whole.
func unresolved(n *filter.FilterNode) *filter.FilterNode {
	if n == nil {
		return nil
	}
	if pending(n) || n.Op == filter.OpIsNotTrue && slices.ContainsFunc(n.Children, holdsPending) {
		unknown := &filter.FilterNode{Op: filter.OpUnknown}
		return unknown
	}
	if len(n.Children) == 0 {
		return n
	}
	out := *n
	out.Children = make([]*filter.FilterNode, len(n.Children))
	for i, c := range n.Children {
		out.Children[i] = unresolved(c)
	}
	filterNode := &out
	return filterNode
}

// pending reports a relation or membership predicate, which only a lookup
// resolves.
func pending(n *filter.FilterNode) bool {
	isPending := n.Op == filter.OpMember || n.Field != nil && n.Field.Relation != nil
	return isPending
}

// holdsPending reports whether n or a node below it is pending.
func holdsPending(n *filter.FilterNode) bool {
	if n == nil {
		return false
	}
	if pending(n) {
		return true
	}
	holds := slices.ContainsFunc(n.Children, holdsPending)
	return holds
}

// sortKeys are rec's sort keys read once (filter.KeyValueOrder), which
// every comparison of the walk reads. They are held in the lister's
// scratch until the next row's are read, so a row the page does not take
// allocates none.
func (l *lister) sortKeys(rec *record) ([]filter.SortValue, error) {
	if l.scratch == nil {
		l.scratch = make([]filter.SortValue, len(l.keys))
	}
	for i, k := range l.keys {
		raw := rec.value(l.keyAt[i])
		if k.Path != nil {
			raw = rec.read(l.keyAt[i])
		}
		v, err := l.orders[i].Read(raw)
		if err != nil {
			err = fmt.Errorf("sort key %s: %w", k.Name, err)
			return nil, err
		}
		l.scratch[i] = v
	}
	return l.scratch, nil
}

// direction is k's direction in the walk: flipped for a backward seek.
func (l *lister) direction(k filter.CursorKey) filter.SortDirection {
	if l.reverse {
		direction := filter.ReverseDirection(k.Direction)
		return direction
	}
	return k.Direction
}

// compare orders two values of key i in the walk: the key's order
// (filter.CompareKeyValues, NULL greatest) in its direction.
func (l *lister) compare(i int, a, b filter.SortValue) (int, error) {
	c, err := l.orders[i].Compare(a, b)
	if err != nil {
		return 0, err
	}
	direction := l.direction(l.keys[i])
	if direction == filter.SortDesc {
		c = -c
	}
	return c, nil
}

// walkLess orders two rows in the walk, key by key.
func (l *lister) walkLess(a, b []filter.SortValue) (bool, error) {
	for i := range l.keys {
		c, err := l.compare(i, a[i], b[i])
		if err != nil || c != 0 {
			walkLess := c < 0
			return walkLess, err
		}
	}
	return false, nil
}

// past reports whether a row whose sort keys are values lies strictly past
// the cursor in the walk, as the SQL seek decides it
// (filter.SeekPredicate): the OR over each depth i of every earlier key
// equal to the cursor's — NULL equal to NULL — and key i after it. After a
// value walking ascending is a greater value, or NULL for a nullable key;
// walking descending a lesser one, and after NULL every value.
func (l *lister) past(values []filter.SortValue) (bool, error) {
	for i, k := range l.keys {
		x, v := values[i], l.cursor[i]
		xnull, vnull := x.Null(), v.Null()
		var after bool
		switch {
		case l.direction(k) == filter.SortAsc && vnull:
		case l.direction(k) == filter.SortAsc && xnull:
			after = k.Nullable
		case l.direction(k) == filter.SortDesc && vnull:
			after = !xnull
		case xnull:
		default:
			c, err := l.compare(i, x, v)
			if err != nil {
				return false, err
			}
			after = c > 0
		}
		if after {
			return true, nil
		}
		equal := xnull && vnull
		if !xnull && !vnull {
			c, err := l.orders[i].Compare(x, v)
			if err != nil {
				return false, err
			}
			equal = c == 0
		}
		if !equal {
			return false, nil
		}
	}
	return false, nil
}

func isNull(v any) bool {
	_, null, err := core.StoredValue(v)
	ok := err == nil && null
	return ok
}

// ownerKey is rec's key, normalized, as relation facets and includes name
// their owners.
func (l *lister) ownerKey(rec *record) (core.Key, error) {
	key := make(core.Key, len(l.def.key))
	for i, at := range l.def.key {
		key[i] = rec.value(at)
	}
	ownerKey, err := core.NormalizeKey(l.def.keyTypes(), key)
	return ownerKey, err
}

// facetResults are the facets in request order: each terms and range facet
// as the pass counted it, each relation facet counted from its pairs, per
// tenant for a governed list. A facet without a bucket is left out, as a
// SQL facet statement returns no row for it.
func (l *lister) facetResults(ctx context.Context, res passResult) ([]filter.FacetResult, error) {
	if res.facetErr != nil {
		return nil, res.facetErr
	}
	results := make([]filter.FacetResult, 0, len(l.facets))
	for _, f := range l.facets {
		if f.Relation {
			for _, group := range slices.SortedFunc(maps.Keys(res.population), compareGroups) {
				owners, err := l.relationOwners(f.Field.Relation, res.population[group])
				if err != nil {
					return nil, err
				}
				counts, err := filter.ResolveRelationFacet(ctx, f.Field, owners, l.lookup, tenantScope(l.q.scope, res.tenants[group]))
				if err != nil {
					return nil, err
				}
				f.Merge(counts)
			}
		}
		result := f.Result()
		if len(result.Buckets) > 0 {
			results = append(results, result)
		}
	}
	return results, nil
}

// relationOwners are the keys rel's pairs name recs by: their owner
// columns' values, normalized as the source columns' types. A row with a
// NULL among them pairs with nothing, as SQL's join on it matches none.
func (l *lister) relationOwners(rel *core.RelationSchema, recs []*record) ([]core.Key, error) {
	columns := rel.OwnerColumns()
	at := make([]int, len(columns))
	for i, c := range columns {
		p, ok := l.def.index[c]
		if !ok {
			err := fmt.Errorf("quarrymem: relation owner column %q is no column of table %q", c, l.table)
			return nil, err
		}
		at[i] = p
	}
	owners := make([]core.Key, 0, len(recs))
	for _, rec := range recs {
		key := make(core.Key, len(at))
		null := false
		for i, p := range at {
			key[i] = rec.value(p)
			null = null || isNull(key[i])
		}
		if null {
			continue
		}
		normalized, err := core.NormalizeKey(rel.SourceTypes, key)
		if err != nil {
			return nil, err
		}
		owners = append(owners, normalized)
	}
	return owners, nil
}

func compareGroups(a, b tenantGroup) int {
	switch {
	case a.null != b.null:
		if a.null {
			return 1
		}
		return -1
	case a.text < b.text:
		return -1
	case a.text > b.text:
		return 1
	}
	return 0
}

// owners are a page's keys (backend.ListSink.Keys) grouped by the tenant
// their relations resolve under: one group under the list's tenant, or
// for a governed list a group per tenant the page's rows hold.
type owners struct {
	groups  []tenantGroup
	byGroup map[tenantGroup][]core.Key
	tenants map[tenantGroup]any
}

// ownerGroups groups keys, the keys of page's rows, by the tenant their
// relations resolve under (owners).
func (l *lister) ownerGroups(keys []core.Key, page []*record) (owners, error) {
	scope := l.q.scope
	if scope.RowTenant == "" {
		o := owners{groups: []tenantGroup{{}}, byGroup: map[tenantGroup][]core.Key{{}: keys}, tenants: map[tenantGroup]any{{}: scope.Tenant}}
		return o, nil
	}
	groups, byGroup, tenants, err := l.ownersByTenant(keys, page)
	if err != nil {
		return owners{}, err
	}
	o := owners{groups: groups, byGroup: byGroup, tenants: tenants}
	return o, nil
}

// related resolves fields's related keys for each group of o under its
// tenant, with opts, through resolve: ResolveInclude's keys merged, and
// the related keys kept, each once.
func (l *lister) related(ctx context.Context, field *filter.FieldSchema, o owners, resolve func(context.Context, *filter.FieldSchema, []core.Key, filter.IncludeLookup, ...filter.IncludeQueryOption) (filter.IncludeRows, []core.Key, error), opts ...filter.IncludeQueryOption) (filter.IncludeRows, []core.Key, error) {
	out := filter.IncludeRows{IDs: map[string][]string{}}
	var kept []core.Key
	for _, group := range o.groups {
		groupOpts := append([]filter.IncludeQueryOption{filter.WithIncludeRelationScope(tenantScope(l.q.scope, o.tenants[group]))}, opts...)
		rows, keys, err := resolve(ctx, field, o.byGroup[group], l.lookup, groupOpts...)
		if err != nil {
			return filter.IncludeRows{}, nil, err
		}
		maps.Copy(out.IDs, rows.IDs)
		out.Truncated = append(out.Truncated, rows.Truncated...)
		kept = append(kept, keys...)
	}
	slices.Sort(out.Truncated)
	return out, kept, nil
}

// includes reads each included relation's related keys for the page's
// owners from the list's snapshot, per tenant for a governed list, whose
// owners' tenants the page's rows hold.
func (l *lister) includes(ctx context.Context, op backend.Request, req backend.ListRequest, o owners, sink backend.ListSink) error {
	resolve := func(ctx context.Context, field *filter.FieldSchema, keys []core.Key, lookup filter.IncludeLookup, opts ...filter.IncludeQueryOption) (filter.IncludeRows, []core.Key, error) {
		rows, err := filter.ResolveInclude(ctx, field, keys, lookup, opts...)
		return rows, nil, err
	}
	for _, name := range req.Include {
		err := runStage(ctx, op, core.StageInclude, name, func(ctx context.Context, span backend.StageSpan) error {
			rows, _, err := l.related(ctx, l.q.schema.Fields[name], o, resolve, filter.WithMaxIncludePerRelation(req.IncludeLimit(name)))
			if err != nil {
				return err
			}
			if span.Observed() {
				span.SetRows(pairCount(rows))
			}
			sink.Include(name, rows)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// pairCount is how many related keys rows holds over every owner.
func pairCount(rows filter.IncludeRows) int64 {
	var n int64
	for _, ids := range rows.IDs {
		n += int64(len(ids))
	}
	return n
}

// expansions reads each expansion's related keys for the page's owners, as
// includes reads an include's at the expansion's per-owner cap, then the
// rows of its target those keys name, of the expansion's columns, all from
// the list's snapshot.
func (l *lister) expansions(ctx context.Context, op backend.Request, expand []backend.Expansion, o owners, sink backend.ListSink) error {
	for _, x := range expand {
		name := x.Relation.ExternalName
		err := runStage(ctx, op, core.StageExpand, name, func(ctx context.Context, span backend.StageSpan) error {
			rows, kept, err := l.related(ctx, x.Relation, o, filter.ResolveExpansion, filter.WithMaxIncludePerRelation(x.PerOwner))
			if err != nil {
				return err
			}
			sink.Include(name, rows)
			related, err := l.relatedRows(x, kept)
			if err != nil {
				return err
			}
			err = sink.Expanded(name, span.Rows(related))
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// relatedRows are the rows of x's target keyed by keys, each found in
// O(log n) and read once, of x's columns.
func (l *lister) relatedRows(x backend.Expansion, keys []core.Key) (*rows, error) {
	def, ok := l.lookup.catalog.table(x.Target.Table)
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: no resource declares it", x.Target.Table)
		return nil, err
	}
	t := l.lookup.view.rows(x.Target.Table)
	types := def.keyTypes()
	seen := make(map[string]bool, len(keys))
	records := make([]*record, 0, len(keys))
	for _, key := range keys {
		text, err := core.KeyTextOf(types, key)
		if err != nil {
			return nil, err
		}
		if seen[text] || t == nil {
			continue
		}
		seen[text] = true
		r, err := def.prefixRange(key)
		if err != nil {
			return nil, err
		}
		def.eachInRange(t, r, func(rec *record) bool {
			records = append(records, rec)
			return true
		})
	}
	columns := x.Columns
	if columns == nil {
		columns = x.Target.Columns
	}
	relatedRows, err := newRows(def, columns, records)
	return relatedRows, err
}

// ownersByTenant groups owners by the tenant of the page row each names.
func (l *lister) ownersByTenant(owners []core.Key, page []*record) ([]tenantGroup, map[tenantGroup][]core.Key, map[tenantGroup]any, error) {
	keyTypes := l.def.keyTypes()
	ofOwner := make(map[string]*record, len(page))
	for _, rec := range page {
		key, err := l.ownerKey(rec)
		if err != nil {
			err = quarry.StatementFailed(l.table, core.StagePage, "", err)
			return nil, nil, nil, err
		}
		text, err := core.KeyTextOf(keyTypes, key)
		if err != nil {
			err = quarry.StatementFailed(l.table, core.StagePage, "", err)
			return nil, nil, nil, err
		}
		ofOwner[text] = rec
	}
	byGroup := map[tenantGroup][]core.Key{}
	tenants := map[tenantGroup]any{}
	for _, owner := range owners {
		text, err := core.KeyTextOf(keyTypes, owner)
		if err != nil {
			err = quarry.StatementFailed(l.table, core.StagePage, "", err)
			return nil, nil, nil, err
		}
		rec, ok := ofOwner[text]
		if !ok {
			err = fmt.Errorf("quarrymem: table %q: owner %s is no row of the page", l.table, text)
			return nil, nil, nil, err
		}
		group, tenant, err := l.rowTenant(rec)
		if err != nil {
			err = quarry.StatementFailed(l.table, core.StagePage, "", err)
			return nil, nil, nil, err
		}
		byGroup[group] = append(byGroup[group], owner)
		tenants[group] = tenant
	}
	sortedFunc := slices.SortedFunc(maps.Keys(byGroup), compareGroups)
	return sortedFunc, byGroup, tenants, nil
}

// sortRow is a row offered to the page and its sort keys' values.
type sortRow struct {
	rec    *record
	values []filter.SortValue
}

// topK keeps the first limit rows offered in walk order: a max-heap of
// them, whose top is the last, which a row before it replaces. A row costs
// one comparison with the top, and one it keeps O(log limit) more, so n
// rows cost O(n log limit) comparisons at most; it holds limit rows.
type topK struct {
	limit int
	less  func(a, b []filter.SortValue) (bool, error)
	rows  []sortRow
	err   error
}

func (h *topK) Len() int {
	n := len(h.rows)
	return n
}

// Less orders the heap's rows last first, so its top is the row the page
// would drop first.
func (h *topK) Less(i, j int) bool {
	less := h.before(h.rows[j], h.rows[i])
	return less
}

func (h *topK) Swap(i, j int) { h.rows[i], h.rows[j] = h.rows[j], h.rows[i] }

func (h *topK) Push(x any) {
	row, _ := x.(sortRow)
	h.rows = append(h.rows, row)
}

func (h *topK) Pop() any {
	last := h.rows[len(h.rows)-1]
	h.rows = h.rows[:len(h.rows)-1]
	return last
}

// before reports whether a comes before b in the walk.
func (h *topK) before(a, b sortRow) bool {
	before := h.precedes(a.values, b.values)
	return before
}

// precedes reports whether sort keys a come before b in the walk, keeping
// the first comparison error.
func (h *topK) precedes(a, b []filter.SortValue) bool {
	less, err := h.less(a, b)
	if err != nil && h.err == nil {
		h.err = err
	}
	return less
}

// wants reports whether a row whose sort keys are values would be kept:
// the selection is not full, or the row comes before its last.
func (h *topK) wants(values []filter.SortValue) bool {
	wants := len(h.rows) < h.limit || h.precedes(values, h.rows[0].values)
	return wants
}

// offer keeps row, which the selection wants (wants), dropping its last
// when it is full.
func (h *topK) offer(row sortRow) {
	if len(h.rows) < h.limit {
		heap.Push(h, row)
		return
	}
	h.rows[0] = row
	heap.Fix(h, 0)
}

// sorted are the kept rows in walk order.
func (h *topK) sorted() []*record {
	slices.SortFunc(h.rows, func(a, b sortRow) int {
		switch {
		case h.before(a, b):
			return -1
		case h.before(b, a):
			return 1
		}
		return 0
	})
	out := make([]*record, len(h.rows))
	for i, row := range h.rows {
		out[i] = row.rec
	}
	return out
}
