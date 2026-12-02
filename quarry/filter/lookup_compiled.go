package filter

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// ColumnTypes reports the type a store declares a column of a lookup's
// table as, and false for a column the table does not hold.
type ColumnTypes func(column ColumnRef) (t core.TypeInfo, ok bool)

// CompileLookup compiles the rows of l.Table that l selects — those both
// l.Where and l.Filter select — into a CompiledFilter: a row l selects is
// one the filter evaluates True on (Evaluate, a ColumnRow of the table's
// columns). Each condition of l.Where compares its column as SQL compares
// a column with a bound value, as the column's type: the type the
// condition gives it (LookupCond.Types), or the type the store declares
// (types). A column the store declares no type for (the zero TypeInfo), a
// pair table's tenant column whose owner and target declare none, compares
// as the scalar each value is, a number, a text or a boolean, as the store
// keys it (core.CompareCanonical of no type): a value stored in another
// spelling than the lookup's, a UUID's upper case, is another value there,
// where MatchLookupRow reads both in the lookup value's Go type. Its values
// are read once, and a set or a key set indexed once, so a row is decided
// by its own values alone. A comparison with a NULL
// column or value selects nothing, as in SQL; with no negation in a
// condition, a row it leaves unknown is a row it does not select.
//
// A condition is refused here, before any row is read, with
// ErrPolicyInvalid where MatchLookupRow fails on every row: a column the
// table does not hold, a member of an unanswered lookup
// (ResolveMemberships answers it), a key of another width than its
// columns, and an unknown operator. A value its column's type cannot read
// is refused too, where SQL would fail binding it, and l.Filter is refused
// as CompileFilter refuses it.
func CompileLookup(l *Lookup, types ColumnTypes) (CompiledFilter, error) {
	compiledFilter, err := compileLookup(l, nil, types)
	return compiledFilter, err
}

// CompileLookupAt is CompileLookup for rows read by position (EvaluateAt),
// as CompileFilterAt is CompileFilter's.
func CompileLookupAt(l *Lookup, positions ColumnPositions, types ColumnTypes) (CompiledFilter, error) {
	if positions == nil {
		err := errors.New("filter: compiling a lookup by position: no column positions")
		return CompiledFilter{}, err
	}
	compileLookupAt, err := compileLookup(l, positions, types)
	return compileLookupAt, err
}

func compileLookup(l *Lookup, positions ColumnPositions, types ColumnTypes) (CompiledFilter, error) {
	if l == nil {
		err := errors.New("filter: compiling a lookup: no lookup")
		return CompiledFilter{}, err
	}
	if types == nil {
		err := fmt.Errorf("filter: compiling a lookup of %q: no column types", l.Table)
		return CompiledFilter{}, err
	}
	where, err := lookupNode(l.Table, l.Where, types)
	if err != nil {
		return CompiledFilter{}, err
	}
	var filtered *FilterNode
	matched := l.Filter != nil && l.Filter.AST() != nil
	if matched {
		filtered = l.Filter.AST().Root
	}
	root := where
	switch {
	case where == nil:
		root = filtered
	case filtered != nil:
		root = &FilterNode{Op: OpAnd, Children: []*FilterNode{where, filtered}}
	}
	compiledFilter, err := compilePlan(root, compiler{positions: positions, untyped: true})
	return compiledFilter, err
}

