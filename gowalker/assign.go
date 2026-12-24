package gowalker

import (
	"errors"
	"math"
	"math/big"
	"reflect"
)

var errUntypedNil = errors.New("the input is an untyped nil")

// assignment prepares input for a location of type target. When it refuses,
// kind is the sentinel that classifies the failure and cause names the input's
// type, never its value, which can be a secret.
func assignment(input reflect.Value, target reflect.Type, checked bool) (prepared reflect.Value, kind, cause error) {
	if !input.IsValid() {
		return reflect.Value{}, ErrType, errUntypedNil
	}
	if !input.CanInterface() {
		return reflect.Value{}, ErrAccess, nil
	}
	inputType := input.Type()
	if inputType.AssignableTo(target) {
		return input, nil, nil
	}
	converted, exact := convertNumber(input, target)
	if checked && exact {
		return converted, nil, nil
	}
	refused := "the input is " + TypeText(inputType)
	if checked {
		cause = errors.New(refused)
		return reflect.Value{}, ErrConversion, cause
	}
	if exact {
		refused += "; WithCheckedNumbers allows exact numeric conversion"
	}
	cause = errors.New(refused)
	return reflect.Value{}, ErrType, cause
}

// convertNumber converts a number to target, and reports whether target is
// numeric and holds exactly the same value.
func convertNumber(input reflect.Value, target reflect.Type) (reflect.Value, bool) {
	matched := !numeric(input.Kind()) || !numeric(target.Kind()) || !input.Type().ConvertibleTo(target)
	if matched {
		return reflect.Value{}, false
	}
	before, ok := exactNumber(input)
	if !ok {
		return reflect.Value{}, false
	}
	// Numeric conversions are defined even when they overflow or round. Compare
	// exact values before accepting the prepared result; round trips through a
	// float64 would lose information for large integers.
	converted := input.Convert(target)
	after, ok := exactNumber(converted)
	matched = !ok || before.real.Cmp(after.real) != 0 || before.imag.Cmp(after.imag) != 0 || before.realNegativeZero != after.realNegativeZero || before.imagNegativeZero != after.imagNegativeZero
	if matched {
		return reflect.Value{}, false
	}
	return converted, true
}

func numeric(kind reflect.Kind) bool {
	ok := kind >= reflect.Int && kind <= reflect.Complex128
	return ok
}

type number struct {
	real, imag                         *big.Rat
	realNegativeZero, imagNegativeZero bool
}

func exactNumber(v reflect.Value) (number, bool) {
	n := number{real: new(big.Rat), imag: new(big.Rat)}
	kind := v.Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n.real.SetInt64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n.real.SetInt(new(big.Int).SetUint64(v.Uint()))
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		setFloat64 := n.real.SetFloat64(f)
		if setFloat64 == nil {
			return number{}, false
		}
		n.realNegativeZero = f == 0 && math.Signbit(f)
	case reflect.Complex64, reflect.Complex128:
		c := v.Complex()
		matched := n.real.SetFloat64(real(c)) == nil || n.imag.SetFloat64(imag(c)) == nil
		if matched {
			return number{}, false
		}
		n.realNegativeZero = real(c) == 0 && math.Signbit(real(c))
		n.imagNegativeZero = imag(c) == 0 && math.Signbit(imag(c))
	default:
		return number{}, false
	}
	return n, true
}
