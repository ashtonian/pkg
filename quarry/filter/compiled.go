package filter

import "errors"

// CompiledFilter is a filter compiled to evaluate many rows (CompileFilter):
// Evaluate's truth on every row, with each operand, set and key set read
// once, as the core.Scalars the values it meets are read as, so a row is
// decided by its own values alone, without boxing them or looking a column
// up by name in a row read by position (CompileFilterAt). The zero
// CompiledFilter selects every row. A CompiledFilter is safe for
// concurrent use.
type CompiledFilter struct {
	plan plan
	// positioned reports a plan that reads a PositionRow (CompileFilterAt).
	positioned bool
}

// ColumnPositions is where a PositionRow holds the column a filter reads:
// at, its position, and ok false for a column the row does not hold.
type ColumnPositions func(column ColumnRef) (at int, ok bool)

// PositionRow is a row stored by position: the Go value it holds at
// position i, as a ColumnRow holds the column at i.
type PositionRow func(i int) any

// maxKeySetColumns is the most columns of a key a plan indexes; a key set
// of more is compiled as its expansion (KeySet.expand).
const maxKeySetColumns = 8

// CompileFilter compiles root, nil for the filter that selects every row,
// refusing it as the SQL builders refuse it, with the same error: a nil
// node, a logical node of no children, a `$not` of other than one, a
// condition of no field, an unresolved relation, a `$some` / `$none` on a
// field of no elements, an operator its field's type does not define, an
// operand its operator does not take ($in's list, a text match's string, a
// LIKE pattern, `$has_key`'s key), a key set of no table, columns or keys,
// and an element path's condition naming another field. A refused filter
// is refused whatever rows it would read: a refused condition under a
// sibling that decides every row, and a filter over no rows, are refused
// too. An operand its field's type does not hold is refused as well,
// where SQL would fail as the statement runs.
func CompileFilter(root *FilterNode) (CompiledFilter, error) {
	compiledFilter, err := compileFilter(root, nil)
	return compiledFilter, err
}

// CompileFilterAt is CompileFilter for rows read by position
// (EvaluateAt): positions finds the column of every field the filter
// reads in a row, and a column it does not find refuses the filter, with
// the error a ColumnRow's missing column gives.
func CompileFilterAt(root *FilterNode, positions ColumnPositions) (CompiledFilter, error) {
	if positions == nil {
		err := errors.New("filter: compiling a filter by position: no column positions")
		return CompiledFilter{}, err
	}
	compileFilterAt, err := compileFilter(root, positions)
	return compileFilterAt, err
}

func compileFilter(root *FilterNode, positions ColumnPositions) (CompiledFilter, error) {
	compiledFilter, err := compilePlan(root, compiler{positions: positions})
	return compiledFilter, err
}

// compilePlan compiles root with c, a compiler holding no plan yet.
func compilePlan(root *FilterNode, c compiler) (CompiledFilter, error) {
	compiled := CompiledFilter{positioned: c.positions != nil}
	if root == nil {
		return compiled, nil
	}
	c.plan = make(plan, 0, countNodes(root))
	err := c.compile(root, scope{})
	if err != nil {
		return CompiledFilter{}, err
	}
	compiled.plan = c.plan
	return compiled, nil
}

// Evaluate is the filter's truth on row, as Evaluate gives it. A ColumnRow
// is read as its columns hold their values; any other Row in its domain.
func (c CompiledFilter) Evaluate(row Row) (Truth, error) {
	if len(c.plan) == 0 {
		return True, nil
	}
	fr := frame{row: row}
	cols, stored := row.(ColumnRow)
	if stored {
		fr = frame{cols: cols}
	}
	truth, err := c.plan.truth(0, &fr)
	return truth, err
}

// EvaluateAt is the filter's truth on row, a row read by position, for a
// filter compiled by position (CompileFilterAt): each column at the
// position the filter found it.
func (c CompiledFilter) EvaluateAt(row PositionRow) (Truth, error) {
	if len(c.plan) == 0 {
		return True, nil
	}
	if !c.positioned {
		err := errors.New("filter: evaluating a row by position: the filter was compiled without column positions (CompileFilterAt)")
		return False, err
	}
	fr := frame{at: row}
	evaluateAt, err := c.plan.truth(0, &fr)
	return evaluateAt, err
}
