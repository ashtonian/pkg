// Package jsonvalue decodes JSON into fresh values before replacing a destination.
package jsonvalue

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// UnmarshalFresh replaces the pointed-to value only after decoding into a fresh
// value succeeds. Reused maps retain no old members, and errors leave v intact.
// Custom unmarshal methods receive zero-valued receivers; their external side
// effects are outside this replacement guarantee. Callers synchronize access to v.
// A pointed-to value already zero is decoded in place, which gives the same
// value without allocating a fresh one, and set back to zero on failure.
func UnmarshalFresh(data []byte, v any) error {
	err := unmarshalFresh(data, v, false)
	return err
}

// UnmarshalPresent is UnmarshalFresh for a document that must retain a non-nil
// Go representation. It rejects nil maps, slices, pointers and interfaces without
// replacing v. Use json.RawMessage to retain JSON null as a present document.
func UnmarshalPresent(data []byte, v any) error {
	err := unmarshalFresh(data, v, true)
	return err
}

func unmarshalFresh(data []byte, v any, requirePresent bool) error {
	target := reflect.ValueOf(v)
	matched := !target.IsValid() || target.Kind() != reflect.Pointer || target.IsNil()
	if matched {
		err := &json.InvalidUnmarshalError{Type: reflect.TypeOf(v)}
		return err
	}
	dest := target.Elem()
	if dest.IsZero() {
		err := unmarshalZero(data, v, dest, requirePresent)
		return err
	}
	fresh := reflect.New(dest.Type())
	err := json.Unmarshal(data, fresh.Interface())
	if err != nil {
		return err
	}
	if requirePresent {
		err = checkPresent(fresh.Elem())
		if err != nil {
			return err
		}
	}
	dest.Set(fresh.Elem())
	return nil
}

// unmarshalZero decodes into dest, v's pointed-to value, in place: dest
// holds its type's zero value, as a fresh value does, so decoding into it
// gives the value decoding into a fresh one would, without allocating one.
// A failure sets dest back to zero, leaving v as it was.
func unmarshalZero(data []byte, v any, dest reflect.Value, requirePresent bool) error {
	err := json.Unmarshal(data, v)
	if err == nil && requirePresent {
		err = checkPresent(dest)
	}
	if err != nil {
		dest.SetZero()
		return err
	}
	return nil
}

// checkPresent refuses a decoded nil map, slice, pointer or interface.
func checkPresent(value reflect.Value) error {
	kind := value.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			err := fmt.Errorf("JSON document decodes to nil %s; use json.RawMessage to preserve JSON null", value.Type())
			return err
		}
	}
	return nil
}
