package filter

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
)

// DefaultListLimit is the default page size when no limit is specified.
const DefaultListLimit = 50

// MaxListLimit is the maximum allowed page size.
const MaxListLimit = 1000

// ListQuery builds a complete SQL fragment for list endpoints.
type ListQuery struct {
	filterSchema *ResourceSchema
	sortSchema   *SortSchema
	searchSchema *SearchSchema
	dialect      Dialect
	filterConfig *core.ParserConfig
	// keys are the schema's PrimaryKey columns, in key order: every keyset
	// ends with each one its sort does not name.
	keys []CursorKey
}

// NewListQuery creates a ListQuery builder for filterSchema's rows. The
// schema declares its key (PrimaryKey), whose columns are unique together
// among the rows, which ends every keyset so pages neither skip nor repeat
// rows. Each key column must name a typed column through sortSchema, the
// schema's Fields or its SystemFields; a schema without a key, or with a
// key column that is repeated, computed, untyped, an interval
// (core.ErrIntervalKey), of a type dialect does not order as the other
// dialects do (CheckKeys, ErrUnsupportedDialect) or no field, is an error.
func NewListQuery(filterSchema *ResourceSchema, sortSchema *SortSchema, dialect Dialect) (*ListQuery, error) {
	if filterSchema == nil {
		err := errors.New("filter: a list query needs a filter schema")
		return nil, err
	}
	keys, err := listKeys(filterSchema, sortSchema)
	if err == nil && dialect != nil {
		err = checkKeyTypes(dialect, keys)
	}
	if err != nil {
		err = fmt.Errorf("filter: list of %s: %w", filterSchema.Name, err)
		return nil, err
	}
	query := &ListQuery{filterSchema: filterSchema, sortSchema: sortSchema, dialect: dialect, keys: keys}
	return query, nil
}

// CheckKeys refuses schema's key (PrimaryKey) when d does not order one of
// its columns' values as the other dialects do (Dialect.checkKeyType),
// naming the column and wrapping ErrUnsupportedDialect, as well as a key
// NewListQuery refuses for any dialect: a resource checks its key when it
// is built, so a provider's refusal comes before any request. NewListQuery
// refuses the same keys.
func CheckKeys(schema *ResourceSchema, d Dialect) error {
	keys, err := listKeys(schema, nil)
	if err != nil {
		return err
	}
	err = checkKeyTypes(d, keys)
	return err
}

// checkKeyTypes refuses the first of keys whose type d does not order as
// the other dialects do.
func checkKeyTypes(d Dialect, keys []CursorKey) error {
	for _, k := range keys {
		err := d.checkKeyType(k.DataType)
		if err != nil {
			err = fmt.Errorf("key column %q: %w", k.Name, err)
			return err
		}
	}
	return nil
}

// listKeys resolves the schema's key columns to the typed cursor keys that
// end every keyset, in key order.
func listKeys(fs *ResourceSchema, ss *SortSchema) ([]CursorKey, error) {
	if len(fs.PrimaryKey) == 0 {
		err := errors.New("the schema declares no key (ResourceSchema.PrimaryKey)")
		return nil, err
	}
	keys := make([]CursorKey, len(fs.PrimaryKey))
	for i, name := range fs.PrimaryKey {
		if slices.Contains(fs.PrimaryKey[:i], name) {
			err := fmt.Errorf("key column %q is listed twice", name)
			return nil, err
		}
		key, err := listKey(fs, ss, name)
		if err != nil {
			return nil, err
		}
		keys[i] = key
	}
	return keys, nil
}

// listKey resolves one key column to its typed cursor key: a sort field,
// else a request or system field of that name.
func listKey(fs *ResourceSchema, ss *SortSchema, name string) (CursorKey, error) {
	if name == "" {
		err := errors.New("the schema declares an empty key column (ResourceSchema.PrimaryKey)")
		return CursorKey{}, err
	}
	key := CursorKey{Name: name}
	var sf *SortFieldSchema
	if ss != nil {
		sf = ss.Fields[name]
	}
	ff := fs.Fields[name]
	if ff == nil {
		ff = fs.SystemFields[name]
	}
	switch {
	case sf != nil:
		key.Table, key.Column, key.Expr, key.DataType = sf.Table, sf.RowColumn(), sf.Expr, sf.DataType
		key.NumberKind, key.Enum, key.Nullable = sf.NumberKind, sf.Enum, sf.Nullable
	case ff != nil:
		key.Table, key.Column, key.Expr, key.DataType = ff.Table, ff.RowColumn(), ff.Expr, ff.DataType
		key.NumberKind, key.Enum = ff.NumberKind, ff.Enum
	default:
		err := fmt.Errorf("key %q is no sort, filter or system field", name)
		return CursorKey{}, err
	}
	if key.DataType == "" {
		err := fmt.Errorf("key %q declares no type", name)
		return CursorKey{}, err
	}
	if key.DataType == core.FieldTypeInterval {
		err := fmt.Errorf("key %q is interval: %w", name, core.ErrIntervalKey)
		return CursorKey{}, err
	}
	if key.Column == "" || fs.computes(key.Column) {
		err := fmt.Errorf("key %q is computed; a keyset reads its key from a column", name)
		return CursorKey{}, err
	}
	return key, nil
}

