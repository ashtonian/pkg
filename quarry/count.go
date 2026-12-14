package quarry

import (
	"context"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// A count is a list's total alone: the list of the request for no rows
// (ListRequest.NoRows), whose total its executor reads as a list's, so
// Count, a list's total and the list route's page_size=0 total cannot
// disagree. An existence check is a get of one key that reads the key's
// columns alone.

// RowCount is the size of a list's matched population (Count).
type RowCount struct {
	// N is the rows counted, at most the count's bound (TotalsUpTo, UpTo);
	// or, when Estimated, the planner's estimate of them.
	N int64
	// Estimated reports an N the database's planner estimated: a count of
	// a request for an estimated total (filter.TotalEstimated), on
	// PostgreSQL at or above the resource's EstimateThreshold (ExactBelow).
	Estimated bool
	// AtLeast reports an N the count's bound stopped at: the population
	// holds N rows or more (filter.PageInfo.TotalCountAtLeast).
	AtLeast bool
}

// countConfig is what a count's options set: a count reads as a list's
// total does, and may stop at a bound (UpTo).
type countConfig struct {
	listConfig
	// upTo is UpTo's bound; nil counts every row.
	upTo *int64
}

// countOption is an option of a count alone.
type countOption func(*countConfig)

func (o countOption) applyCount(c *countConfig) { o(c) }

// UpTo bounds a count at n: it reads at most n of the rows the request
// matches, so a population of n rows or more counts n. A capacity check
// (does the scope hold n rows yet) costs at most n rows however many the
// scope holds. A bounded count is exact whatever total the request asks
// for, as an estimate would cost more than the rows it reads; an n below 1
// is an error before anything is read. It replaces the resource's
// TotalsUpTo for this count: the server's bound, which no request sets.
func UpTo(n int64) CountOption {
	upTo := countOption(func(c *countConfig) { c.upTo = &n })
	return upTo
}

// Count is the number of rows a list of req under s matches: req's filter
// and search, s's tenant or governance, live rows unless s.IncludeDeleted,
// and s.Policy, as List's total counts them. It ignores req's cursor,
// sort, page size, facets, field mask, includes and expansions, and reads
// no row: it runs the statement the list's total is (ListPlan.Count). A
// request for an estimated total (ListRequest.Total) is estimated as
// List's is (RowCount.Estimated, ExactBelow), and any other is counted
// exactly, at most the resource's TotalsUpTo rows; UpTo bounds it in
// TotalsUpTo's place. A nil req counts every row the scope reaches.
// Outside a transaction it reads on the provider's reader when it was
// opened with one, unless the count asks for the writer (Primary).
func (a *resourceAPI) Count(ctx context.Context, req *ListRequest, s Scope, opts ...CountOption) (RowCount, error) {
	r := a.core
	err := r.ready(ctx, s)
	if err != nil {
		return RowCount{}, err
	}
	list, cfg, err := r.composeCount(req, s, opts)
	if err != nil {
		return RowCount{}, err
	}
	reads := r.listReads(&list, cfg.listConfig)
	sink := &countSink{list: list.List}
	err = reads.List(ctx, list, sink)
	if err != nil {
		return RowCount{}, err
	}
	return sink.counted, nil
}

// BuildCount compiles Count of req under s into the statements Count
// runs: a plan for no rows (ListPlan.NoRows) whose Count is the count,
// bounded by UpTo, or by the resource's TotalsUpTo for a parsed request,
// and whose Estimate reads the planner's estimate for a request for an
// estimated total, as BuildList's does. Its Describe names OperationCount.
func (a *resourceAPI) BuildCount(req *ListRequest, s Scope, opts ...CountOption) (*ListPlan, error) {
	r := a.core
	list, cfg, err := r.composeCount(req, s, opts)
	if err != nil {
		return nil, err
	}
	r.listReads(&list, cfg.listConfig)
	plan, err := r.listPlan(list)
	return plan, err
}

// composeCount composes the count of req under s (Count): the list of
// req's filter, search and total for no rows, at the request's instant,
// counted exactly unless req asks for an estimate and UpTo does not bound
// it, and at most req's bound of rows (TotalsUpTo) or UpTo's.
func (r *resourceCore) composeCount(req *ListRequest, s Scope, opts []CountOption) (backend.ListRequest, countConfig, error) {
	var cfg countConfig
	for _, opt := range opts {
		opt.applyCount(&cfg)
	}
	if cfg.upTo != nil && *cfg.upTo < 1 {
		err := fmt.Errorf("quarry: %s: UpTo(%d): a count's bound is at least 1", r.table, *cfg.upTo)
		return backend.ListRequest{}, countConfig{}, err
	}
	if req == nil {
		req = &ListRequest{pageSize: r.pageSize, now: r.cfg.Now(), schema: r.filterSchema}
	}
	// The count is built from the parts of req that select rows, so no
	// part that shapes rows reaches it.
	counted := &ListRequest{
		filter: req.filter, search: req.search, includeDeleted: req.includeDeleted,
		pageSize: req.pageSize, noRows: true, total: req.total, countUpTo: req.countUpTo, now: req.now, schema: req.schema,
	}
	if counted.total != filter.TotalEstimated || cfg.upTo != nil {
		counted.total = filter.TotalExact
	}
	if cfg.upTo != nil {
		counted.countUpTo = *cfg.upTo
	}
	list, err := r.composeList(counted, s)
	if err != nil {
		return backend.ListRequest{}, countConfig{}, err
	}
	list.Op = OperationCount
	return list, cfg, nil
}

// Exists reports whether Get would find the row with key under s: false
// exactly where Get is ErrNotFound, whether no row has the key or the
// scope hides it, and ErrKeyInvalid and ErrTenantRequired as Get returns
// them. It reads no column but the key's and decodes no row: one
// statement selecting the key's columns. It takes no lock; a caller that must
// hold the row until its transaction commits reads it with Get and
// ForUpdate. Outside a transaction it reads on the provider's reader when
// it was opened with one, unless the check asks for the writer (Primary).
func (a *resourceAPI) Exists(ctx context.Context, key Key, s Scope, opts ...ExistsOption) (bool, error) {
	r := a.core
	err := r.ready(ctx, s)
	if err != nil {
		return false, err
	}
	var cfg listConfig
	for _, opt := range opts {
		opt.applyExists(&cfg)
	}
	list, _, err := r.composeExists(key, s)
	if err != nil {
		return false, err
	}
	reads := r.listReads(&list, cfg)
	sink := &existsSink{}
	err = reads.List(ctx, list, sink)
	if err != nil {
		return false, err
	}
	return sink.found, nil
}

// BuildExists compiles Exists of key under s into the statement it runs,
// composed as Exists composes it: a get plan whose Rows selects the key's
// columns alone, at most one row, which the check counts and never decodes,
// and which includes nothing, described under OperationExists. It takes no
// lock. Its errors are BuildGet's for one key.
func (a *resourceAPI) BuildExists(key Key, s Scope, opts ...ExistsOption) (*GetPlan, error) {
	r := a.core
	var cfg listConfig
	for _, opt := range opts {
		opt.applyExists(&cfg)
	}
	list, target, err := r.composeExists(key, s)
	if err != nil {
		return nil, err
	}
	r.listReads(&list, cfg)
	plan, err := r.getPlan(list, target.keys)
	return plan, err
}

// composeExists composes the existence check of key under s (Exists): the
// get of key (composeGet), reading the columns its keyset needs alone, the
// key's, and the get's target.
func (r *resourceCore) composeExists(key Key, s Scope) (backend.ListRequest, keyTarget, error) {
	get, target, err := r.composeGet(nil, []Key{key}, s)
	if err != nil {
		return backend.ListRequest{}, keyTarget{}, err
	}
	list := get.composed
	list.Op = OperationExists
	list.Columns = r.maskColumns(nil, list.List.Plan())
	return list, target, nil
}

// errCountReadsNoRows is a count's sink handed rows, which a list for no
// rows never reads.
var errCountReadsNoRows = errors.New("a count reads no rows")

// countSink keeps a count's total (backend.ListSink): a list for no rows
// that facets, includes and expands nothing.
type countSink struct {
	// list is the count's composed list, whose bound a count may stop at.
	list    *filter.ComposedList
	counted RowCount
}

func (s *countSink) Page(backend.Rows) error { return errCountReadsNoRows }

func (s *countSink) Count(n int64) {
	atLeast := s.list.CountAtLeast(n)
	s.counted = RowCount{N: n, AtLeast: atLeast}
}

func (s *countSink) Estimate(n int64)                    { s.counted = RowCount{N: n, Estimated: true} }
func (s *countSink) Facets([]filter.FacetResult)         {}
func (s *countSink) Keys() ([]core.Key, error)           { return nil, nil }
func (s *countSink) Include(string, filter.IncludeRows)  {}
func (s *countSink) Expanded(string, backend.Rows) error { return errCountReadsNoRows }
func (s *countSink) Reset()                              { s.counted = RowCount{} }

// existsSink keeps whether an existence check's page holds its row
// (backend.ListSink), whose columns it never scans.
type existsSink struct {
	found bool
}

func (s *existsSink) Page(rows backend.Rows) error {
	for rows.Next() {
		s.found = true
	}
	err := rows.Err()
	return err
}

func (s *existsSink) Count(int64)                        {}
func (s *existsSink) Estimate(int64)                     {}
func (s *existsSink) Facets([]filter.FacetResult)        {}
func (s *existsSink) Keys() ([]core.Key, error)          { return nil, nil }
func (s *existsSink) Include(string, filter.IncludeRows) {}
func (s *existsSink) Expanded(string, backend.Rows) error {
	err := fmt.Errorf("quarry: an existence check expands nothing")
	return err
}
func (s *existsSink) Reset() { s.found = false }
