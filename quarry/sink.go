package quarry

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// The sinks below are what a resource hands its provider's executor with
// each request: they scan the rows the executor reads (rowSlice) and build
// the result, returning what the executor needs next (the page's keys, the
// split of an update's targets).

// listSink builds a list's page (backend.ListSink).
type listSink struct {
	r    *resourceCore
	list backend.ListRequest

	items rowSlice
	// total is the population's size, once Count has kept it, and atLeast
	// a counted total its bound stopped at.
	total   *int64
	atLeast bool
	// estimated is a total the planner estimated (Estimate).
	estimated bool
	facets    []filter.FacetResult
	includes  []pageInclude
	// expand are the request's expansions, and expanded the rows each
	// relation's Expanded scanned, by relation.
	expand   []listExpansion
	expanded map[string]map[string]any
	// built is the page, once Keys or result has built it from items
	// (built.Page is then set).
	built rowsPage
}

// pageInclude is one include's related keys, attached to the page in the
// order the executor read them.
type pageInclude struct {
	field string
	rows  filter.IncludeRows
}

func (s *listSink) Page(rows backend.Rows) error {
	capacity := s.r.pageCapacity(s.list.List.Limit())
	items, err := s.r.scanRowsOver(rows, s.list.Columns, capacity)
	s.items = items
	return err
}

func (s *listSink) Count(n int64) {
	atLeast := s.list.List.CountAtLeast(n)
	s.total, s.estimated, s.atLeast = &n, false, atLeast
}

func (s *listSink) Estimate(n int64) { s.total, s.estimated, s.atLeast = &n, true, false }

func (s *listSink) Facets(results []filter.FacetResult) { s.facets = results }

func (s *listSink) Reset() { *s = listSink{r: s.r, list: s.list, expand: s.expand} }

func (s *listSink) Keys() ([]core.Key, error) {
	page, err := s.page()
	if err != nil {
		return nil, err
	}
	rows := page.rows.len()
	if (len(s.list.Include) == 0 && len(s.list.Expand) == 0) || rows == 0 {
		return nil, nil
	}
	keys, err := s.r.keys(page.rows)
	if err != nil {
		return nil, err
	}
	ownerKeys, err := s.r.ownerKeys(keys)
	return ownerKeys, err
}

func (s *listSink) Include(field string, rows filter.IncludeRows) {
	s.includes = append(s.includes, pageInclude{field: field, rows: rows})
}

func (s *listSink) Expanded(field string, rows backend.Rows) error {
	i := slices.IndexFunc(s.expand, func(e listExpansion) bool {
		ok := e.name == field
		return ok
	})
	if i < 0 {
		err := fmt.Errorf("quarry: %s: related rows of %q, which the list does not expand", s.r.table, field)
		return err
	}
	e := s.expand[i]
	scope := s.list.List.RelationScope()
	name := func(key core.Key) (string, error) {
		text, err := scope.KeyText(e.exp.relation.Relation, key)
		return text, err
	}
	read, err := e.exp.target.expandedRows(rows, e.columns, e.mask, name)
	if err != nil {
		return err
	}
	if s.expanded == nil {
		s.expanded = make(map[string]map[string]any, len(s.expand))
	}
	s.expanded[field] = read
	return nil
}

// page is the page built from the rows Page scanned, truncated to the
// list's limit and in presentation order (Page).
func (s *listSink) page() (rowsPage, error) {
	if s.built.Page != nil {
		return s.built, nil
	}
	page, err := s.r.page(s.items, s.list.List.Limit(), s.list.List.Plan())
	if err != nil {
		return rowsPage{}, err
	}
	s.built = page
	return page, nil
}

// result is the list's page with its total when the list counted, its
// facet counts, its includes and its expansions' keys and rows, held to
// each other (agree).
func (s *listSink) result() (rowsPage, error) {
	page, err := s.page()
	if err != nil {
		return rowsPage{}, err
	}
	if s.total != nil {
		page.PageInfo.TotalCount = s.total
		page.PageInfo.TotalCountEstimated = s.estimated
		page.PageInfo.TotalCountAtLeast = s.atLeast
	}
	page.Facets = filter.FacetMap(s.facets)
	for _, include := range s.includes {
		page.SetInclude(include.field, include.rows)
	}
	for _, e := range s.expand {
		rows := s.expanded[e.name]
		agree(page.Page, e.name, rows)
		page.SetExpanded(e.name, rows)
	}
	return page, nil
}

