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
	fresh := reflect.New(target.Elem().Type())
	err := json.Unmarshal(data, fresh.Interface())
	if err != nil {
		return err
	}
	if requirePresent {
		value := fresh.Elem()
		kind := value.Kind()
		switch kind {
		case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface:
			if value.IsNil() {
				err = fmt.Errorf("JSON document decodes to nil %s; use json.RawMessage to preserve JSON null", value.Type())
				return err
			}
		}
	}
	target.Elem().Set(fresh.Elem())
	return nil
}
