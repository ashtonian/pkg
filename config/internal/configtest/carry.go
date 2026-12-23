package configtest

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// AssertCarried fails t unless convert, which copies one struct into another
// or into its public form, carries every field: each field of the result
// holds what the field of the same name held, for a value with every field
// set. A field added to the result's type and not to convert fails it.
func AssertCarried[From, To any](t *testing.T, convert func(From) To) {
	t.Helper()
	var from From
	want := reflect.ValueOf(&from).Elem()
	set := 0
	fill(t, want, &set)
	got := reflect.ValueOf(convert(from))
	for i := range got.NumField() {
		name := got.Type().Field(i).Name
		source := want.FieldByName(name)
		require.True(t, source.IsValid(), "%s has no field %s to carry", want.Type(), name)
		carried := source.Convert(got.Field(i).Type())
		assert.Equal(t, carried.Interface(), got.Field(i).Interface(), name)
	}
}

// fill sets v, and every field beneath it, to a value that is not its zero
// value; set counts them, so that no two texts or numbers are alike.
func fill(t *testing.T, v reflect.Value, set *int) {
	t.Helper()
	*set++
	kind := v.Kind()
	switch kind {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int:
		v.SetInt(int64(*set))
	case reflect.String:
		text := fmt.Sprintf("text %d", *set)
		v.SetString(text)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0), set)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i), set)
		}
	case reflect.Interface:
		require.Equal(t, reflect.TypeFor[reflect.Type](), v.Type(), "fill knows no value for this interface")
		v.Set(reflect.ValueOf(reflect.TypeFor[int]()))
	default:
		require.Failf(t, "fill knows no value for this kind", "%s", v.Type())
	}
}
