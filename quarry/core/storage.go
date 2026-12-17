package core

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
)

// ErrIntegerBeyondStorage is an integer above math.MaxInt64: a value an
// unsigned Go type holds and no provider stores. Every provider holds an
// integer column's values, and an integer array's elements, as 64-bit
// signed integers: PostgreSQL's bigint at most, SQLite's INTEGER, and the
// rows a provider holds itself (StorageValue). A filter operand, a cursor
// bound, a key or a written value beyond them is refused before any
// statement runs.
var ErrIntegerBeyondStorage = errors.New("integer beyond the 64-bit signed range every provider stores")

// ErrDocumentBeyondStorage is a document, an array or a geo shape whose
// JSON text nests more than 1,000 arrays and objects deep: SQLite's JSON
// functions read none deeper, so the form every provider's rows share
// (StorageValue) holds none. A request's value deeper than
// ParserConfig.MaxDocumentDepth, which Validate holds to the same depth, is
// refused at parse first (E2074).
var ErrDocumentBeyondStorage = errors.New("document nested deeper than SQLite's JSON functions read")

// StoredInteger is ErrIntegerBeyondStorage for v, or any element of v, a
// list, that is an unsigned integer above math.MaxInt64; pointers are
// followed and nil is nil.
func StoredInteger(v any) error {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	kind := rv.Kind()
	switch kind {
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		rvUint := rv.Uint()
		if rvUint > math.MaxInt64 {
			err := fmt.Errorf("%w: %d", ErrIntegerBeyondStorage, rv.Uint())
			return err
		}
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			err := StoredInteger(rv.Index(i).Interface())
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// StorageValue is v, a Go value of a column of type t, as a row stores it:
// the one form every value a row holds is written in. SQLite's dialect
// binds it (filter.SQLiteDialect.MarshalValue), a document or an array in
// the one text of its value, and a provider that holds rows itself stores
// it. It is a driver.Value: nil, int64, float64, bool, []byte, string or
// time.Time.
//
//   - nil and a nil pointer are SQL NULL, as a driver writes them.
//   - A date and a timestamp are their canonical text (StoredScalar): a
//     Valuer read as the value it writes, a timestamp UTC at a fixed width
//     (TimestampLayout), so text order is time order.
//   - A driver.Valuer, unless the column declares JSON storage or is a
//     native array (TypeInfo.NativeArray), is the value it writes, NULL for
//     nil.
//   - A document (json, object), a geo shape (a point a JSONB column
//     holds, filter's geo tag) and an array are their JSON text, a list
//     of timestamps with each element its canonical text. A nil array is
//     NULL, as a driver writes a nil slice to a native array column, where
//     JSON null would be no array a read takes (filter.ColumnValue); a
//     document's nil map or slice is the JSON null encoding/json writes.
//     Text nested more than 1,000 levels is ErrDocumentBeyondStorage.
//   - Anything else is its driver.Value (driver.DefaultParameterConverter):
//     pointers followed, an integer as an int64, a float as a float64, a
//     named string as its string.
//
// An integer, or an integer array's element, above math.MaxInt64 is
// ErrIntegerBeyondStorage.
func StorageValue(t TypeInfo, v any) (driver.Value, error) {
	if v == nil {
		return nil, nil
	}
	if t.Type == FieldTypeInt || t.Type == FieldTypeArray && t.Elem == FieldTypeInt {
		err := StoredInteger(v)
		if err != nil {
			return nil, err
		}
	}
	switch t.Type {
	case FieldTypeDate, FieldTypeTimestamp:
		text, _, err := StoredScalar(t.Type, reflect.Invalid, v)
		return text, err
	}
	_, valuer := v.(driver.Valuer)
	if valuer && !t.SQLType.IsJSON() && !t.NativeArray() {
		storageValue, err := driver.DefaultParameterConverter.ConvertValue(v)
		return storageValue, err
	}
	switch t.Type {
	case FieldTypeJSON, FieldTypeArray, FieldTypeObject, FieldTypeGeo:
		held, err := Deref(v)
		if err != nil || held == nil {
			return nil, err
		}
		if t.Type == FieldTypeArray && nilSlice(held) {
			return nil, nil
		}
		if t.Type == FieldTypeArray && t.Elem == FieldTypeTimestamp {
			v, err = timestampTexts(v)
			if err != nil {
				return nil, err
			}
		}
		text, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if !nestedWithin(text, storedDocumentDepth) {
			err = fmt.Errorf("%w: more than %d levels", ErrDocumentBeyondStorage, storedDocumentDepth)
			return nil, err
		}
		storageValue := string(text)
		return storageValue, nil
	}
	storageValue, err := driver.DefaultParameterConverter.ConvertValue(v)
	return storageValue, err
}

// nestedWithin reports whether text, valid JSON, nests at most limit arrays
// and objects deep.
func nestedWithin(text []byte, limit int) bool {
	depth := 0
	inString := false
	escaped := false
	for _, c := range text {
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '[', '{':
			depth++
			if depth > limit {
				return false
			}
		case ']', '}':
			depth--
		}
	}
	return true
}

// nilSlice reports a nil slice.
func nilSlice(v any) bool {
	rv := reflect.ValueOf(v)
	ok := rv.Kind() == reflect.Slice && rv.IsNil()
	return ok
}

// timestampTexts is a list of timestamps, or a pointer to one, with each
// element its canonical text: json.Marshal writes a time.Time in its own
// offset, and an element reads as a timestamp only in UTC. A value that is
// no list is unchanged.
func timestampTexts(value any) (any, error) {
	list, err := Deref(value)
	if err != nil {
		return nil, err
	}
	items, ok := AnySlice(list)
	if !ok {
		return value, nil
	}
	out := make([]any, len(items))
	for i, item := range items {
		text, _, err := StoredScalar(FieldTypeTimestamp, reflect.Invalid, item)
		if err != nil {
			err = fmt.Errorf("timestamp element %d: %w", i, err)
			return nil, err
		}
		out[i] = text
	}
	return out, nil
}
