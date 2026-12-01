package filter

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// buildMember compiles a membership node to an IN subquery. The field and
// the projected column compare as a filter compares the field's type
// (keyOperand): a decimal stored as "1.50" is a member where 1.5 is.
func (b *SQLBuilder) buildMember(s *buildState, node *FilterNode) (string, error) {
	matched := node.Field == nil || FieldExpr(b.dialect, node.Field) == "" || node.Member == nil
	if matched {
		err := invalidLookup("membership node has no field expression or lookup")
		return "", err
	}
	node = b.computed(node)
	l := node.Member
	err := l.validateProjecting(1)
	if err != nil {
		return "", err
	}
	t := core.TypeInfo{Type: node.Field.DataType, NumberKind: node.Field.NumberKind, Enum: node.Field.Enum}
	ref, _ := node.Field.storedColumn()
	left := core.KeyColumn{Table: ref.Table, Column: ref.Column, Expr: FieldExpr(b.dialect, node.Field)}
	column := l.projected()[0]
	right := core.KeyColumn{Table: l.Table, Column: column, Expr: quoteTable(b.dialect, l.Table) + "." + b.dialect.QuoteIdent(column)}
	operand, projected, err := equatedOperands(b.dialect, left, right, t)
	if err != nil {
		return "", err
	}
	sub, err := b.lookupSQL(s, l, func(_ int, _ string) string { return projected })
	if err != nil {
		return "", err
	}
	member := operand + " IN " + sub
	return member, nil
}

// lookupRenderFailed is err, the dialect's failure to render a lookup's
// condition on subject (a column or a key's columns): a table whose catalog
// the dialect lacks (core.ErrCatalogUnchecked) stays that, which reading
// the catalog cures; anything else is the policy's fault (invalidLookup).
func lookupRenderFailed(subject string, err error) error {
	if errors.Is(err, core.ErrCatalogUnchecked) {
		unchecked := fmt.Errorf("%s: %w", subject, err)
		return unchecked
	}
	invalid := invalidLookup(fmt.Sprintf("%s: %v", subject, err))
	return invalid
}

// lookupSQL renders a lookup as the subquery `(SELECT project FROM table
// WHERE …)`: its condition, then its filter on the table's own columns.
// Every column is qualified by the table, which may name its schema; the
// i-th projected column is read through project.
func (b *SQLBuilder) lookupSQL(s *buildState, l *Lookup, project func(i int, column string) string) (string, error) {
	table := quoteTable(b.dialect, l.Table)
	projected := l.projected()
	selected := make([]string, len(projected))
	for i, c := range projected {
		selected[i] = project(i, table+"."+b.dialect.QuoteIdent(c))
	}
	var sb strings.Builder
	sb.WriteString("(SELECT ")
	sb.WriteString(strings.Join(selected, ", "))
	sb.WriteString(" FROM ")
	sb.WriteString(table)
	var where []string
	if l.Where != nil {
		cond, err := b.lookupCondSQL(s, l.Where, l.Table)
		if err != nil {
			return "", err
		}
		where = append(where, cond)
	}
	if l.Filter != nil && l.Filter.ast != nil && l.Filter.ast.Root != nil {
		fb := &SQLBuilder{schema: &ResourceSchema{Name: l.Table}, dialect: b.dialect, scope: b.scope, related: b.related}
		cond, err := s.selecting(func() (string, error) {
			node, err := fb.buildNode(s, l.Filter.ast.Root)
			return node, err
		})
		if err != nil {
			return "", err
		}
		where = append(where, cond)
	}
	if len(where) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(where, " AND "))
	}
	sb.WriteByte(')')
	sql := sb.String()
	return sql, nil
}

