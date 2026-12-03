package filter

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// ErrRelatedPolicyRequired is a relation predicate on a policy-scoped
// relation built without the server's policy for the target table: the
// related rows the caller may see are undecided, so nothing is built.
var ErrRelatedPolicyRequired = errors.New("filter: a policy-scoped relation is built without the target's policy")

// buildRelated compiles an OpSome / OpNone relation predicate
// to one correlated EXISTS / NOT EXISTS over the related rows: the junction
// or target rows correlated to the owner, held to the tenant (or the
// target's policy) and to live rows, satisfying the node's child — the
// target's own filter — on one row. Each depth has its own aliases, so a
// relation back to the owner's table does not shadow it. Every relation
// subquery is built here, a pair table the relation tag declares included
// (buildPairTable).
func (b *SQLBuilder) buildRelated(s *buildState, node *FilterNode) (string, error) {
	rel, target := node.Field.Relation, node.Field.Related
	if target == nil {
		err := unresolvableRelation(node.Field, "has no target resource to filter")
		return "", err
	}
	err := rel.Check()
	if err != nil {
		err = unresolvableRelation(node.Field, err.Error())
		return "", err
	}
	// The target's predicates read its computed columns.
	exprs := target.ComputedSQL()
	depth := b.depth + 1
	visible := append([]string{b.schema.Name}, b.visible...)
	bind := s.binder(b.dialect)
	d := b.dialect

	join := relationTableAlias(rel.JoinTable, depth, visible)
	related := join
	if rel.TargetTable != "" {
		join = "rel" + strconv.Itoa(depth) + "__"
		related = relationTableAlias(rel.TargetTable, depth, append(visible, join))
	}

	var sb strings.Builder
	if node.Op == OpNone {
		sb.WriteString("NOT ")
	}
	sb.WriteString("EXISTS (SELECT 1 FROM ")
	writeTable(&sb, d, rel.JoinTable, join)
	if rel.TargetTable != "" {
		on, err := correlation(d, keyColumnsOn{rel.TargetTable, related, rel.TargetKeys}, keyColumnsOn{rel.JoinTable, join, rel.TargetColumns}, rel.TargetTypes)
		if err != nil {
			err = fmt.Errorf("relation %s: %w", node.Field.ExternalName, err)
			return "", err
		}
		sb.WriteString(" JOIN ")
		writeTable(&sb, d, rel.TargetTable, related)
		sb.WriteString(" ON " + on)
	}
	owner := keyColumnsOn{b.rowsTable(), b.schema.Name, rel.OwnerColumns()}
	correlated, err := correlation(d, keyColumnsOn{rel.JoinTable, join, rel.SourceColumns}, owner, rel.SourceTypes)
	if err != nil {
		err = fmt.Errorf("relation %s: %w", node.Field.ExternalName, err)
		return "", err
	}
	sb.WriteString(" WHERE " + correlated)

	// A policy-scoped relation declares no tenant column on its target:
	// the policy below decides which target rows are visible.
	scope, err := b.scope.clause(d, rel.JoinTable, rel.TenantColumn, join, joinTenantType(node.Field), bind)
	if err != nil {
		return "", err
	}
	sb.WriteString(scope)
	if rel.DeletedColumn != "" {
		sb.WriteString(" AND " + qualified(d, join, rel.DeletedColumn) + " IS NULL")
	}
	targetScope, err := b.scope.clause(d, rel.TargetTable, rel.TargetTenant, related, tenantColumnType(target, rel.TargetTenant), bind)
	if err != nil {
		return "", err
	}
	sb.WriteString(targetScope)
	if rel.TargetDeleted != "" {
		sb.WriteString(" AND " + qualified(d, related, rel.TargetDeleted) + " IS NULL")
	}

	nested := (*FilterNode)(nil)
	if len(node.Children) > 0 {
		nested = node.Children[0]
	}
	if rel.Policy {
		nested, err = b.related.on(node.Field, nested)
		if err != nil {
			return "", err
		}
	}
	if nested != nil {
		if related != target.Name {
			nested, err = rebaseNode(nested, target.Name, related, exprs, map[*FieldSchema]*FieldSchema{})
			if err != nil {
				err = fmt.Errorf("relation %s: %w", node.Field.ExternalName, err)
				return "", err
			}
		}
		nb := &SQLBuilder{
			schema: &ResourceSchema{Name: related}, table: targetTable(rel), dialect: b.dialect, scope: b.scope, related: b.related,
			depth: depth, visible: append(visible, join, related), exprs: exprs,
		}
		cond, err := s.selecting(func() (string, error) {
			nbNode, buildNodeErr := nb.buildNode(s, nested)
			return nbNode, buildNodeErr
		})
		if err != nil {
			return "", err
		}
		sb.WriteString(" AND " + cond)
	}
	sb.WriteByte(')')
	sbString := sb.String()
	return sbString, nil
}

// joinTenantType is the declared type of a relation's join-table tenant
// column: the target's, when the join table is the target's own table; ""
// for a pair table, which declares no types.
func joinTenantType(f *FieldSchema) core.FieldType {
	if f.Relation.TargetTable != "" {
		return ""
	}
	tenantType := tenantColumnType(f.Related, f.Relation.TenantColumn)
	return tenantType
}