// WithFilterConfig sets custom filter parsing config.
func (lq *ListQuery) WithFilterConfig(config *core.ParserConfig) *ListQuery {
	lq.filterConfig = config
	return lq
}

// WithSearchSchema sets the full-text search schema. When set, a [ListSearch]
// query composes a dialect-aware search predicate (postgres full-text via
// to_tsvector/plainto_tsquery; LIKE fallback elsewhere) ANDed with the filter.
// Search is WHERE-only — it never reorders results, so keyset (cursor)
// pagination stays stable on the configured sort.
func (lq *ListQuery) WithSearchSchema(schema *SearchSchema) *ListQuery {
	lq.searchSchema = schema
	return lq
}

// ListOption configures a single Build call.
type ListOption func(*listConfig)

type listConfig struct {
	filterJSON  string
	filterAST   *FilterAST
	sortParam   string
	sortResult  *SortResult
	cursor      string
	limit       int
	maxLimit    int
	policy      *PolicyConstraints
	now         time.Time
	total       Total
	countUpTo   int64
	facetFields []string
	searchQuery string
	startParam  int
	scope       relationScope
	related     relatedPolicies
}

// ListFilter sets the JSON filter string.
func ListFilter(filterJSON string) ListOption {
	listOption := func(c *listConfig) { c.filterJSON = filterJSON }
	return listOption
}

// ListFilterAST sets a pre-parsed FilterAST.
func ListFilterAST(ast *FilterAST) ListOption {
	filterAST := func(c *listConfig) { c.filterAST = ast }
	return filterAST
}

// ListSort sets the sort parameter string.
func ListSort(sortParam string) ListOption {
	sort := func(c *listConfig) { c.sortParam = sortParam }
	return sort
}

// ListSortResult sets a pre-parsed SortResult.
func ListSortResult(sr *SortResult) ListOption {
	sortResult := func(c *listConfig) { c.sortResult = sr }
	return sortResult
}

// ListCursor sets the opaque cursor string.
func ListCursor(cursor string) ListOption {
	listOption := func(c *listConfig) { c.cursor = cursor }
	return listOption
}

// ListLimit sets the page size.
func ListLimit(limit int) ListOption {
	listOption := func(c *listConfig) { c.limit = limit }
	return listOption
}

// ListMaxLimit overrides the maximum allowed limit.
func ListMaxLimit(limit int) ListOption {
	maxLimit := func(c *listConfig) { c.maxLimit = limit }
	return maxLimit
}

// ListPolicy sets policy constraints.
func ListPolicy(pc *PolicyConstraints) ListOption {
	policy := func(c *listConfig) { c.policy = pc }
	return policy
}

// ListNow resolves the relative-time tokens of the filter JSON, the policy
// and the related tables' policies against now: the instant the request
// was parsed at, so they agree with its filter. Without it, Build reads the
// parser clock once. A RelationScope.Now holds for the related policies.
func ListNow(now time.Time) ListOption {
	listOption := func(c *listConfig) { c.now = now }
	return listOption
}

// Total is how a list counts the population it matches: not at all
// (TotalNone), every row (TotalExact), or by the database planner's
// estimate where the dialect has one (TotalEstimated, Dialect.EstimateRows),
// which a provider replaces with the exact count below its threshold.
type Total string

// The totals a list asks for; the include_total parameter names the last
// two.
const (
	TotalNone      Total = ""
	TotalExact     Total = "exact"
	TotalEstimated Total = "estimated"
)

// Known reports whether t is one of the totals: none, exact or estimated.
func (t Total) Known() bool {
	known := t == TotalNone || t == TotalExact || t == TotalEstimated
	return known
}

