package sqlplan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// List is a composed list compiled for a dialect: the statements a list
// runs before its includes, which need the page's keys (Includes).
type List struct {
	// Page selects the resource's Columns for the page: up to the list's
	// limit plus one rows, in keyset order.
	Page Statement
	// Fragment is Page's `WHERE … ORDER BY … LIMIT n` alone, with
	// Page.Args.
	Fragment string
	// Count is the matched population's size (filter, policy and search,
	// no cursor) when the list counts.
	Count *Statement
	// Estimate is the planner's estimate of Count's population, when the
	// list asks for an estimated total and the dialect estimates
	// (filter.Dialect.EstimateRows); Count runs after it only for an
	// estimate below the list's EstimateThreshold.
	Estimate *Statement
	// Facets counts the same population by the list's facets.
	Facets *filter.FacetQuery
}

// CompileList compiles req's composed list for d (filter.ComposedList.Compile)
// over the resource's projection.
func CompileList(untyped filter.Dialect, req backend.ListRequest) (*List, error) {
	d, err := Typed(untyped, req.Catalog, req.Resource)
	if err != nil {
		return nil, err
	}
	sql, err := sqlOf(req.Resource)
	if err != nil {
		return nil, err
	}
	res, err := req.List.Compile(d)
	if err != nil {
		return nil, err
	}
	page := "SELECT " + projection(req, sql) + " FROM " + d.QuoteIdent(req.Resource.Table) + " " + res.Fragment
	if req.Lock {
		if req.List.Count() || res.Facets != nil {
			err = fmt.Errorf("quarry: %s: a locked read counts and facets nothing", req.Resource.Table)
			return nil, err
		}
		page += d.RowLock()
	}
	list := &List{
		Page:     Statement{SQL: page, Args: res.Args},
		Fragment: res.Fragment,
		Facets:   res.Facets,
	}
	if req.List.Count() {
		list.Count = &Statement{SQL: res.CountSQL, Args: res.CountArgs}
	}
	if res.EstimateSQL != "" {
		list.Estimate = &Statement{SQL: res.EstimateSQL, Args: res.EstimateArgs}
	}
	return list, nil
}

// projection is what the page selects (projectionOf).
func projection(req backend.ListRequest, sql *backend.SQLResource) string {
	s := projectionOf(req.Resource, sql, req.Columns)
	return s
}

// projectionOf is what a statement over res selects: every column, or the
// terms of columns, a subsequence of res.Columns.
func projectionOf(res *backend.Resource, sql *backend.SQLResource, columns []string) string {
	if columns == nil {
		return sql.Projection
	}
	read := readColumns(res, columns)
	terms := make([]string, len(read))
	for i, at := range read {
		terms[i] = sql.Terms[at]
	}
	joined := strings.Join(terms, ", ")
	return joined
}

// expandColumns are the columns an expansion reads of res's rows: every
// column, or columns, a subsequence of res.Columns, each under its name.
func expandColumns(res *backend.Resource, sql *backend.SQLResource, columns []string) []filter.ExpandColumn {
	read := readColumns(res, columns)
	out := make([]filter.ExpandColumn, len(read))
	for i, at := range read {
		out[i] = filter.ExpandColumn{Name: res.Columns[at], Term: sql.Terms[at]}
	}
	return out
}

// readColumns are the positions in res.Columns of columns, a subsequence
// of it; every position for nil.
func readColumns(res *backend.Resource, columns []string) []int {
	out := make([]int, 0, len(res.Columns))
	if columns == nil {
		for i := range res.Columns {
			out = append(out, i)
		}
		return out
	}
	next := 0
	for i, column := range res.Columns {
		if next < len(columns) && columns[next] == column {
			out = append(out, i)
			next++
		}
	}
	return out
}

// Includes are the statements reading, for each relation field req
// includes, its related keys for owners, the page's rows' keys normalized
// (backend.ListSink.Keys), scoped as the list was. A field with nothing to
// read compiles to no statement, and no owners need none.
func Includes(untyped filter.Dialect, req backend.ListRequest, owners []core.Key) ([]filter.IncludeQuery, error) {
	if len(req.Include) == 0 || len(owners) == 0 {
		return nil, nil
	}
	d, err := Typed(untyped, req.Catalog, req.Resource)
	if err != nil {
		return nil, err
	}
	schema := req.Resource.Schema
	opts := []filter.IncludeQueryOption{filter.WithIncludeRelationScope(req.List.RelationScope()), filter.WithIncludeOwner(schema)}
	out := make([]filter.IncludeQuery, 0, len(req.Include))
	for _, name := range req.Include {
		capped := append(slices.Clip(opts), filter.WithMaxIncludePerRelation(req.IncludeLimit(name)))
		var q filter.IncludeQuery
		q, err = filter.BuildIncludeQuery(schema.Fields[name], d, owners, capped...)
		if err != nil {
			return nil, err
		}
		if q.SQL != "" {
			out = append(out, q)
		}
	}
	return out, nil
}

// Expansion is the statement one expansion of a list reads: its pairs,
// ranked as an include of its relation ranks them at its per-owner cap,
// each with the related row it names.
type Expansion struct {
	Query filter.ExpandQuery
	Statement
}

// Expansions are the statements of each expansion of req
// (backend.ListRequest.Expand) for owners, the page's rows' keys
// normalized (backend.ListSink.Keys), scoped as the list was
// (filter.BuildExpandQuery), each reading its target's columns. No owners
// need none.
func Expansions(untyped filter.Dialect, req backend.ListRequest, owners []core.Key) ([]Expansion, error) {
	if len(req.Expand) == 0 || len(owners) == 0 {
		return nil, nil
	}
	d, err := Typed(untyped, req.Catalog, req.Resource)
	if err != nil {
		return nil, err
	}
	out := make([]Expansion, len(req.Expand))
	for i, e := range req.Expand {
		out[i], err = expansion(d, req, e, owners)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// expansion is the statement of req's expansion e for owners, compiled for
// d (Expansions).
func expansion(d filter.Dialect, req backend.ListRequest, e backend.Expansion, owners []core.Key) (Expansion, error) {
	sql, err := sqlOf(e.Target)
	if err != nil {
		return Expansion{}, err
	}
	q, err := filter.BuildExpandQuery(e.Relation, d, owners, expandColumns(e.Target, sql, e.Columns),
		filter.WithIncludeRelationScope(req.List.RelationScope()), filter.WithIncludeOwner(req.Resource.Schema),
		filter.WithMaxIncludePerRelation(e.PerOwner))
	if err != nil {
		return Expansion{}, err
	}
	compiled := Expansion{Query: q, Statement: Statement{SQL: q.SQL, Args: q.Args}}
	return compiled, nil
}
