package sqlplan

import (
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Delete is a composed delete compiled for a dialect: Lock, when the plan
// has it, takes the target's rows first, and Owner deletes them,
// RETURNING the resource's Columns as they stood.
type Delete struct {
	Lock  *Statement
	Owner Statement
	// MaxRows is the most rows a filter target may hold
	// (backend.DeleteRequest.MaxRows), zero for a key target: Lock reads at
	// most one more, so an executor that reads more refuses the delete
	// before Owner runs, and one whose DELETE returns more refuses it
	// after.
	MaxRows int
}

// CompileDelete compiles req for d: DELETE FROM the table WHERE
// req.Where, RETURNING the resource's Columns. A target of several rows
// is locked first in key order, as an update's is, so two deletes over
// overlapping rows lock them in one order; a filter target is locked and
// counted to one row past its bound, on a dialect without row locks too.
func CompileDelete(untyped filter.Dialect, req backend.DeleteRequest) (*Delete, error) {
	res := req.Resource
	d, err := Typed(untyped, req.Catalog, res)
	if err != nil {
		return nil, err
	}
	sql, err := sqlOf(res)
	if err != nil {
		return nil, err
	}
	where, args, err := compileWhere(d, res, req.Where, req.Relations, 0)
	if err != nil {
		return nil, err
	}
	table := d.QuoteIdent(res.Table)
	plan := &Delete{MaxRows: req.MaxRows}
	lock := d.RowLock()
	ordersLocks := lock != "" && len(req.Keys) != 1
	if ordersLocks || req.MaxRows > 0 {
		var order, bound string
		if ordersLocks {
			order = " ORDER BY " + keyOrder(d, res)
		}
		if req.MaxRows > 0 {
			bound = " LIMIT " + strconv.Itoa(req.MaxRows+1)
		}
		plan.Lock = &Statement{SQL: "SELECT 1 FROM " + table + " WHERE " + where + order + bound + lock, Args: args}
	}
	plan.Owner = Statement{SQL: "DELETE FROM " + table + " WHERE " + where + " RETURNING " + sql.Projection, Args: slices.Clone(args)}
	return plan, nil
}
