// Package cfgerr builds the errors httpx constructors return for invalid
// configuration.
package cfgerr

import (
	"errors"
	"fmt"
	"reflect"
)

// IsNil reports whether value is nil or an interface holding a nil pointer,
// map, slice, channel, func or interface.
func IsNil(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	kind := reflected.Kind()
	switch kind {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		ok := reflected.IsNil()
		return ok
	default:
		return false
	}
}

// ErrInvalid is the error every invalid option wraps.
var ErrInvalid = errors.New("httpx: invalid configuration")

// Invalid builds an error that matches ErrInvalid.
func Invalid(format string, args ...any) error {
	err := fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
	return err
}
