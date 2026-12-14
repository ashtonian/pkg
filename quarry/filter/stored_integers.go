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
