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
// has it, takes the target's rows first, Pairs remove their pairs, and
// Owner deletes them, RETURNING the resource's Columns as they stood.
type Delete struct {
	Lock *Statement
	// Pairs remove the pairs of the rows Owner deletes, a statement per
	// relation of backend.DeleteRequest.Pairs, in their order.
	Pairs []Statement
	Owner Statement
	// MaxRows is the most rows a filter target may hold
	// (backend.DeleteRequest.MaxRows), zero for a key target: Lock reads at
	// most one more, so an executor that reads more refuses the delete
	// before Pairs and Owner run, and one whose DELETE returns more refuses
	// it after.
	MaxRows int
}

// CompileDelete compiles req for d: DELETE FROM the table WHERE
// req.Where, RETURNING the resource's Columns. A target of several rows
// is locked first in key order, as an update's is, so two deletes over
// overlapping rows lock them in one order; a filter target is locked and
// counted to one row past its bound, on a dialect without row locks too.
//
// A delete that removes pairs (req.Pairs) locks its rows on a dialect with
// row locks whatever its target, since an owner's row is the lock unit of
// its memberships, then removes the pairs of the rows req.Where selects,
// then deletes those rows that hold no pair: a row another transaction
// commits between the two with pairs of its own was never the delete's,
// and is left with them.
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
	pairs := req.Pairs()
	ordersLocks := lock != "" && (len(req.Keys) != 1 || len(pairs) > 0)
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
	var ownerWhere strings.Builder
	ownerWhere.WriteString(where)
	ownerArgs := slices.Clone(args)
	for _, rel := range pairs {
		var removal Statement
		removal, err = pairRemoval(d, res, rel, where, args, req.Relations.Tenant)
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
	plan.Owner = Statement{SQL: "DELETE FROM " + table + " WHERE " + ownerWhere.String() + " RETURNING " + sql.Projection, Args: ownerArgs}
	return plan, nil
}

// pairRemoval is the statement that removes rel's pairs of the rows where,
// res's WHERE with its args, selects: every pair whose source columns hold
// such a row's key, a soft-deleted pair's too, of the pair table's tenant
// tenant when it has a tenant column.
func pairRemoval(d filter.Dialect, res *backend.Resource, rel *core.RelationSchema, where string, args []any, tenant any) (Statement, error) {
	pairs := d.QuoteIdent(rel.JoinTable)
	owner := d.QuoteIdent(res.Table)
	correlated, err := pairCorrelation(d, res, rel)
	if err != nil {
		return Statement{}, err
	}
	removalArgs := slices.Clone(args)
	var b strings.Builder
	b.WriteString("DELETE FROM " + pairs + " WHERE EXISTS (SELECT 1 FROM " + owner + " WHERE " + correlated + " AND " + where + ")")
	if rel.TenantColumn != "" {
		if tenant == nil {
			err = fmt.Errorf("the pair table's tenant column %s holds the scope's tenant, and the delete binds none", rel.TenantColumn)
			return Statement{}, err
		}
		removalArgs = append(removalArgs, tenant)
		b.WriteString(" AND " + pairs + "." + d.QuoteIdent(rel.TenantColumn) + " = " + d.Placeholder(len(removalArgs)))
	}
	removal := Statement{SQL: b.String(), Args: removalArgs}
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
