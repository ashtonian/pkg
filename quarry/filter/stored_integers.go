package filter

import (
	"github.com/ashtonian/pkg/quarry/core"
)

// storesIntegers reports a field whose operands compare with an integer
// column's values or an integer array column's elements, which every
// provider stores as 64-bit signed integers (core.ErrIntegerBeyondStorage);
// a relation's condition on its target's integer key is a node on such a
// field. A document member's number is no such value: a path compares as
// the dialect reads the member.
func storesIntegers(f *FieldSchema) bool {
	if f == nil || f.Path != nil {
		return false
	}
	ok := f.DataType == core.FieldTypeInt || f.DataType == core.FieldTypeArray && f.Elem == core.FieldTypeInt
	return ok
}

// storedIntegers is E2073, the request's, for an operand of field above
// int64, alone or in a set (core.StoredInteger): no row holds it, and a
// database would refuse its parameter as out of range only once the
// statement runs.
func storedIntegers(field *FieldSchema, value any) error {
	if !storesIntegers(field) {
		return nil
	}
	err := core.StoredInteger(value)
	if err != nil {
		err = valueMismatch(field, err)
		return err
	}
	return nil
}

// CheckStoredOperand refuses what a SQL dialect's Condition and key sets
// refuse of n's own operand, not its children's: an integer column's
// operand, or a key set's key, above the 64-bit signed integers every
// provider stores, E2073 (core.ErrIntegerBeyondStorage). A provider that
// evaluates filters outside SQL checks each node with it, so it refuses
// the filters SQL does.
func CheckStoredOperand(n *FilterNode) error {
	if n == nil {
		return nil
	}
	if n.Keys != nil {
		for i, f := range n.Keys.Fields {
			for _, key := range n.Keys.Keys {
				if i >= len(key) {
					break
				}
				err := storedIntegers(f, key[i])
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	switch n.Op {
	case OpNull, OpNotNull, OpSome, OpNone:
		// No operand, or a condition on the elements, which is a node of
		// its own.
		return nil
	}
	err := storedIntegers(n.Field, n.Value)
	return err
}
