package filter

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// ResolveOption configures ResolveMemberships' relation scoping, as the SQL
// builder's options scope relation subqueries.
type ResolveOption func(*resolveConfig)

type resolveConfig struct {
	scope   relationScope
	related relatedPolicies
}

// ResolveRelationScope scopes the relations ResolveMemberships resolves
// (RelationScope). A lookup reads one tenant's rows, so a RowTenant is
// refused: resolve each tenant's rows with its Tenant.
func ResolveRelationScope(s RelationScope) ResolveOption {
	scope := func(c *resolveConfig) { c.scope, c.related = s.tenancy(), s.policies() }
	return scope
}

func hasRelation(n *FilterNode) bool {
	if n == nil {
		return false
	}
	if n.Field != nil && n.Field.Relation != nil {
		return true
	}
	containsFunc := slices.ContainsFunc(n.Children, hasRelation)
	return containsFunc
}

// relation resolves a relation predicate to a membership of the owner's
// correlation fields: `$some` is the fields among the related rows'
// correlation keys, `$none` their negation or a NULL field (a NULL foreign
// key relates no row, so NOT EXISTS admits it). A key of several columns
// is a key set (OpKeyIn) over the owner's fields, as the correlated
// EXISTS equates every column.
func (r *memberResolver) relation(ctx context.Context, n *FilterNode) (*FilterNode, error) {
	f := n.Field
	if r.lookup == nil {
		err := unresolvableRelation(f, "needs a membership lookup to be evaluated outside SQL")
		return nil, err
	}
	err := checkResolvable(f)
	if err != nil {
		return nil, err
	}
	by := f.RelatedBy
	if len(by) != len(f.Relation.SourceColumns) {
		err = unresolvableRelation(f, "has no owner correlation field for each key column to evaluate outside SQL")
		return nil, err
	}
	if f.Related != nil && n.Op != OpSome && n.Op != OpNone {
		sh, err := relatedShorthand(n)
		if err != nil {
			return nil, err
		}
		n = sh
	}
	l, some, err := r.relationLookup(ctx, n)
	if err != nil {
		return nil, err
	}
	in, err := r.correlated(ctx, by, l)
	if err != nil {
		return nil, err
	}
	if some {
		return in, nil
	}
	none := []*FilterNode{{Op: OpNot, Children: []*FilterNode{in}}}
	for _, field := range by {
		none = append(none, &FilterNode{Field: field, Op: OpNull})
	}
	noMember := &FilterNode{Op: OpOr, Children: none}
	return noMember, nil
}

// correlated is the owner's correlation fields among the keys l projects:
// one field `$in` its values, several a key set of their keys, and no keys
// an empty `$in`, which admits no row.
func (r *memberResolver) correlated(ctx context.Context, by []*FieldSchema, l *Lookup) (*FilterNode, error) {
	if len(by) == 1 {
		members, _, err := r.values(ctx, by[0], l)
		if err != nil {
			return nil, err
		}
		in := &FilterNode{Field: by[0], Op: OpIn, Value: members}
		return in, nil
	}
	keys, err := r.keys(ctx, by, l)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		empty := &FilterNode{Field: by[0], Op: OpIn, Value: []any{}}
		return empty, nil
	}
	keyIn := &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: by[0].Table, Fields: by, Keys: keys}}
	return keyIn, nil
}

// checkResolvable refuses, outside SQL, a relation that does not check.
func checkResolvable(f *FieldSchema) error {
	err := f.Relation.Check()
	if err != nil {
		err = unresolvableRelation(f, err.Error())
		return err
	}
	return nil
}

// projecting is l projecting columns: Project for one, ProjectKey for
// several.
func projecting(l *Lookup, columns []string) *Lookup {
	if len(columns) == 1 {
		l.Project, l.ProjectKey = columns[0], nil
	} else {
		l.Project, l.ProjectKey = "", columns
	}
	return l
}

// memberOf is the condition that columns are among what l projects:
// WhereMember for one column, WhereKeyMember for several.
func memberOf(columns []string, l *Lookup) *LookupCond {
	if len(columns) == 1 {
		whereMember := WhereMember(columns[0], l)
		return whereMember
	}
	whereKeyMember := WhereKeyMember(columns, l)
	return whereKeyMember
}

// relationLookup is the lookup of the related rows' correlation values a
// relation predicate tests, and whether the predicate holds for owners
// among them (else for owners outside them).
func (r *memberResolver) relationLookup(ctx context.Context, n *FilterNode) (*Lookup, bool, error) {
	terms, err := r.relationTerms(ctx, n)
	if err != nil {
		return nil, false, err
	}
	rel := n.Field.Relation
	cond, some := terms.cond, terms.some
	if rel.TargetTable == "" {
		where, scopeErr := r.scoped(rel.JoinTable, rel.SourceColumns, rel.TenantColumn, rel.DeletedColumn, cond)
		if scopeErr != nil {
			return nil, false, scopeErr
		}
		p := projecting(&Lookup{Table: rel.JoinTable, Where: where, Filter: terms.filter}, rel.SourceColumns)
		return p, some, nil
	}
	target, err := r.targetRows(rel, terms.filter, nil)
	if err != nil {
		return nil, false, err
	}
	targets := memberOf(rel.TargetColumns, target).typed(rel.TargetTypes)
	if cond != nil {
		targets = WhereAll(cond, targets)
	}
	where, err := r.scoped(rel.JoinTable, rel.SourceColumns, rel.TenantColumn, rel.DeletedColumn, targets)
	if err != nil {
		return nil, false, err
	}
	p := projecting(&Lookup{Table: rel.JoinTable, Where: where}, rel.SourceColumns)
	return p, some, nil
}

