//go:build unit

package core_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

func boundsOf(t *testing.T, goType reflect.Type, tag string) (core.Bounds, error) {
	t.Helper()
	typ := reflect.StructOf([]reflect.StructField{{Name: "V", Type: goType, Tag: reflect.StructTag(`json:"v" ` + tag)}})
	walk, err := core.StructFieldsOf(typ, "json", "db")
	if err != nil {
		return core.Bounds{}, err
	}
	bounds := slices.Collect(walk.Fields())[0].Bounds()
	return bounds, nil
}

func TestBounds_ReadFromTags(t *testing.T) {
	tests := []struct {
		name string
		tag  string
		want core.Bounds
	}{
		{name: "none", tag: ``, want: core.Bounds{}},
		{name: "lengths", tag: `minlen:"3" maxlen:"3"`, want: core.Bounds{MinLen: new(3), MaxLen: new(3)}},
		{name: "an empty string's length", tag: `maxlen:"0"`, want: core.Bounds{MaxLen: new(0)}},
		{name: "integers", tag: `min:"-5" max:"10"`, want: core.Bounds{Min: "-5", Max: "10"}},
		{name: "decimals as canonical text", tag: `min:"0.010" max:"1.5e2"`, want: core.Bounds{Min: "0.01", Max: "150"}},
		{name: "equal bounds", tag: `min:"2" max:"2.0"`, want: core.Bounds{Min: "2", Max: "2"}},
		{name: "element counts", tag: `minitems:"1" maxitems:"8"`, want: core.Bounds{MinItems: new(1), MaxItems: new(8)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := boundsOf(t, reflect.TypeFor[string](), tt.tag)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.tag == "", got.IsZero())
		})
	}
}

