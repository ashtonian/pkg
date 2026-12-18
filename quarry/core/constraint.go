package core

import "fmt"

// Declared constraints shared by schema discovery and patch diagnostics
// (patch.ConstraintError); each is also the struct tag that declares it
// (`minlen:"3"`).
const (
	ConstraintEnum     = "enum"
	ConstraintMinLen   = "minlen"
	ConstraintMaxLen   = "maxlen"
	ConstraintMin      = "min"
	ConstraintMax      = "max"
	ConstraintMinItems = "minitems"
	ConstraintMaxItems = "maxitems"
)

// constraintTagKeys are the constraint tags readConstraints reads.
func constraintTagKeys() []string {
	keys := []string{ConstraintEnum, ConstraintMinLen, ConstraintMaxLen, ConstraintMin, ConstraintMax, ConstraintMinItems, ConstraintMaxItems}
	return keys
}

// CheckEnumType refuses an enum tag on a value of info's type: an enum lists
// strings, so it belongs to a string or an array of strings, whose every
// element it holds to the list.
func CheckEnumType(info TypeInfo) error {
	elem := info.Type
	if elem == FieldTypeArray {
		elem = info.Elem
	}
	if elem == FieldTypeString {
		return nil
	}
	err := fmt.Errorf("enum lists strings, so it holds a string or an array of strings, not %s", describeType(info))
	return err
}
