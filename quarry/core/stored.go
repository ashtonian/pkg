package core

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/ashtonian/pkg/gowalker"
)

// maxValuerDepth bounds how many Valuers StoredValue reads in a chain, each
// returning the next, so a Valuer that returns itself cannot loop.
const maxValuerDepth = 8

// maxDerefDepth bounds how many pointers and interfaces Deref follows, so
// one that holds itself (p := new(any); *p = p) cannot loop.
const maxDerefDepth = 32

// Deref follows pointers and interfaces to the value they hold; it is nil
// for a nil value, pointer or interface. More than maxDerefDepth of them
// in a chain is an error.
func Deref(v any) (any, error) {
	if heldAsIs(v) {
		return v, nil
	}
	rv := reflect.ValueOf(v)
	for depth := 0; rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface; depth++ {
		if rv.IsNil() {
			return nil, nil
		}
		if depth == maxDerefDepth {
			err := fmt.Errorf("dereferencing %s: more than %d pointers and interfaces", gowalker.TypeText(reflect.TypeOf(v)), maxDerefDepth)
			return nil, err
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil, nil
	}
	deref := rv.Interface()
	return deref, nil
}

// StoredValue is the value the database holds for v, as a driver binds it:
// v followed through pointers and interfaces (Deref), then read through its
// driver.Valuer, again while the result is a Valuer, a pointer-receiver
// Valuer included. null reports SQL NULL: a nil value, pointer or
// interface, or a Valuer whose value is nil. A Valuer that fails is an
// error.
//
// A value of a type TypeOf classifies by the type itself — time.Time, a
// UUID type (IsUUIDType), a decimal type (IsDecimalType), Date, LocalTime,
// Interval, Inet, CIDR and MACAddr — is kept as it is. Where such a type
// has a Valuer, it writes the canonical text NormalizeScalar gives the
// value, so keeping the type loses nothing, and the value still compares
// as its type: a decimal by value, a UUID as a UUID. Every other Valuer
// (sql.NullString, an application's own codec) stands for the value it
// returns. Cursors, facets, memberships and relation keys read stored
// values through this one rule.
func StoredValue(v any) (value any, null bool, err error) {
	if heldAsIs(v) {
		return v, false, nil
	}
	for depth := 0; ; depth++ {
		v, err = Deref(v)
		if err != nil {
			return nil, false, err
		}
		if v == nil {
			return nil, true, nil
		}
		typeOf := reflect.TypeOf(v)
		if typedScalar(typeOf) {
			return v, false, nil
		}
		valuer, ok := valuerOf(v)
		if !ok {
			return v, false, nil
		}
		if depth == maxValuerDepth {
			err = fmt.Errorf("reading the value of %s: more than %d Valuers in a chain", gowalker.TypeText(reflect.TypeOf(v)), maxValuerDepth)
			return nil, false, err
		}
		next, err := valuer.Value()
		if err != nil {
			err = fmt.Errorf("reading the value of %s: %w", gowalker.TypeText(reflect.TypeOf(v)), err)
			return nil, false, err
		}
		v = next
	}
}

// heldAsIs reports a value Deref and StoredValue return unchanged: one of
// a builtin scalar type, which has no methods, or of json.Number,
// time.Time or one of core's value types, none of them a pointer and each
// kept as it is (typedScalar). Every comparison and normalization reads its
// values through them, and reflecting on the scalar it is almost always
// handed costs more than the comparison itself.
func heldAsIs(v any) bool {
	switch v.(type) {
	case string, bool, []byte,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64,
		json.Number, time.Time, Date, LocalTime, Interval, Inet, CIDR, MACAddr:
		return true
	}
	return false
}

// typedScalar reports a type TypeOf classifies by the type itself rather
// than by its kind: one whose canonical form quarry defines.
func typedScalar(t reflect.Type) bool {
	_, ok := valueTypes[t]
	if ok {
		return true
	}
	matched := t == timeType || IsUUIDType(t) || IsDecimalType(t)
	return matched
}

// valuerOf is v's driver.Valuer, its pointer's for a pointer-receiver
// method: a value read from a row need not be addressable, so it is given
// a copy rather than losing its pointer methods.
func valuerOf(v any) (driver.Valuer, bool) {
	valuer, ok := v.(driver.Valuer)
	if ok {
		return valuer, true
	}
	rv := reflect.ValueOf(v)
	pointerTo := reflect.PointerTo(rv.Type())
	typeFor := reflect.TypeFor[driver.Valuer]()
	if !pointerTo.Implements(typeFor) {
		return nil, false
	}
	valuer, ok = addressable(rv).Interface().(driver.Valuer)
	return valuer, ok
}