// querySink keeps a Query's rows (backend.QuerySink).
type querySink struct {
	r    *resourceCore
	rows rowSlice
}

func (s *querySink) Rows(rows backend.Rows) error {
	items, err := s.r.scanRows(rows)
	s.rows = items
	return err
}

// updateSink splits an update's target rows (backend.UpdateSink).
type updateSink struct {
	r *resourceCore
	// keys counts the target's keys, the most rows each of the update's
	// results holds; none for a filter's target.
	keys int
	// targets are the rows Targets read, every target as it stood, once
	// targetsRead.
	targets     rowSlice
	targetsRead bool
	// locked are the keys of the rows Lock locked, for an update without
	// Current: its Owner writes those rows and no other.
	locked    []core.Key
	changed   rowSlice
	unchanged rowSlice
	relations int64
	// judge refuses the targets before the update writes them (Judge); nil
	// judges nothing.
	judge func(targets rowSlice) error
}

func (s *updateSink) Targets(rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.keys)
	s.targets, s.targetsRead = items, true
	return err
}

func (s *updateSink) Locked(rows backend.Rows) error {
	locked, err := s.r.lockedKeys(rows)
	s.locked = locked
	return err
}

// LockedKeys are the keys of the targets Current read, when the update
// read them, or of the rows Lock locked.
func (s *updateSink) LockedKeys() ([]core.Key, error) {
	if !s.targetsRead {
		return s.locked, nil
	}
	keys, err := s.r.normalizedKeys(s.targets)
	return keys, err
}

func (s *updateSink) Changed(rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.keys)
	s.changed = items
	return err
}

func (s *updateSink) Unchanged(rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.keys)
	s.unchanged = items
	return err
}

// Split adds to the unchanged rows the targets whose keys no changed row
// holds (unchangedRows): the rows a SkipUnchanged update matched and left
// as they were.
func (s *updateSink) Split() error {
	if !s.targetsRead {
		return nil
	}
	left, err := s.r.unchangedRows(s.changed, s.targets)
	if err != nil {
		return err
	}
	s.unchanged.pushAll(left)
	s.targets, s.targetsRead = rowSlice{}, false
	return nil
}

func (s *updateSink) Keys() (changed, unchanged []core.Key, err error) {
	owners, err := s.r.normalizedKeys(concatRows(s.changed, s.unchanged))
	if err != nil || len(owners) == 0 {
		return nil, nil, err
	}
	changed = owners[:s.changed.len()]
	unchanged = owners[s.changed.len():]
	return changed, unchanged, nil
}

func (s *updateSink) RelationRows(n int64) { s.relations += n }

// Judge refuses the targets as they stand: the rows Targets read, or the
// rows an owner statement that writes no column read (Unchanged).
func (s *updateSink) Judge() error {
	if s.judge == nil {
		return nil
	}
	targets := s.unchanged
	if s.targetsRead {
		targets = s.targets
	}
	err := s.judge(targets)
	return err
}

// Moved moves the unchanged rows of owners to the changed: the update
// moved their memberships, which writes the row.
func (s *updateSink) Moved(owners []core.Key) error {
	if len(owners) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(owners))
	kc := s.r.keyColumns()
	for _, owner := range owners {
		id, err := kc.identity(owner)
		if err != nil {
			err = fmt.Errorf("quarry: %s: moved row key: %w", s.r.table, err)
			return err
		}
		ids[id] = true
	}
	err := s.unchanged.retain(func(row reflect.Value) (bool, error) {
		id, keyErr := s.r.rowKey(row)
		if keyErr != nil {
			return false, keyErr
		}
		if !ids[id] {
			return true, nil
		}
		s.changed.push(row)
		return false, nil
	})
	return err
}

