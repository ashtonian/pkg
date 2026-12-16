package quarry

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/filter"
)

// Query is an immutable list expression bound to one resource.
type Query[T any] struct {
	resource *Resource[T]
	params   client.ListParams[T]
	takeZero bool
}

// Query starts a list with the resource's defaults.
func (r *Resource[T]) Query() Query[T] {
	q := Query[T]{resource: r}
	return q
}

// Where requires every condition, in addition to the preceding conditions.
func (q Query[T]) Where(conditions ...client.Cond[T]) Query[T] {
	all := append([]client.Cond[T]{q.params.Filter}, conditions...)
	q.params.Filter = client.And(all...)
	return q
}

// OrderBy appends sort keys in priority order.
func (q Query[T]) OrderBy(orders ...client.Order[T]) Query[T] {
	q.params.Sort = slices.Concat(q.params.Sort, orders)
	return q
}

// Take sets the requested page size. Zero has the list parser's no-rows semantics.
func (q Query[T]) Take(size int) Query[T] {
	q.params.PageSize = size
	q.takeZero = size == 0
	return q
}

// After continues from the given cursor.
func (q Query[T]) After(cursor filter.Cursor) Query[T] {
	q.params.Cursor = string(cursor)
	return q
}

// Request seals the expression through the same parser as a client request.
func (q Query[T]) Request() (*ListRequest, error) {
	if q.resource == nil {
		err := errors.New("quarry: query needs a resource")
		return nil, err
	}
	p := q.params
	p.NoRows = q.takeZero || p.NoRows
	values, err := p.Values()
	if err != nil {
		return nil, err
	}
	req, err := q.resource.ParseList(values)
	return req, err
}

// Page reads one page under scope.
func (q Query[T]) Page(ctx context.Context, scope Scope, opts ...ListOption) (*filter.Page[T], error) {
	req, err := q.Request()
	if err != nil {
		return nil, err
	}
	page, err := q.resource.List(ctx, req, scope, opts...)
	return page, err
}

// First returns the first row and whether one matched.
func (q Query[T]) First(ctx context.Context, scope Scope, opts ...ListOption) (T, bool, error) {
	var zero T
	req, err := q.Request()
	if err != nil {
		return zero, false, err
	}
	req.pageSize = 1
	page, err := q.resource.List(ctx, req, scope, opts...)
	if err != nil || len(page.Items) == 0 {
		return zero, false, err
	}
	item := page.Items[0]
	return item, true, nil
}

// populationRequest preserves parser checks on any row-shaping options before
// removing them for the totals-only request that the list route executes.
func (q Query[T]) populationRequest(ctx context.Context, scope Scope, total client.Total, facets []string) (*ListRequest, error) {
	q.params.IncludeTotal = total
	q.params.Facets = facets
	p := q.params
	shapesRows := p.PageSize != 0 || p.Cursor != "" || len(p.Sort) != 0 || len(p.Include) != 0 || len(p.Expand) != 0
	if !shapesRows {
		q.takeZero = true
	}
	req, err := q.Request()
	if err != nil || req.noRows {
		return req, err
	}
	population, err := q.resource.core.population(ctx, req, scope)
	return population, err
}

// population is req, checked as its list would be under scope, as the
// request of its totals alone (populationRequest).
func (r *resourceCore) population(ctx context.Context, req *ListRequest, scope Scope) (*ListRequest, error) {
	err := r.ready(ctx, scope)
	if err != nil {
		return nil, err
	}
	_, err = r.composeList(req, scope)
	if err != nil {
		return nil, err
	}
	input := ListInput{NoRows: true, IncludeTotal: req.total, Facets: req.facets}
	population, err := r.parseListInputAt(input, req.now)
	if err != nil {
		return nil, err
	}
	population.filter = req.filter
	return population, nil
}

// Count returns the size of the scoped matching population, counted as a
// request's exact total is: at most the resource's TotalsUpTo rows, a
// count that stops there reporting AtLeast, and E2067 on a resource that
// answers estimated totals alone (EstimatedTotalsOnly). Resource.Count
// counts a nil request's rows unbounded.
func (q Query[T]) Count(ctx context.Context, scope Scope, opts ...ListOption) (RowCount, error) {
	req, err := q.populationRequest(ctx, scope, client.TotalExact, nil)
	if err != nil {
		return RowCount{}, err
	}
	page, err := q.resource.List(ctx, req, scope, opts...)
	if err != nil {
		return RowCount{}, err
	}
	if page.PageInfo.TotalCount == nil {
		err = fmt.Errorf("quarry: %s: exact count missing from page", q.resource.Table())
		return RowCount{}, err
	}
	total := RowCount{N: *page.PageInfo.TotalCount, AtLeast: page.PageInfo.TotalCountAtLeast}
	return total, nil
}

// All walks pages by cursor. Each iteration starts from the query's initial cursor.
func (q Query[T]) All(ctx context.Context, scope Scope, opts ...ListOption) iter.Seq2[T, error] {
	walk := func(yield func(T, error) bool) {
		req, err := q.Request()
		if err != nil {
			var zero T
			yield(zero, err)
			return
		}
		for {
			page, readErr := q.resource.List(ctx, req, scope, opts...)
			if readErr != nil {
				var zero T
				yield(zero, readErr)
				return
			}
			for _, item := range page.Items {
				if !yield(item, nil) {
					return
				}
			}
			if !page.PageInfo.HasNextPage {
				return
			}
			req.cursor = string(page.PageInfo.EndCursor)
			// The filter stays fixed. Time-dependent scope policies apply at each read.
			req.now = q.resource.core.cfg.Now()
		}
	}
	return walk
}

// Matching targets the rows satisfying q's filter. A page boundary is refused:
// a write cannot interpret it as a bound on the rows it will change.
func Matching[T any](q Query[T]) Target {
	req, err := q.Request()
	if err != nil {
		target := Target{err: err}
		return target
	}
	if q.params.PageSize != 0 || q.takeZero || q.params.Cursor != "" {
		err = errors.New("quarry: a matching write target cannot specify a page size or cursor")
		target := Target{err: err}
		return target
	}
	target := ByFilter(req.Filter())
	return target
}