// A malformed or contradictory bound fails the walk, whatever the field's
// capabilities, instead of bounding nothing.
func TestBounds_RefuseMalformedTags(t *testing.T) {
	tests := map[string]struct{ tag, want string }{
		"negative length":         {`maxlen:"-1"`, `maxlen "-1" is not a non-negative integer`},
		"fractional length":       {`minlen:"1.5"`, `minlen "1.5" is not a non-negative integer`},
		"empty length":            {`maxlen:""`, `maxlen "" is not a non-negative integer`},
		"minlen above maxlen":     {`minlen:"4" maxlen:"3"`, `minlen 4 exceeds maxlen 3`},
		"not a number":            {`min:"ten"`, `min: "ten" is not a decimal number`},
		"hexadecimal":             {`max:"0x10"`, `max: "0x10" is not a decimal number`},
		"min above max":           {`min:"10.5" max:"10.25"`, `min 10.5 exceeds max 10.25`},
		"negative min above max":  {`min:"-1" max:"-2"`, `min -1 exceeds max -2`},
		"negative element count":  {`minitems:"-1"`, `minitems "-1" is not a non-negative integer`},
		"minitems above maxitems": {`minitems:"3" maxitems:"2"`, `minitems 3 exceeds maxitems 2`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := boundsOf(t, reflect.TypeFor[int](), tt.tag)
			require.Error(t, err)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// A field's bounds are held to the type its column holds it as, and its
// element counts to a list: an array column, or a list of any element its
// document column holds as a JSON array.
func TestBounds_CheckTheFieldType(t *testing.T) {
	length := core.Bounds{MaxLen: new(3)}
	number := core.Bounds{Max: "3"}
	items := core.Bounds{MinItems: new(1)}
	type line struct{ SKU string }
	jsonb := core.TypeInfo{Type: core.FieldTypeJSON, SQLType: core.SQLJSONB}
	tests := []struct {
		name   string
		bounds core.Bounds
		info   core.TypeInfo
		typ    reflect.Type
		want   string
	}{
		{name: "length on a string", bounds: length, info: core.TypeInfo{Type: core.FieldTypeString}, typ: reflect.TypeFor[string]()},
		{name: "length on strings", bounds: length, info: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString}, typ: reflect.TypeFor[[]string]()},
		{name: "number on an int", bounds: number, info: core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int32}, typ: reflect.TypeFor[int32]()},
		{name: "number on a float", bounds: number, info: core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}, typ: reflect.TypeFor[float64]()},
		{name: "number on a decimal", bounds: number, info: core.TypeInfo{Type: core.FieldTypeDecimal}, typ: reflect.TypeFor[decimal.Decimal]()},
		{name: "number on ints", bounds: number, info: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Int16}, typ: reflect.TypeFor[[]int16]()},
		{name: "length on an int", bounds: length, info: core.TypeInfo{Type: core.FieldTypeInt}, typ: reflect.TypeFor[int](), want: "minlen and maxlen bound strings and arrays of strings, not int"},
		{name: "length on a document", bounds: length, info: core.TypeInfo{Type: core.FieldTypeJSON}, typ: reflect.TypeFor[map[string]any](), want: "not json"},
		{name: "number on a string", bounds: number, info: core.TypeInfo{Type: core.FieldTypeString}, typ: reflect.TypeFor[string](), want: "min and max bound numbers and arrays of numbers, not string"},
		{name: "number on uuids", bounds: number, info: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeUUID}, typ: reflect.TypeFor[[][16]byte](), want: "not an array of uuid"},
		{name: "element count on uuids", bounds: items, info: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeUUID}, typ: reflect.TypeFor[[][16]byte]()},
		{name: "element count on a list of structs", bounds: items, info: core.TypeInfo{Type: core.FieldTypeJSON}, typ: reflect.TypeFor[[]line]()},
		{name: "element count on a list of decimals", bounds: items, info: core.TypeInfo{Type: core.FieldTypeJSON}, typ: reflect.TypeFor[[]decimal.Decimal]()},
		{name: "element count on strings a JSON column holds", bounds: items, info: jsonb, typ: reflect.TypeFor[[]string]()},
		{name: "length on strings a JSON column holds", bounds: length, info: jsonb, typ: reflect.TypeFor[[]string](), want: "minlen and maxlen bound strings and arrays of strings, not json"},
		{name: "element count on a string", bounds: items, info: core.TypeInfo{Type: core.FieldTypeString}, typ: reflect.TypeFor[string](), want: "minitems and maxitems bound arrays, not string"},
		{name: "element count on a map", bounds: items, info: core.TypeInfo{Type: core.FieldTypeJSON}, typ: reflect.TypeFor[map[string]line](), want: "minitems and maxitems bound arrays, not json"},
		{name: "element count on a list that writes its own JSON", bounds: items, info: core.TypeInfo{Type: core.FieldTypeJSON}, typ: reflect.TypeFor[codedList](), want: "minitems and maxitems bound arrays, not json"},
		{name: "element count on bytes", bounds: items, info: core.TypeInfo{Type: core.FieldTypeAny}, typ: reflect.TypeFor[[]byte](), want: "minitems and maxitems bound arrays, not any"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.bounds.Check(tt.info, tt.typ)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// codedList writes its own JSON, which need not be an array.
type codedList []struct{ A int }

func (codedList) MarshalJSON() ([]byte, error) {
	data := []byte(`{}`)
	return data, nil
}

// A document's member counts the elements of a list of any element, as
// encoding/json writes it as an array, and holds the other bounds as a
// field does.
func TestBounds_CheckTheMemberType(t *testing.T) {
	items := core.Bounds{MinItems: new(1), MaxItems: new(2)}
	type line struct{ SKU string }
	tests := []struct {
		name   string
		bounds core.Bounds
		typ    reflect.Type
		want   string
	}{
		{name: "a list of strings", bounds: items, typ: reflect.TypeFor[[]string]()},
		{name: "a list of structs", bounds: items, typ: reflect.TypeFor[[]line]()},
		{name: "a pointer to a list of structs", bounds: items, typ: reflect.TypeFor[*[]line]()},
		{name: "a fixed-size array of structs", bounds: items, typ: reflect.TypeFor[[2]line]()},
		{name: "a list of maps", bounds: items, typ: reflect.TypeFor[[]map[string]string]()},
		{name: "a list of lists", bounds: items, typ: reflect.TypeFor[[][]string]()},
		{name: "a list of decimals", bounds: items, typ: reflect.TypeFor[[]decimal.Decimal]()},
		{name: "a map", bounds: items, typ: reflect.TypeFor[map[string]line](), want: "minitems and maxitems bound arrays, not json"},
		{name: "bytes", bounds: items, typ: reflect.TypeFor[[]byte](), want: "minitems and maxitems bound arrays, not any"},
		{name: "a list that writes its own JSON", bounds: items, typ: reflect.TypeFor[codedList](), want: "minitems and maxitems bound arrays, not json"},
		{name: "a length on a list of structs", bounds: core.Bounds{MaxLen: new(3)}, typ: reflect.TypeFor[[]line](), want: "minlen and maxlen bound strings and arrays of strings, not json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.bounds.CheckMember(tt.typ)
			if tt.want == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