// Touched replaces the changed rows of the keys of the rows it scans with
// them: the rows as the update's touch of them left them.
func (s *updateSink) Touched(rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.keys)
	if err != nil {
		return err
	}
	touched := make(map[string]int, items.len())
	for i := range items.len() {
		var id string
		id, err = s.r.rowKey(items.at(i))
		if err != nil {
			return err
		}
		touched[id] = i
	}
	for i := range s.changed.len() {
		row := s.changed.at(i)
		var id string
		id, err = s.r.rowKey(row)
		if err != nil {
			return err
		}
		at, ok := touched[id]
		if ok {
			row.Set(items.at(at))
		}
	}
	return nil
}

func (s *updateSink) Reset() { *s = updateSink{r: s.r, keys: s.keys, judge: s.judge} }

func (s *updateSink) result() rowsUpdate {
	res := rowsUpdate{changed: s.changed, unchanged: s.unchanged, relationRows: s.relations}
	return res
}

// rowsUpdate is an UpdateResult as the core builds it, its rows untyped
// (typedUpdate).
type rowsUpdate struct {
	changed      rowSlice
	unchanged    rowSlice
	relationRows int64
}

// typedUpdate is u as the UpdateResult of T its typed entry point
// returns.
func typedUpdate[T any](u rowsUpdate) UpdateResult[T] {
	res := UpdateResult[T]{Changed: typedRows[T](u.changed), Unchanged: typedRows[T](u.unchanged), RelationRows: u.relationRows}
	return res
}

// batchSink splits an update batch's rows, part by part
// (backend.BatchSink).
type batchSink struct {
	r     *resourceCore
	parts []batchPart
	res   rowsUpdate
	// judge refuses the rows of every part as they stand (Judge); nil for a
	// batch nothing judges.
	judge func(targets rowSlice) error
}

// batchPart is one part of a batch: its keys, its targets as they stood,
// and the rows it wrote.
type batchPart struct {
	keys    []Key
	targets rowSlice
	changed rowSlice
}

func (s *batchSink) Targets(keys []core.Key, rows backend.Rows) error {
	// A part reads at most its keys' rows, a chunk's (Limits.MaxParameters).
	items, err := s.r.scanRowsOver(rows, nil, len(keys))
	s.parts = append(s.parts, batchPart{keys: keys, targets: items})
	return err
}

// Check verifies each part's targets against its keys (checkTargets), so
// a batch with a missing target writes nothing.
func (s *batchSink) Check() error {
	kc := s.r.keyColumns()
	for _, part := range s.parts {
		keys, err := s.r.keys(part.targets)
		if err != nil {
			return err
		}
		err = kc.checkTargets(part.keys, keys)
		if err != nil {
			err = fmt.Errorf("quarry: %s: %w", s.r.table, err)
			return err
		}
	}
	return nil
}

// Judge refuses the targets of every part together, so no part is written
// when one of another is refused.
func (s *batchSink) Judge() error {
	if s.judge == nil {
		return nil
	}
	var targets rowSlice
	for _, part := range s.parts {
		targets.pushAll(part.targets)
		// The parts read the same columns of one table.
		targets.rules = part.targets.rules
	}
	err := s.judge(targets)
	return err
}

func (s *batchSink) Changed(part int, rows backend.Rows) error {
	if part < 0 || part >= len(s.parts) {
		err := fmt.Errorf("quarry: %s: update batch part %d of %d", s.r.table, part, len(s.parts))
		return err
	}
	// A part writes at most the targets it read.
	items, err := s.r.scanRowsOver(rows, nil, s.parts[part].targets.len())
	s.parts[part].changed = items
	return err
}

func (s *batchSink) Reset() { *s = batchSink{r: s.r, judge: s.judge} }

// Split builds the result: as Changed the rows each part wrote, part by
// part, and as Unchanged the targets each part's writes left.
func (s *batchSink) Split() error {
	var res rowsUpdate
	for _, part := range s.parts {
		unchanged, err := s.r.unchangedRows(part.changed, part.targets)
		if err != nil {
			return err
		}
		res.changed.pushAll(part.changed)
		res.unchanged.pushAll(unchanged)
	}
	s.res = res
	return nil
}