// ListWithTotal asks for the population's total: CountSQL, and for
// TotalEstimated on a dialect that estimates, EstimateSQL beside it.
func ListWithTotal(t Total) ListOption {
	listOption := func(c *listConfig) { c.total = t }
	return listOption
}

// ListCountUpTo bounds the total's count at n: CountSQL reads at most n
// rows of the matched population, so a population of n rows or more counts
// n, and a count of a large population costs at most n rows. It needs a
// total (ListWithTotal). Under TotalEstimated it bounds the count alone:
// EstimateSQL plans the whole population, which reads no row, and CountSQL
// is the bounded count a caller runs in the estimate's place. An n below 1
// is an error.
func ListCountUpTo(n int64) ListOption {
	listOption := func(c *listConfig) { c.countUpTo = n }
	return listOption
}

// ListFacets requests facet aggregation queries.
func ListFacets(fields ...string) ListOption {
	facets := func(c *listConfig) { c.facetFields = fields }
	return facets
}

// ListSearch sets the per-request full-text search query. The schema comes
// from the ListQuery ([ListQuery.WithSearchSchema]); an empty query or an
// unset schema is a no-op.
func ListSearch(query string) ListOption {
	search := func(c *listConfig) { c.searchQuery = query }
	return search
}

// ListRelationScope scopes the relations the filter, count and facets
// reach (RelationScope).
func ListRelationScope(s RelationScope) ListOption {
	scope := func(c *listConfig) { c.scope, c.related = s.tenancy(), s.policies() }
	return scope
}

// ListStartParam sets the starting parameter index offset. Use this when the
// SQL query has preceding parameters (e.g., SET clause args in an UPDATE).
// The filter's first placeholder will be startParam+1. A negative offset is
// an error from Build.
func ListStartParam(n int) ListOption {
	startParam := func(c *listConfig) { c.startParam = n }
	return startParam
}

// ListResult contains the composed SQL fragments.
type ListResult struct {
	// Fragment is WHERE … ORDER BY … LIMIT n, appended to SELECT … FROM
	// <table>, the schema's Name. On a dialect whose indexes order a sort
	// key's classes apart from the walk, CockroachDB's NULLs and NaNs, it
	// also selects the rows whose key is among the first page of each
	// class's rows in index order, so the page reads a page per class
	// rather than every row the filter selects.
	Fragment string
	// Where and OrderBy are the page's predicate and order alone, on every
	// dialect.
	Where   string
	OrderBy string
	// Args bind Fragment and Where.
	Args       []any
	FetchLimit int
	Limit      int
	Sort       *SortResult
	// Cursor is the keyset plan for building the page from the fetched
	// rows: pass it with Limit to NewPage.
	Cursor    CursorPlan
	CountSQL  string
	CountArgs []any
	// EstimateSQL reads the planner's estimate of the population CountSQL
	// counts, the rows of the same WHERE bound to EstimateArgs, when the
	// list asks for TotalEstimated and the dialect estimates
	// (Dialect.EstimateRows); empty otherwise.
	EstimateSQL  string
	EstimateArgs []any
	// Facets is the single CTE + UNION ALL facet query (see BuildFacetQuery)
	// when ListFacets was requested; scan its rows with ScanFacetUnion.
	Facets *FacetQuery
}

// ComposedList is one list request over a ListQuery's rows, composed
// before any dialect is involved (Compose): the filter with the policy
// merged in, the effective keyset and the cursor's position on it, the
// clamped limit, the search query, and the count and facet requests, all at
// one instant. Compile renders it to SQL for a dialect; a backend that
// evaluates rows itself reads it through its accessors. It is read only:
// every list it describes is one Compose admitted.
type ComposedList struct {
	query *ListQuery
	// ast is the request's filter with the policy merged in; nil admits
	// every row.
	ast  *FilterAST
	sort *SortResult
	// keys are the effective keyset, its computed columns read through
	// their expressions.
	keys []CursorKey
	// token is the decoded cursor, validated against keys; nil for a first
	// page.
	token  *PageToken
	limit  int
	search string
	total  Total
	// countUpTo is the most rows the count reads (ListCountUpTo); 0 counts
	// every row.
	countUpTo  int64
	facets     []string
	scope      RelationScope
	tenancy    relationScope
	related    relatedPolicies
	now        time.Time
	startParam int
}

// Filter is the request's filter with the policy merged in, as the page,
// count and facets select by it; nil admits every row.
func (c *ComposedList) Filter() *FilterAST { return c.ast }