// lookupCondSQL renders c on the columns of the lookup table, which may
// name its schema.
func (b *SQLBuilder) lookupCondSQL(s *buildState, c *LookupCond, lookupTable string) (string, error) {
	bind := s.binder(b.dialect)
	table := quoteTable(b.dialect, lookupTable)
	q := func(column string) string {
		text := table + "." + b.dialect.QuoteIdent(column)
		return text
	}
	join := func(children []*LookupCond, sep string) (string, error) {
		parts := make([]string, len(children))
		for i, child := range children {
			part, err := b.lookupCondSQL(s, child, lookupTable)
			if err != nil {
				return "", err
			}
			parts[i] = part
		}
		text := "(" + strings.Join(parts, sep) + ")"
		return text, nil
	}
	switch {
	case len(c.And) > 0:
		condSQL, err := join(c.And, " AND ")
		return condSQL, err
	case len(c.Or) > 0:
		condSQL, err := join(c.Or, " OR ")
		return condSQL, err
	}
	switch c.Op {
	case LookupOpEq:
		stored, err := lookupStored(c.Column, c.Value)
		if err != nil {
			return "", err
		}
		matched := c.Types == nil && !core.IsKeyType(core.TypeOf(reflect.TypeOf(stored)).Type)
		if matched {
			// A value of no scalar type binds as the driver encodes it.
			condSQL := q(c.Column) + " = " + bind(c.Value)
			return condSQL, nil
		}
		// As `$eq` compares its type: a decimal by value, a timestamp as
		// its canonical text.
		column, values, err := lookupSet(&LookupCond{Column: c.Column, Values: []any{c.Value}, Types: c.Types}, q(c.Column))
		if err != nil {
			return "", err
		}
		sql, err := b.dialect.Condition(column, OpEq, values[0], bind)
		if err != nil {
			err = lookupRenderFailed(fmt.Sprintf("lookup column %q", c.Column), err)
			return "", err
		}
		return sql, nil
	case LookupOpIn:
		if len(c.Values) == 0 {
			return "1=0", nil
		}
		column, members, err := lookupSet(c, q(c.Column))
		if err != nil {
			return "", err
		}
		column.stored = ColumnRef{Table: lookupTable, Column: c.Column}
		sql, err := b.dialect.memberSet(column, members, true, bind)
		if err != nil {
			// The lookup is the server's: its values are no request's fault.
			err = lookupRenderFailed(fmt.Sprintf("lookup column %q", c.Column), err)
			return "", err
		}
		return sql, nil
	case LookupOpNotNull:
		condSQL := q(c.Column) + " IS NOT NULL"
		return condSQL, nil
	case LookupOpMember, LookupOpKeyMember:
		condSQL, err := b.lookupMemberSQL(s, c, lookupTable, q)
		return condSQL, err
	case LookupOpKeyIn:
		if len(c.Keys) == 0 {
			return "1=0", nil
		}
		types, keys, err := lookupKeys(c)
		if err != nil {
			return "", err
		}
		sql, err := b.dialect.keyIn(lookupTable, q, c.Columns, types, keys, true, bind)
		if err != nil {
			err = lookupRenderFailed(fmt.Sprintf("lookup key (%s)", strings.Join(c.Columns, ", ")), err)
			return "", err
		}
		return sql, nil
	}
	condSQL := q(c.Column) + " IS NULL"
	return condSQL, nil
}

// lookupMemberSQL renders a member condition: its column, or the row of
// its Columns, IN the inner lookup's projection. Typed (LookupCond.Types),
// each column and its projected column compare as the type compares
// (keyOperand); untyped, as stored.
func (b *SQLBuilder) lookupMemberSQL(s *buildState, c *LookupCond, table string, q func(column string) string) (string, error) {
	columns := c.Columns
	if c.Op == LookupOpMember {
		columns = []string{c.Column}
	}
	projected := c.Lookup.projected()
	operands := make([]string, len(columns))
	selected := make([]string, len(columns))
	for i, column := range columns {
		t := core.TypeInfo{Type: core.FieldTypeString}
		if c.Types != nil {
			t = c.Types[i]
		}
		left := core.KeyColumn{Table: table, Column: column, Expr: q(column)}
		right := core.KeyColumn{Table: c.Lookup.Table, Column: projected[i],
			Expr: quoteTable(b.dialect, c.Lookup.Table) + "." + b.dialect.QuoteIdent(projected[i])}
		var err error
		operands[i], selected[i], err = equatedOperands(b.dialect, left, right, t)
		if err != nil {
			return "", err
		}
	}
	sub, err := b.lookupSQL(s, c.Lookup, func(i int, _ string) string {
		projection := selected[i]
		return projection
	})
	if err != nil {
		return "", err
	}
	if len(operands) == 1 {
		memberSQL := operands[0] + " IN " + sub
		return memberSQL, nil
	}
	memberSQL := "(" + strings.Join(operands, ", ") + ") IN " + sub
	return memberSQL, nil
}

