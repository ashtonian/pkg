package cbor

import (
	"reflect"
	"time"
)

func isTime(t reflect.Type) bool { return t == reflect.TypeFor[time.Time]() }

// roundTime undoes the error of a tag 1 float, which is under a microsecond.
func roundTime(t time.Time) time.Time {
	rounded := t.Round(time.Microsecond)
	if rounded.Location() == time.Local {
		rounded = rounded.UTC()
	}
	return rounded
}

func roundTimes(v reflect.Value) {
	if isTime(v.Type()) {
		if v.CanSet() {
			rounded := roundTime(v.Interface().(time.Time))
			v.Set(reflect.ValueOf(rounded))
		}
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			roundTimes(v.Elem())
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := range v.Len() {
			roundTimes(v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			element := reflect.New(v.Type().Elem()).Elem()
			element.Set(v.MapIndex(key))
			roundTimes(element)
			v.SetMapIndex(key, element)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if field.IsExported() || field.Anonymous {
				roundTimes(v.Field(i))
			}
		}
	}
}