// Sort is the request's parsed sort; nil when the query has no sort schema.
func (c *ComposedList) Sort() *SortResult { return c.sort }

// Keys is the effective keyset: the sort's fields, then the key columns it
// does not name.
func (c *ComposedList) Keys() []CursorKey {
	keys := slices.Clone(c.keys)
	return keys
}

// Cursor is the decoded cursor, validated against Keys: the page starts
// past its position, walking the keyset backward when its Reverse is set.
// Nil for a first page.
func (c *ComposedList) Cursor() *PageToken { return c.token }

// Plan is the keyset plan that turns the fetched rows into a page
// (NewPage).
func (c *ComposedList) Plan() CursorPlan {
	plan := CursorPlan{Keys: slices.Clone(c.keys), HasCursor: c.token != nil}
	if c.token != nil {
		plan.Reverse = c.token.Reverse
	}
	return plan
}

// Limit is the page size, clamped to the query's maximum: a page fetches
// Limit+1 rows to tell whether another follows.
func (c *ComposedList) Limit() int { return c.limit }

// Search is the full-text search query, "" for none. It narrows the page,
// the count and the facets and never orders them.
func (c *ComposedList) Search() string { return c.search }

// SearchSchema is the query's search schema; nil when it has none.
func (c *ComposedList) SearchSchema() *SearchSchema { return c.query.searchSchema }

// Count reports whether the request counts the matched population: the
// rows its filter and search select, with no cursor.
func (c *ComposedList) Count() bool {
	counts := c.total != TotalNone
	return counts
}

// Total is how the request counts the matched population.
func (c *ComposedList) Total() Total { return c.total }

// CountUpTo is the most rows the count reads (ListCountUpTo): a
// population of more counts this many. 0 counts every row.
func (c *ComposedList) CountUpTo() int64 { return c.countUpTo }

// CountAtLeast reports whether a count of n that CountSQL read stopped at
// its bound (ListCountUpTo), so the population holds n rows or more
// (PageInfo.TotalCountAtLeast): a population of exactly the bound reads
// the same n as a larger one.
func (c *ComposedList) CountAtLeast(n int64) bool {
	atLeast := c.countUpTo > 0 && n >= c.countUpTo
	return atLeast
}

// Facets are the fields the request counts the matched population by.
func (c *ComposedList) Facets() []string {
	facets := slices.Clone(c.facets)
	return facets
}

// RelationScope is how the filter, count, facets and includes reach related
// rows, its Now the list's instant.
func (c *ComposedList) RelationScope() RelationScope { return c.scope }

// Now is the instant the filter's, the policy's and the related policies'
// relative-time tokens resolved against.
func (c *ComposedList) Now() time.Time { return c.now }

// Schema is the filter schema of the rows the list reads.
func (c *ComposedList) Schema() *ResourceSchema { return c.query.filterSchema }

// Build composes the request opts describe (Compose) and renders it for the
// query's dialect (Compile).
func (lq *ListQuery) Build(opts ...ListOption) (*ListResult, error) {
	c, err := lq.Compose(opts...)
	if err != nil {
		return nil, err
	}
	listResult, err := c.Compile(lq.dialect)
	return listResult, err
}