// lookupKeys are a WhereKeyIn's types and keys as the set Dialect.KeyIn
// binds: its Types, or else each column typed by its values' Go type as
// WhereIn's (lookupSet), each value in its type's canonical form.
func lookupKeys(c *LookupCond) ([]core.TypeInfo, []core.Key, error) {
	if c.Types != nil {
		return c.Types, c.Keys, nil
	}
	types := make([]core.TypeInfo, len(c.Columns))
	keys := make([]core.Key, len(c.Keys))
	for i := range keys {
		keys[i] = make(core.Key, len(c.Columns))
	}
	values := make([]any, len(c.Keys))
	for j, column := range c.Columns {
		for i, k := range c.Keys {
			values[i] = k[j]
		}
		field, members, err := lookupSet(&LookupCond{Column: column, Values: values}, "")
		if err != nil {
			return nil, nil, err
		}
		types[j] = core.TypeInfo{Type: field.DataType}
		for i, m := range members {
			keys[i][j] = m
		}
	}
	return types, keys, nil
}

// lookupSet is a WhereIn list as the set `$in` binds: its column, read as
// expr, typed by its Types, or else by its values' Go type (core.TypeOf),
// one scalar type for all of them, and each value in that type's canonical
// form, so the dialect binds the list as one parameter whatever its length.
// Either way a value is read as the database holds it first
// (lookupStored), so a scanned pointer or a driver.Valuer is typed and
// compared as the value it stands for.
func lookupSet(c *LookupCond, expr string) (*FieldSchema, []any, error) {
	stored := make([]any, len(c.Values))
	for i, v := range c.Values {
		s, err := lookupStored(c.Column, v)
		if err != nil {
			return nil, nil, err
		}
		if s == nil {
			err = invalidLookup(fmt.Sprintf("lookup column %q lists NULL; use WhereNull", c.Column))
			return nil, nil, err
		}
		stored[i] = s
	}
	if c.Types != nil {
		t := c.Types[0]
		members := make([]any, len(stored))
		for i, v := range stored {
			m, err := core.NormalizeScalar(t.Type, t.NumberKind, projectedValue(v))
			if err != nil {
				err = invalidLookup(fmt.Sprintf("lookup column %q: %v", c.Column, err))
				return nil, nil, err
			}
			members[i] = m
		}
		field := keyField(c.Column, expr, t)
		return field, members, nil
	}
	var typ core.FieldType
	members := make([]any, len(stored))
	for i, v := range stored {
		info := core.TypeOf(reflect.TypeOf(v))
		if !core.IsKeyType(info.Type) {
			err := invalidLookup(fmt.Sprintf("lookup column %q lists a %s, no scalar value", c.Column, gowalker.TypeText(reflect.TypeOf(v))))
			return nil, nil, err
		}
		if typ == "" {
			typ = info.Type
		} else if info.Type != typ {
			err := invalidLookup(fmt.Sprintf("lookup column %q lists %s and %s values; a set holds one type", c.Column, typ, info.Type))
			return nil, nil, err
		}
		m, err := core.NormalizeScalar(typ, info.NumberKind, v)
		if err != nil {
			err = invalidLookup(fmt.Sprintf("lookup column %q: %v", c.Column, err))
			return nil, nil, err
		}
		members[i] = m
	}
	column := lookupColumn(c.Column, expr, typ)
	return column, members, nil
}

// lookupColumn is a lookup column, read as expr, as a field of the type its
// values have: a lookup has no schema, so a comparison takes its type from
// its value, and renders as a field of that type does.
func lookupColumn(name, expr string, typ core.FieldType) *FieldSchema {
	field := &FieldSchema{ExternalName: name, Column: name, Expr: expr, DataType: typ}
	return field
}

// isLookupDecimal reports a stored lookup value (lookupStored) whose Go
// type is a decimal (core.TypeOf): the column it is compared with is read
// as a decimal and compared by value, so a stored "1.50" equals 1.5.
func isLookupDecimal(stored any) bool {
	ok := stored != nil && core.TypeOf(reflect.TypeOf(stored)).Type == core.FieldTypeDecimal
	return ok
}