// lookupNode is cond, a condition on table's rows, as the filter node that
// selects the rows it selects; nil for a nil cond, which selects every
// row.
func lookupNode(table string, cond *LookupCond, types ColumnTypes) (*FilterNode, error) {
	if cond == nil {
		return nil, nil
	}
	switch {
	case len(cond.And) > 0:
		group, err := lookupGroup(OpAnd, table, cond.And, types)
		return group, err
	case len(cond.Or) > 0:
		group, err := lookupGroup(OpOr, table, cond.Or, types)
		return group, err
	}
	switch cond.Op {
	case LookupOpEq, LookupOpIn, LookupOpNull, LookupOpNotNull:
	case LookupOpKeyIn:
		inNode, err := keyInNode(table, cond, types)
		return inNode, err
	case LookupOpMember:
		err := invalidLookup(fmt.Sprintf("lookup column %q is a member of an unanswered lookup; ResolveMemberships answers it", cond.Column))
		return nil, err
	case LookupOpKeyMember:
		err := invalidLookup(fmt.Sprintf("lookup key (%s) is a member of an unanswered lookup; ResolveMemberships answers it", strings.Join(cond.Columns, ", ")))
		return nil, err
	default:
		err := invalidLookup(fmt.Sprintf("lookup column %q has unknown operator %q", cond.Column, cond.Op))
		return nil, err
	}
	f, err := lookupField(table, cond, 0, cond.Column, types)
	if err != nil {
		return nil, err
	}
	n := &FilterNode{Field: f}
	switch cond.Op {
	case LookupOpEq:
		n.Op, n.Value = OpEq, cond.Value
	case LookupOpIn:
		n.Op, n.Value = OpIn, valueList(cond.Values)
	case LookupOpNull:
		n.Op = OpNull
	case LookupOpNotNull:
		n.Op = OpNotNull
	}
	return n, nil
}

// lookupGroup is the AND or OR (op) of conds. A nil condition selects every
// row: an AND leaves it out, and an OR holding one selects every row.
func lookupGroup(op FilterOperator, table string, conds []*LookupCond, types ColumnTypes) (*FilterNode, error) {
	n := &FilterNode{Op: op, Children: make([]*FilterNode, 0, len(conds))}
	every := false
	for _, cond := range conds {
		child, err := lookupNode(table, cond, types)
		if err != nil {
			return nil, err
		}
		if child == nil {
			every = true
			continue
		}
		n.Children = append(n.Children, child)
	}
	if len(n.Children) == 0 || op == OpOr && every {
		return nil, nil
	}
	return n, nil
}

// keyInNode is a WhereKeyIn: an `$in` of its one column's values, or a key
// set of several columns, each key a value per column; no keys select no
// row.
func keyInNode(table string, cond *LookupCond, types ColumnTypes) (*FilterNode, error) {
	if len(cond.Columns) == 0 {
		err := invalidLookup("lookup key has no columns")
		return nil, err
	}
	fields := make([]*FieldSchema, len(cond.Columns))
	for i, column := range cond.Columns {
		f, err := lookupField(table, cond, i, column, types)
		if err != nil {
			return nil, err
		}
		fields[i] = f
	}
	for _, k := range cond.Keys {
		if len(k) != len(fields) {
			err := invalidLookup(fmt.Sprintf("lookup key (%s) has a key of %d values", strings.Join(cond.Columns, ", "), len(k)))
			return nil, err
		}
	}
	n := &FilterNode{Op: OpKeyIn, Keys: &KeySet{Table: table, Fields: fields, Keys: cond.Keys}}
	if len(fields) == 1 || len(cond.Keys) == 0 {
		values := make([]any, len(cond.Keys))
		for i, k := range cond.Keys {
			values[i] = k[0]
		}
		n = &FilterNode{Op: OpIn, Field: fields[0], Value: values}
	}
	return n, nil
}

// lookupField is the field a condition compares column of table as, the
// i-th column it compares: typed as the condition types it
// (LookupCond.Types), or as the store declares the column.
func lookupField(table string, cond *LookupCond, i int, column string, types ColumnTypes) (*FieldSchema, error) {
	declared, ok := types(ColumnRef{Table: table, Column: column})
	if !ok {
		err := invalidLookup(fmt.Sprintf("lookup row has no column %q", column))
		return nil, err
	}
	t := declared
	if i < len(cond.Types) && cond.Types[i] != (core.TypeInfo{}) {
		t = cond.Types[i]
	}
	f := &FieldSchema{ExternalName: column, Table: table, Column: column, DataType: t.Type, NumberKind: t.NumberKind, Elem: t.Elem}
	return f, nil
}

// valueList is an `$in`'s values, never nil, so no values are an empty set
// rather than a NULL operand.
func valueList(values []any) []any {
	if values == nil {
		return []any{}
	}
	return values
}
