package schema

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config/internal/decode"
)

// checkedScalar converts a number or a bool bound for a number, a bool or a
// time.Duration of another type, and refuses one the target cannot hold and
// one bound for a string, with a *ScalarError. mapstructure converts between
// them unchecked: it keeps the low bits of an integer too wide, drops a
// fraction, reads a bare number as nanoseconds and true as 1, and writes
// 1.10 as "1.1". Text is left to the decoder, which checks it as it parses
// it, and a target that reads its own input (mapstructure.Unmarshaler) is
// handed what the source holds.
func checkedScalar(from, to reflect.Value) (any, error) {
	v := from
	isPointer := v.Kind() == reflect.Pointer
	if isPointer {
		v = v.Elem()
	}
	target := to.Type()
	unchecked := !scalarKind(v.Kind()) || !takesScalar(target, v.Kind()) || v.Type() == target || decodesInput(target)
	if unchecked {
		data := from.Interface()
		return data, nil
	}
	mismatch := kindMismatch(v.Kind(), target)
	if mismatch != "" {
		err := newScalarError(v, target, mismatch)
		err.ofKind = true
		return nil, err
	}
	converted := v.Convert(target)
	loss := numberLoss(v, converted)
	if loss != "" {
		err := newScalarError(v, target, loss)
		return nil, err
	}
	data := converted.Interface()
	return data, nil
}

// scalarKind reports a number or a bool.
func scalarKind(k reflect.Kind) bool {
	ok := k == reflect.Bool || decode.IsNumber(k)
	return ok
}

// takesScalar reports a target checkedScalar judges a scalar of kind k for:
// a number, a bool or a string. A number bound for a json.Number is the
// decoder's to write as text: that string holds numbers.
func takesScalar(target reflect.Type, k reflect.Kind) bool {
	holdsNumberText := target == reflect.TypeFor[json.Number]()
	if holdsNumberText {
		isBool := k == reflect.Bool
		return isBool
	}
	ok := scalarKind(target.Kind()) || target.Kind() == reflect.String
	return ok
}

// kindMismatch is why target holds no scalar of kind k, or "" when it holds
// some.
func kindMismatch(k reflect.Kind, target reflect.Type) string {
	isBool := k == reflect.Bool
	wantsBool := target.Kind() == reflect.Bool
	wantsText := target.Kind() == reflect.String && target != reflect.TypeFor[json.Number]()
	switch {
	case wantsText && isBool:
		return "is a bool, not a string; quote it"
	case wantsText:
		return "is a number, not a string; quote it"
	case target == decode.DurationType && isBool:
		return "is a bool, not a duration"
	case target == decode.DurationType:
		return `has no unit; write a duration with one, such as "30s"`
	case isBool && !wantsBool:
		return "is a bool, not a number"
	case !isBool && wantsBool:
		return "is a number, not a bool; write true or false"
	}
	return ""
}

// numberLoss is what the scalar v lost in its conversion to converted, or ""
// when it lost nothing, as a bool never does. A number its target cannot
// hold converts to some other number, so comparing the two finds every loss.
// Rounding between floats is not one: 0.1 has no exact float32.
func numberLoss(v, converted reflect.Value) string {
	fromFloat, toFloat := v.CanFloat(), converted.CanFloat()
	switch {
	case v.Kind() == reflect.Bool:
		return ""
	case fromFloat && toFloat:
		overflowed := math.IsInf(converted.Float(), 0) && !math.IsInf(v.Float(), 0)
		if overflowed {
			return "is out of range"
		}
		return ""
	case fromFloat && v.Float() != math.Trunc(v.Float()): // NaN included
		return "is not a whole number"
	case exactNumber(v).Cmp(exactNumber(converted)) == 0:
		return ""
	case toFloat:
		return "cannot be held exactly"
	}
	return "is out of range"
}

// exactNumber is the number v holds, unrounded; v is not NaN.
func exactNumber(v reflect.Value) *big.Float {
	n := new(big.Float)
	switch {
	case v.CanInt():
		n.SetInt64(v.Int())
	case v.CanUint():
		n.SetUint64(v.Uint())
	default:
		n.SetFloat64(v.Float())
	}
	return n
}

// ScalarError is a number or bool its target cannot hold. Its text quotes
// the value; Withheld is the text for a value that must not be shown.
type ScalarError struct {
	target reflect.Type
	value  string
	reason string // completes a sentence about the value
	ofKind bool   // reason holds for every value of the value's kind
}

func newScalarError(v reflect.Value, target reflect.Type, reason string) *ScalarError {
	value, _ := kindText(v.Type())(v) // writing a number or a bool never fails
	e := &ScalarError{target: target, value: value, reason: reason}
	return e
}

func (e *ScalarError) Error() string {
	msg := fmt.Sprintf("does not decode into %s: %s %s", gowalker.TypeText(e.target), e.value, e.reason)
	return msg
}

// Withheld is the error's text without the value. ok is false when the
// reason depends on the value, and so tells something of it.
func (e *ScalarError) Withheld() (text string, ok bool) {
	if !e.ofKind {
		return "", false
	}
	text = fmt.Sprintf("does not decode into %s: it %s", gowalker.TypeText(e.target), e.reason)
	return text, true
}