// Compose composes the request opts describe without a dialect: it clamps
// the limit, fixes the instant, parses the filter and merges the policy
// into it, parses the sort, derives the keyset, and decodes the cursor and
// validates it against the keyset. A request Compose refuses is refused
// whichever backend would run it.
func (lq *ListQuery) Compose(opts ...ListOption) (*ComposedList, error) {
	cfg := &listConfig{limit: DefaultListLimit, maxLimit: MaxListLimit}
	for _, opt := range opts {
		opt(cfg)
	}

	if cfg.limit <= 0 {
		cfg.limit = DefaultListLimit
	}
	if cfg.maxLimit <= 0 {
		cfg.maxLimit = MaxListLimit
	}
	if cfg.limit > cfg.maxLimit {
		cfg.limit = cfg.maxLimit
	}
	if !cfg.total.Known() {
		err := fmt.Errorf("composing a list: total %q is none of %q and %q", cfg.total, TotalExact, TotalEstimated)
		return nil, err
	}
	if cfg.countUpTo != 0 && (cfg.countUpTo < 1 || cfg.total == TotalNone) {
		err := fmt.Errorf("composing a list: a count up to %d: the bound must be at least 1, on a total", cfg.countUpTo)
		return nil, err
	}

	now := cfg.now
	if now.IsZero() {
		now = lq.filterConfig.Now()
	}
	related := cfg.related.at(now)
	ast := cfg.filterAST
	if ast == nil && cfg.filterJSON != "" {
		parsed, err := NewFilterParser(lq.filterSchema, lq.filterConfig).At(now).Parse(cfg.filterJSON)
		if err != nil {
			return nil, err
		}
		ast = parsed
	}
	if cfg.policy != nil && !cfg.policy.IsEmpty() {
		merged, err := applyPolicyConstraints(lq.filterSchema, ast, cfg.policy, now)
		if err != nil {
			return nil, err
		}
		ast = merged
	}
	// The offset, the relation scope and the search term are checked with
	// the filter, before the sort and the cursor are read, so a list that
	// misstates one fails on it first whichever backend runs it.
	err := checkStartParam(cfg.startParam)
	if err != nil {
		return nil, err
	}
	err = cfg.scope.check()
	if err != nil {
		return nil, err
	}
	if lq.searchSchema != nil && cfg.searchQuery != "" {
		err = CheckSearchQuery(lq.searchSchema, cfg.searchQuery, lq.filterConfig)
		if err != nil {
			return nil, err
		}
	}

	sortResult := cfg.sortResult
	if sortResult == nil && lq.sortSchema != nil {
		sortResult, err = ParseSort(lq.sortSchema, cfg.sortParam)
		if err != nil {
			return nil, err
		}
	}
	keys, err := lq.cursorKeys(sortResult)
	if err != nil {
		return nil, err
	}
	// The sort keys read computed columns as the filter does.
	exprs := columnExprs(lq.filterSchema.ComputedSQL())
	for i, k := range keys {
		keys[i] = exprs.key(k)
	}

	c := &ComposedList{
		query: lq, ast: ast, sort: sortResult, keys: keys, limit: cfg.limit,
		search: cfg.searchQuery, total: cfg.total, countUpTo: cfg.countUpTo, facets: slices.Clone(cfg.facetFields),
		tenancy: cfg.scope, related: related, now: now, startParam: cfg.startParam,
	}
	c.scope = RelationScope{Tenant: cfg.scope.tenant, RowTenant: cfg.scope.row.column, Unscoped: cfg.scope.unscoped, Related: related.byTable, Now: related.now}
	if cfg.cursor != "" {
		token, err := DecodeCursor(cfg.cursor)
		if err != nil {
			return nil, err
		}
		err = ValidateCursor(token, keys)
		if err != nil {
			return nil, err
		}
		c.token = token
	}
	return c, nil
}