// relationTableAlias is table itself unless a name already in scope is
// table's in any case (namedIn), else a name unique to the depth and apart
// from those in scope.
func relationTableAlias(table string, depth int, visible []string) string {
	held := func(name string) bool {
		named := namedIn(visible, name)
		return named
	}
	if !held(table) {
		return table
	}
	tableAlias := nameApart(table+"_rel"+strconv.Itoa(depth)+"__", held)
	return tableAlias
}

// writeTable writes table as a FROM item named alias, both quoted: an alias
// made from a table's name is the name's exact spelling too.
func writeTable(sb *strings.Builder, d Dialect, table, alias string) {
	sb.WriteString(d.QuoteIdent(table))
	if alias != table {
		sb.WriteByte(' ')
		sb.WriteString(d.QuoteIdent(alias))
	}
}

// rebaseNode is n with every field moved from table to alias: expressions
// that are table's columns, or JSON paths into them, name alias instead.
// SQL's unknown names no table and stays as it is. A field computed some
// other way (a column mapper's expression, or one of computed), or raw
// policy SQL, cannot be moved and is an error.
func rebaseNode(n *FilterNode, table, alias string, computed columnExprs, moved map[*FieldSchema]*FieldSchema) (*FilterNode, error) {
	if n == nil {
		return nil, nil
	}
	if n.Op == OpUnknown {
		return n, nil
	}
	if n.Op == OpRawSQL {
		err := fmt.Errorf("raw SQL cannot be applied to the aliased relation table %s", alias)
		return nil, err
	}
	out := *n
	// An element field or element path stays a placeholder: its own
	// `$some` / `$none` binds it to the element alias.
	if n.Field != nil && n.Field.Relation == nil && !isElement(n.Field) && !isElementPath(n.Field) {
		f, err := rebaseField(n.Field, table, alias, computed, moved)
		if err != nil {
			return nil, err
		}
		out.Field = f
	}
	if n.Keys != nil {
		ks := *n.Keys
		ks.Fields = make([]*FieldSchema, len(n.Keys.Fields))
		for i, kf := range n.Keys.Fields {
			f, err := rebaseField(kf, table, alias, computed, moved)
			if err != nil {
				return nil, err
			}
			ks.Fields[i] = f
		}
		out.Keys = &ks
	}
	if n.Field != nil && n.Field.Relation != nil {
		// A nested relation correlates to its owner, the builder's alias;
		// its own predicates are its target's.
		out.Children = n.Children
		node := &out
		return node, nil
	}
	if len(n.Children) > 0 {
		out.Children = make([]*FilterNode, len(n.Children))
		for i, c := range n.Children {
			rc, err := rebaseNode(c, table, alias, computed, moved)
			if err != nil {
				return nil, err
			}
			out.Children[i] = rc
		}
	}
	node := &out
	return node, nil
}

func rebaseField(f *FieldSchema, table, alias string, computed columnExprs, moved map[*FieldSchema]*FieldSchema) (*FieldSchema, error) {
	m, ok := moved[f]
	if ok {
		return m, nil
	}
	c := *f
	switch {
	case f.Path != nil:
		if f.Path.Expr != "" || f.Path.Table != table {
			err := fmt.Errorf("field %s is not a column of %s and cannot be filtered through a relation", f.ExternalName, table)
			return nil, err
		}
		p := *f.Path
		p.Table = alias
		c.Path = &p
	case f.Expr == "" && f.Table == table && !computed.computes(f):
		// The alias reads the table's column, whose type it compares.
		c.stored, _ = f.storedColumn()
	default:
		err := fmt.Errorf("field %s is not a column of %s and cannot be filtered through a relation", f.ExternalName, table)
		return nil, err
	}
	c.Table = alias
	moved[f] = &c
	field := &c
	return field, nil
}

// ErrRelationUnresolvable is a relation the server declared or wired so
// that it cannot be evaluated: no target resource, or no key field there,
// for a relation that needs one; a declaration that does not check; a
// policy-scoped relation without a target schema; or, outside SQL, no
// membership or include lookup, a lookup that is no RelationLookup for a
// relation that filters its target, a relation not resolved before
// Evaluate, or a comparison only SQL evaluates. It is the server's fault,
// never the request's.
var ErrRelationUnresolvable = errors.New("filter: a relation is declared or wired so that it cannot be evaluated")

// unresolvableRelation is ErrRelationUnresolvable for f, saying why.
func unresolvableRelation(f *FieldSchema, why string) error {
	err := fmt.Errorf("relation %s %s: %w", f.ExternalName, why, ErrRelationUnresolvable)
	return err
}

// invalidRelation is the request's fault on relation f: an operator it
// chose that the relation cannot take.
func invalidRelation(f *FieldSchema, msg string) error {
	err := core.NewError(ECodeInvalidRelation, fmt.Sprintf("relation '%s' %s", f.ExternalName, msg),
		core.WithField(f.ExternalName))
	return err
}