// relationTerms are what a relation predicate n tests beyond its relation's
// scope: cond, the comparison on the pair table's target column of a pair
// table compared by key (nil for any other relation, and for a key's NULL
// tests), filter, the related rows' own condition, the target's policy
// beside it, with the target's own relations resolved, and whether the
// predicate holds for owners among the rows they select (else for owners
// outside them).
type relationTerms struct {
	cond   *LookupCond
	filter *ParsedFilter
	some   bool
}

func (r *memberResolver) relationTerms(ctx context.Context, n *FilterNode) (relationTerms, error) {
	f := n.Field
	rel := f.Relation
	if f.Related == nil {
		if rel.Policy {
			err := unresolvableRelation(f, "is policy-scoped without a target schema to hold its policy")
			return relationTerms{}, err
		}
		// A pair table compared by key: the predicate's comparison is on
		// the pair's target column.
		cond, some, err := keyCondition(f, n)
		if err != nil {
			return relationTerms{}, err
		}
		terms := relationTerms{cond: cond, some: some}
		return terms, nil
	}
	var nested *FilterNode
	if len(n.Children) > 0 {
		nested = n.Children[0]
	}
	var err error
	if rel.Policy {
		nested, err = r.cfg.related.on(f, nested)
		if err != nil {
			return relationTerms{}, err
		}
	}
	// The target's own relations, depth 2.
	nested, err = r.resolve(ctx, nested)
	if err != nil {
		return relationTerms{}, err
	}
	terms := relationTerms{some: n.Op == OpSome}
	if nested != nil {
		terms.filter = NewParsedFilter(&FilterAST{Root: nested})
	}
	return terms, nil
}

// targetRows is the lookup of the keys of rel's target rows in the scope,
// live, filter selects and, unless it is nil, within selects.
func (r *memberResolver) targetRows(rel *core.RelationSchema, filter *ParsedFilter, within *LookupCond) (*Lookup, error) {
	where, err := r.scoped(rel.TargetTable, rel.TargetKeys, rel.TargetTenant, rel.TargetDeleted, within)
	if err != nil {
		return nil, err
	}
	target := projecting(&Lookup{Table: rel.TargetTable, Where: where, Filter: filter}, rel.TargetKeys)
	return target, nil
}

// scoped is a lookup condition over table's live rows of the tenant, no
// projected column NULL, and cond.
func (r *memberResolver) scoped(table string, project []string, tenant, deleted string, cond *LookupCond) (*LookupCond, error) {
	conds := make([]*LookupCond, 0, len(project)+3)
	for _, column := range project {
		conds = append(conds, WhereNotNull(column))
	}
	err := r.cfg.scope.tenantMissing(table, tenant)
	if err != nil {
		return nil, err
	}
	if tenant != "" && !r.cfg.scope.unscoped {
		conds = append(conds, WhereEq(tenant, r.cfg.scope.tenant))
	}
	if deleted != "" {
		conds = append(conds, WhereNull(deleted))
	}
	if cond != nil {
		conds = append(conds, cond)
	}
	scoped := WhereAll(conds...)
	return scoped, nil
}

// keyCondition is the lookup condition a key comparison on a pair table
// makes on its one target column, typed as the relation types it, and
// whether owners among the matching pairs satisfy it (`$eq`, `$in`,
// `$not_null`) or owners outside them (`$ne`, `$nin`, `$null`). A key of
// several columns takes only the NULL tests, as in SQL (checkPairKeyOp).
func keyCondition(f *FieldSchema, n *FilterNode) (*LookupCond, bool, error) {
	err := checkPairKeyOp(f, n.Op)
	if err != nil {
		return nil, false, err
	}
	column, types := f.Relation.TargetColumns[0], f.Relation.TargetTypes[:1]
	switch n.Op {
	case OpEq:
		typed := WhereEq(column, n.Value).typed(types)
		return typed, true, nil
	case OpNe:
		typed := WhereEq(column, n.Value).typed(types)
		return typed, false, nil
	case OpIn, OpNin:
		vs, ok := core.AnySlice(n.Value)
		if !ok {
			err = fmt.Errorf("$%s requires an array value, got %s", n.Op, gowalker.TypeText(reflect.TypeOf(n.Value)))
			return nil, false, err
		}
		typed := WhereIn(column, vs...).typed(types)
		matched := n.Op == OpIn
		return typed, matched, nil
	case OpNotNull:
		return nil, true, nil
	case OpNull:
		return nil, false, nil
	}
	err = unresolvableRelation(f, fmt.Sprintf("compares its key with $%s, which only SQL evaluates", n.Op))
	return nil, false, err
}