// Compile renders c for dialect d: the page's fragment (WHERE … ORDER BY …
// LIMIT Limit+1) and its arguments, and the count and facet statements over
// the matched population. The schema's computed columns (Expr) are SQL of
// the provider the schema was built for, which d must be.
func (c *ComposedList) Compile(d Dialect) (*ListResult, error) {
	lq := c.query
	if d == nil {
		err := fmt.Errorf("filter: list of %s: no dialect to compile for", lq.filterSchema.Name)
		return nil, err
	}
	// The search fields read computed columns as the filter does; the
	// builder resolves its own.
	exprs := lq.filterSchema.ComputedSQL()
	search := columnExprs(exprs).search(lq.searchSchema)
	builder := &SQLBuilder{schema: lq.filterSchema, dialect: d, startParam: c.startParam, scope: c.tenancy.over(d, lq.filterSchema), related: c.related}
	filterSQL, err := builder.build(c.ast, exprs)
	if err != nil {
		return nil, err
	}

	keys := c.keys
	plan := c.Plan()
	args := make([]any, len(filterSQL.Args))
	copy(args, filterSQL.Args)
	paramIdx := c.startParam + filterSQL.ParamCount

	whereParts := []string{filterSQL.Where}
	// matched selects the matched population, the filter and the search: a
	// segment's rows (sortSplit.in) are among them.
	matched := []string{filterSQL.Where}

	var bounds *seekBounds
	if c.token != nil {
		var b seekBounds
		b, err = bindSeek(d, keys, c.token, func(v any) string {
			paramIdx++
			args = append(args, v)
			bind := d.Placeholder(paramIdx)
			return bind
		})
		if err != nil {
			return nil, err
		}
		bounds = &b
		whereParts = append(whereParts, seekFrom(d, keys, c.token.Reverse, b))
	}

	// Search — WHERE-only, ANDed after filter + cursor. Never reorders the
	// result, so keyset pagination stays stable on the configured sort.
	if search != nil && c.search != "" {
		sc, searchErr := buildSearchCondition(search, d, c.search, paramIdx)
		if searchErr != nil {
			return nil, searchErr
		}
		if sc != nil {
			whereParts = append(whereParts, sc.Where)
			matched = append(matched, sc.Where)
			args = append(args, sc.Args...)
			// paramIdx is not read past this point — search is the last
			// param consumer — so no increment is needed here.
		}
	}

	var where string
	if len(whereParts) == 1 {
		where = whereParts[0]
	} else {
		where = "(" + strings.Join(whereParts, " AND ") + ")"
	}

	// ORDER BY derives from the effective keyset so the tie-breaker
	// participates and matches the seek predicate exactly; a backward seek
	// walks it inverted.
	orderBy := OrderByKeys(d, keys, plan.Reverse)

	fetchLimit := c.limit + 1

	parts := []string{"WHERE " + where}
	// Where no index orders the keyset as the walk does, the page is read
	// from the segments one does, a page each, rather than by sorting
	// every row the filter selects. The fragment keeps Where whole, so its
	// every placeholder is read and a segment reads the same arguments.
	split := splitSort(d, lq.filterSchema.Name, keys, lq.keys)
	if split != nil {
		segments, err := split.in(matched, plan.Reverse, bounds, fetchLimit)
		if err != nil {
			return nil, err
		}
		parts[0] = "WHERE " + strings.Join(append(slices.Clone(whereParts), segments), " AND ")
	}
	if orderBy != "" {
		parts = append(parts, orderBy)
	}
	parts = append(parts, fmt.Sprintf("LIMIT %d", fetchLimit))

	result := &ListResult{
		Fragment:   strings.Join(parts, " "),
		Where:      where,
		OrderBy:    orderBy,
		Args:       args,
		FetchLimit: fetchLimit,
		Limit:      c.limit,
		Sort:       c.sort,
		Cursor:     plan,
	}

	// The matched population — filter plus search, no cursor — is what the
	// total and the facet counts describe. These are standalone queries
	// with their own arguments, independent of the main fragment's offset.
	population := filterSQL
	if c.startParam != 0 && (c.Count() || len(c.facets) > 0) {
		populationBuilder := *builder
		populationBuilder.startParam = 0
		population, err = populationBuilder.build(c.ast, exprs)
		if err != nil {
			return nil, err
		}
	}
	popWhere, popArgs, err := andSearch(search, d, population.Where, population.Args, 0, c.search)
	if err != nil {
		return nil, err
	}

	if c.Count() {
		// Relation predicates are correlated EXISTS, so no join multiplies
		// owner rows and a plain COUNT(*) is exact.
		population := d.QuoteIdent(lq.filterSchema.Name) + " WHERE " + popWhere
		result.CountSQL = "SELECT COUNT(*) FROM " + population
		if c.countUpTo > 0 {
			// The derived table stops reading at the bound, where a
			// COUNT(*) of the population would read every row it matches.
			result.CountSQL = fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 FROM %s LIMIT %d) AS bounded", population, c.countUpTo)
		}
		result.CountArgs = slices.Clone(popArgs)
		// The estimate reads the rows' plan, not the count's: a COUNT(*)
		// plan's top node is its aggregate, whose estimate is one row.
		estimate, estimates := d.EstimateRows("SELECT 1 FROM " + population)
		if c.total == TotalEstimated && estimates {
			result.EstimateSQL = estimate
			result.EstimateArgs = slices.Clone(popArgs)
		}
	}

	if len(c.facets) > 0 {
		reqs := make([]FacetRequest, len(c.facets))
		for i, f := range c.facets {
			reqs[i] = FacetRequest{Field: f}
		}
		fq, err := buildFacetQuery(lq.filterSchema, d, popWhere, popArgs, reqs, facetConfig{scope: c.tenancy, related: c.related})
		if err != nil {
			return nil, err
		}
		result.Facets = &fq
	}

	return result, nil
}

// cursorKeys derives the effective keyset: the parsed sort fields followed
// by the key columns it does not name.
func (lq *ListQuery) cursorKeys(sort *SortResult) ([]CursorKey, error) {
	keys := Keyset(sort, lq.keys...)
	for _, k := range keys {
		if k.Column == "" {
			err := core.NewError(ECodeSortFieldNotAllowed, fmt.Sprintf("sort field '%s' is computed and cannot be used with cursor pagination", k.Name),
				core.WithField(k.Name))
			return nil, err
		}
	}
	return keys, nil
}
