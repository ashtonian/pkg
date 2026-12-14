package filter

// CompiledFilter is a filter compiled to evaluate many rows (CompileFilter):
// Evaluate's truth on every row, with each operand, set and key set read
// once, as the core.Scalars the values it meets are read as, so a row is
// decided by its own values alone, without boxing them. The zero
// CompiledFilter selects every row. A CompiledFilter is safe for concurrent
// use.
type CompiledFilter struct {
	plan plan
}

// maxKeySetColumns is the most columns of a key a plan indexes; a key set
// of more is compiled as its expansion (KeySet.expand).
const maxKeySetColumns = 8

// CompileFilter compiles root, nil for the filter that selects every row,
// refusing it as the SQL builders refuse it, with the same error: a nil
// node, a logical node of no children, a `$not` of other than one, a
// condition of no field, a `$some` / `$none` on a field of no elements, an
// operator its field's type does not define, an operand its operator does
// not take ($in's list, a text match's string, a LIKE pattern,
// `$has_key`'s key), a key set of no table, columns or keys, and an
// element path's condition naming another field. A refused filter is
// refused whatever rows it would read: a refused condition under a sibling
// that decides every row, and a filter over no rows, are refused too. An
// operand its field's type does not hold is refused as well, where SQL
// would fail as the statement runs, and so is a relation predicate, which
// only SQL evaluates (ErrRelationUnresolvable).
func CompileFilter(root *FilterNode) (CompiledFilter, error) {
	if root == nil {
		return CompiledFilter{}, nil
	}
	c := compiler{plan: make(plan, 0, countNodes(root))}
	err := c.compile(root, scope{})
	if err != nil {
		return CompiledFilter{}, err
	}
	compiled := CompiledFilter(c)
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
