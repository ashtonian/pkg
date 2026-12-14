package sqlplan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Delete is a composed delete compiled for a dialect: Lock, when the plan
// has it, takes the target's rows first and returns their keys, Pairs
// remove their pairs, and Owner deletes them, RETURNING the resource's
// Columns as they stood. With Lock, Pairs and Owner are Keyed to the rows
// it locked (Bound).
type Delete struct {
	Lock *Statement
	// Pairs remove the pairs of the rows Owner deletes, a statement per
	// relation of backend.DeleteRequest.Pairs, in their order.
	Pairs []Bound
	Owner Bound
	// MaxRows is the most rows a filter target may hold
	// (backend.DeleteRequest.MaxRows), zero for a key target: Lock reads at
	// most one more, so an executor that reads more refuses the delete
	// (TooManyRows) before Pairs and Owner run.
	MaxRows int

	table string
}

// TooManyRows is the refusal of a filter target that holds more rows than
// MaxRows.
func (d *Delete) TooManyRows() error {
	err := backend.TooManyRows(d.table, d.MaxRows)
	return err
}

// CompileDelete compiles req for d: DELETE FROM the table WHERE
// req.Where, RETURNING the resource's Columns. A target of several rows
// is locked first in key order, as an update's is, so two deletes over
// overlapping rows lock them in one order; a filter target is locked and
// counted to one row past its bound, on a dialect without row locks too.
//
// A delete that removes pairs (req.Pairs) locks its rows on a dialect with
// row locks whatever its target, since an owner's row is the lock unit of
// its memberships, then removes the pairs of the rows it locked, then
// deletes those of them that hold no pair: a pair a write that does not
// lock the row adds in between, from the relation's other side without a
// foreign key, keeps the row and its pairs.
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
	plan := &Delete{MaxRows: req.MaxRows, table: res.Table}
	lock := d.RowLock()
	pairs := req.Pairs
	ordersLocks := lock != "" && (len(req.Keys) != 1 || len(pairs) > 0)
	if ordersLocks || req.MaxRows > 0 {
		var order, bound string
		if ordersLocks {
			order = " ORDER BY " + keyOrder(d, res)
		}
		if req.MaxRows > 0 {
			bound = " LIMIT " + strconv.Itoa(req.MaxRows+1)
		}
		var keys string
		keys, err = keyProjection(res, sql)
		if err != nil {
			return nil, err
		}
		plan.Lock = &Statement{SQL: "SELECT " + keys + " FROM " + table + " WHERE " + where + order + bound + lock, Args: args}
	}
	first := plan.Lock != nil
	var ownerWhere strings.Builder
	ownerWhere.WriteString(where)
	ownerArgs := slices.Clone(args)
	for _, rel := range pairs {
		var removal Bound
		removal, err = pairRemoval(d, res, rel, where, args, req.Relations.Tenant, first)
		if err != nil {
			err = fmt.Errorf("quarry: %s: pairs of %s: %w", res.Table, rel.JoinTable, err)
			return nil, err
		}
		plan.Pairs = append(plan.Pairs, removal)
		var held string
		var heldArgs []any
		held, heldArgs, err = pairsHeld(d, res, rel, req.Relations.Tenant, len(ownerArgs))
		if err != nil {
			err = fmt.Errorf("quarry: %s: pairs of %s: %w", res.Table, rel.JoinTable, err)
			return nil, err
		}
		ownerWhere.WriteString(" AND NOT " + held)
		ownerArgs = append(ownerArgs, heldArgs...)
	}
	plan.Owner = keyedTo(d, res, first, "DELETE FROM "+table+" WHERE "+ownerWhere.String(), " RETURNING "+sql.Projection, ownerArgs)
	return plan, nil
}

// pairRemoval is the statement that removes rel's pairs of the rows where,
// res's WHERE with its args, selects, of those the delete's Lock locked
// when first holds: every pair whose source columns hold such a row's
// key, a soft-deleted pair's too, of the pair table's tenant tenant when
// it has a tenant column.
func pairRemoval(d filter.Dialect, res *backend.Resource, rel *core.RelationSchema, where string, args []any, tenant any, first bool) (Bound, error) {
	pairs := d.QuoteIdent(rel.JoinTable)
	owner := d.QuoteIdent(res.Table)
	correlated, err := pairCorrelation(d, res, rel)
	if err != nil {
		return Bound{}, err
	}
	removalArgs := slices.Clone(args)
	head := "DELETE FROM " + pairs + " WHERE EXISTS (SELECT 1 FROM " + owner + " WHERE " + correlated + " AND " + where
	tail := ")"
	if rel.TenantColumn != "" {
		if tenant == nil {
			err = fmt.Errorf("the pair table's tenant column %s holds the scope's tenant, and the delete binds none", rel.TenantColumn)
			return Bound{}, err
		}
		removalArgs = append(removalArgs, tenant)
		tail += " AND " + pairs + "." + d.QuoteIdent(rel.TenantColumn) + " = " + d.Placeholder(len(removalArgs))
	}
	removal := keyedTo(d, res, first, head, tail, removalArgs)
	return removal, nil
}

// pairsHeld is the condition that the owner row a DELETE of res's table
// reads holds a pair of rel, of the pair table's tenant tenant when it has
// a tenant column: an EXISTS whose placeholders follow offset ones.
func pairsHeld(d filter.Dialect, res *backend.Resource, rel *core.RelationSchema, tenant any, offset int) (string, []any, error) {
	pairs := d.QuoteIdent(rel.JoinTable)
	correlated, err := pairCorrelation(d, res, rel)
	if err != nil {
		return "", nil, err
	}
	held := "EXISTS (SELECT 1 FROM " + pairs + " WHERE " + correlated
	var args []any
	if rel.TenantColumn != "" {
		args = append(args, tenant)
		held += " AND " + pairs + "." + d.QuoteIdent(rel.TenantColumn) + " = " + d.Placeholder(offset+1)
	}
	held += ")"
	return held, args, nil
}

// pairCorrelation is the condition that a row of rel's pair table pairs a
// row of res's table: each source column equal to the owner column it
// holds, compared as their key type compares (filter.Dialect.KeyOperand).
func pairCorrelation(d filter.Dialect, res *backend.Resource, rel *core.RelationSchema) (string, error) {
	pairs := d.QuoteIdent(rel.JoinTable)
	owner := d.QuoteIdent(res.Table)
	ownerColumns := rel.OwnerColumns()
	terms := make([]string, len(rel.SourceColumns))
	for i, source := range rel.SourceColumns {
		t := rel.SourceTypes[i]
		left := core.KeyColumn{Table: rel.JoinTable, Column: source, Expr: pairs + "." + d.QuoteIdent(source)}
		right := core.KeyColumn{Table: res.Table, Column: ownerColumns[i], Expr: owner + "." + d.QuoteIdent(ownerColumns[i])}
		l, err := d.EquatedKey(left, right, t)
		if err != nil {
			return "", err
		}
		r, err := d.EquatedKey(right, left, t)
		if err != nil {
			return "", err
		}
		terms[i] = d.KeyOperand(l, t) + " = " + d.KeyOperand(r, t)
	}
	correlated := strings.Join(terms, " AND ")
	return correlated, nil
}
