//go:build unit

package core_test

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

type namedString string

type point struct{ X, Y int }

// ownText, ownList and pointerOwnText write their own column values.
type ownText struct{ text string }

func (o ownText) Value() (driver.Value, error) { return o.text, nil }

type ownList []string

func (o ownList) Value() (driver.Value, error) {
	text := strings.Join(o, ",")
	return text, nil
}

type pointerOwnText struct{ text string }

func (p *pointerOwnText) Value() (driver.Value, error) { return p.text, nil }

func TestTypeOf(t *testing.T) {
	tests := []struct {
		name string
		typ  reflect.Type
		want core.TypeInfo
	}{
		{"string", reflect.TypeFor[string](), core.TypeInfo{Type: core.FieldTypeString}},
		{"named string", reflect.TypeFor[namedString](), core.TypeInfo{Type: core.FieldTypeString}},
		{"int32", reflect.TypeFor[int32](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int32}},
		{"*uint8", reflect.TypeFor[*uint8](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Uint8}},
		{"float32", reflect.TypeFor[float32](), core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}},
		{"bool", reflect.TypeFor[bool](), core.TypeInfo{Type: core.FieldTypeBool}},
		{"*time.Time", reflect.TypeFor[*time.Time](), core.TypeInfo{Type: core.FieldTypeTimestamp}},
		{"uuid", reflect.TypeFor[uuid.UUID](), core.TypeInfo{Type: core.FieldTypeUUID}},
		{"[]string", reflect.TypeFor[[]string](), core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString}},
		{"[]int64", reflect.TypeFor[[]int64](), core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Int64}},
		{"[]uuid", reflect.TypeFor[[]uuid.UUID](), core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeUUID}},
		{"[]any", reflect.TypeFor[[]any](), core.TypeInfo{Type: core.FieldTypeJSON}},
		{"[]struct", reflect.TypeFor[[]point](), core.TypeInfo{Type: core.FieldTypeJSON}},
		{"map", reflect.TypeFor[map[string]any](), core.TypeInfo{Type: core.FieldTypeJSON}},
		{"any", reflect.TypeFor[any](), core.TypeInfo{Type: core.FieldTypeJSON}},
		{"json.RawMessage", reflect.TypeFor[json.RawMessage](), core.TypeInfo{Type: core.FieldTypeJSON}},
		{"[]byte", reflect.TypeFor[[]byte](), core.TypeInfo{Type: core.FieldTypeAny}},
		{"struct", reflect.TypeFor[point](), core.TypeInfo{Type: core.FieldTypeObject}},
		{"chan", reflect.TypeFor[chan int](), core.TypeInfo{Type: core.FieldTypeAny}},
		{"a struct that is a driver.Valuer", reflect.TypeFor[ownText](), core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}},
		{"a pointer to one", reflect.TypeFor[*ownText](), core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}},
		{"a slice that is a driver.Valuer", reflect.TypeFor[ownList](), core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString, Valuer: true}},
		{"a struct whose pointer is a driver.Valuer", reflect.TypeFor[pointerOwnText](), core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}},
		{"that pointer", reflect.TypeFor[*pointerOwnText](), core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}},
		{"a scalar that is a driver.Valuer", reflect.TypeFor[core.Date](), core.TypeInfo{Type: core.FieldTypeDate}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, core.TypeOf(tt.typ))
		})
	}
}

// A document or list type that writes itself holds what it writes unless its
// column is declared JSON, or is a native array: by declaration, by its
// elements' type, or by what the catalog declares.
func TestTypeInfo_WritesItself(t *testing.T) {
	list := core.TypeOf(reflect.TypeFor[ownList]())
	for _, tt := range []struct {
		name     string
		t        core.TypeInfo
		declared core.SQLType
		column   core.CatalogColumn
		writes   bool
	}{
		{name: "a list", t: list, writes: true},
		{name: "a list in a text column", t: list, column: core.CatalogColumn{Type: "text", Base: "text"}, writes: true},
		{name: "a list declared JSON", t: list, declared: core.SQLJSONB},
		{name: "a list declared an array", t: list, declared: core.SQLTextArray},
		{name: "a list in a native array", t: list, column: core.CatalogColumn{Type: "text[]", Base: "text[]"}},
		{name: "a list in a domain over a native array", t: list, column: core.CatalogColumn{Type: "words", Domain: true, Base: "character varying[]"}},
		{name: "a list of intervals", t: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeInterval, Valuer: true}},
		{name: "a list of intervals declared JSON", t: core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeInterval, Valuer: true}, declared: core.SQLJSON},
		{name: "a struct", t: core.TypeOf(reflect.TypeFor[ownText]()), writes: true},
		{name: "a struct declared JSON", t: core.TypeOf(reflect.TypeFor[ownText]()), declared: core.SQLJSON},
		{name: "a plain list", t: core.TypeOf(reflect.TypeFor[[]string]())},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.t.SQLType = tt.declared
			assert.Equal(t, tt.writes, tt.t.StoredIn(tt.column).WritesItself())
		})
	}
}

// A list that writes itself is stored as it writes it, and as the JSON of
// its elements where the column holds those.
func TestStorageValue_OfAListThatWritesItself(t *testing.T) {
	list := core.TypeOf(reflect.TypeFor[ownList]())
	for storage, want := range map[core.SQLType]string{"": "a,b", core.SQLJSONB: `["a","b"]`, core.SQLTextArray: `["a","b"]`} {
		list.SQLType = storage
		stored, err := core.StorageValue(list, ownList{"a", "b"})
		require.NoError(t, err)
		assert.Equal(t, want, stored, "declared %q", storage)
	}
}

// validInt64 has a nullable wrapper's fields but no Scanner or Valuer: no
// driver reads it as one value.
type validInt64 struct {
	Int64 int64
	Valid bool
}

// validInstant is a wrapper shaped as pgx's pgtype.Timestamptz: a value, a
// modifier and the flag.
type validInstant struct {
	Time             time.Time
	InfinityModifier int8
	Valid            bool
}

func (v *validInstant) Scan(src any) error {
	if src == nil {
		*v = validInstant{}
		return nil
	}
	at, ok := src.(time.Time)
	if !ok {
		err := fmt.Errorf("scanning %T into validInstant", src)
		return err
	}
	*v = validInstant{Time: at, Valid: true}
	return nil
}

func (v validInstant) Value() (driver.Value, error) {
	if !v.Valid {
		return nil, nil
	}
	return v.Time, nil
}

// validBytes16 is a wrapper shaped as pgx's pgtype.UUID: its value a bare
// [16]byte.
type validBytes16 struct {
	Bytes [16]byte
	Valid bool
}

func (v *validBytes16) Scan(src any) error {
	if src == nil {
		*v = validBytes16{}
		return nil
	}
	b, ok := src.([]byte)
	if !ok || len(b) != 16 {
		err := fmt.Errorf("scanning %T into validBytes16", src)
		return err
	}
	*v = validBytes16{Valid: true}
	copy(v.Bytes[:], b)
	return nil
}

func (v validBytes16) Value() (driver.Value, error) {
	if !v.Valid {
		return nil, nil
	}
	data := v.Bytes[:]
	return data, nil
}

// A nullable wrapper's column holds its value, NULL while Valid is false:
// the column is typed as the value's type, wherever the wrapper comes from.
// A document holds what encoding/json writes for the wrapper, its fields, so
// a member or an element of one keeps the struct's type.
func TestTypeOf_NullableWrapper(t *testing.T) {
	tests := []struct {
		name   string
		typ    reflect.Type
		column core.TypeInfo
		member core.TypeInfo
	}{
		{"sql.NullString", reflect.TypeFor[sql.NullString](), core.TypeInfo{Type: core.FieldTypeString}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.NullInt64", reflect.TypeFor[sql.NullInt64](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.NullInt32", reflect.TypeFor[sql.NullInt32](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int32}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.NullFloat64", reflect.TypeFor[sql.NullFloat64](), core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.NullBool", reflect.TypeFor[sql.NullBool](), core.TypeInfo{Type: core.FieldTypeBool}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.NullTime", reflect.TypeFor[sql.NullTime](), core.TypeInfo{Type: core.FieldTypeTimestamp}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"*sql.NullTime", reflect.TypeFor[*sql.NullTime](), core.TypeInfo{Type: core.FieldTypeTimestamp}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.Null[int16]", reflect.TypeFor[sql.Null[int16]](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int16}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"sql.Null[core.Date]", reflect.TypeFor[sql.Null[core.Date]](), core.TypeInfo{Type: core.FieldTypeDate}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"google uuid.NullUUID", reflect.TypeFor[uuid.NullUUID](), core.TypeInfo{Type: core.FieldTypeUUID}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"decimal.NullDecimal", reflect.TypeFor[decimal.NullDecimal](), core.TypeInfo{Type: core.FieldTypeDecimal}, core.TypeInfo{Type: core.FieldTypeObject}},
		// More than a value and its flag: no one value.
		{"a value, a modifier and the flag", reflect.TypeFor[validInstant](), core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"a wrapper's fields without a Scanner", reflect.TypeFor[validInt64](), core.TypeInfo{Type: core.FieldTypeObject}, core.TypeInfo{Type: core.FieldTypeObject}},
		{"a slice of wrappers is a document", reflect.TypeFor[[]sql.NullString](), core.TypeInfo{Type: core.FieldTypeJSON}, core.TypeInfo{Type: core.FieldTypeJSON}},
		{"int64", reflect.TypeFor[int64](), core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}, core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.column, core.TypeOf(tt.typ), "column")
			assert.Equal(t, tt.member, core.MemberTypeOf(tt.typ), "member")
		})
	}
	// A wrapper whose value is a bare [16]byte, as pgtype.UUID is, holds
	// binary, not a UUID type: the README states the limit.
	assert.Equal(t, core.TypeInfo{Type: core.FieldTypeAny}, core.TypeOf(reflect.TypeFor[validBytes16]()), "a [16]byte wrapper")
}

func TestNormalizeJSON(t *testing.T) {
	type doc struct {
		Name string            `json:"name"`
		Tags []string          `json:"tags"`
		Meta map[string]uint64 `json:"meta"`
	}
	tests := []struct {
		name string
		in   any
		want any
	}{
		{"decoder numbers", map[string]any{"a": json.Number("1"), "b": json.Number("2.5"), "c": json.Number("18446744073709551615")},
			map[string]any{"a": int64(1), "b": 2.5, "c": uint64(18446744073709551615)}},
		{"exact exponent integer", json.Number("1e2"), int64(100)},
		{"large exact decimal integer", json.Number("9007199254740993.0"), int64(9007199254740993)},
		{"portable fraction", json.Number("0.1"), 0.1},
		{"nested arrays", []any{json.Number("1"), []any{true, nil, "x"}}, []any{int64(1), []any{true, nil, "x"}}},
		{"typed struct", doc{Name: "n", Tags: []string{"a"}, Meta: map[string]uint64{"k": 7}},
			map[string]any{"name": "n", "tags": []any{"a"}, "meta": map[string]any{"k": int64(7)}}},
		{"typed slice", []string{"x", "y"}, []any{"x", "y"}},
		{"go int", 42, int64(42)},
		{"go float", float32(0.5), 0.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := core.NormalizeJSON(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeJSON_Rejects(t *testing.T) {
	for name, in := range map[string]any{
		"integer beyond 64 bits":    json.Number("123456789012345678901234"),
		"rounded decimal":           json.Number("1.0000000000000000001"),
		"rounded large decimal":     json.Number("9007199254740992.5"),
		"exponent integer overflow": json.Number("18446744073709551616.0"),
		"unbounded exponent":        json.Number("1e-1000000000"),
		"infinite literal":          json.Number("1e400"),
		"nested overflow":           map[string]any{"a": []any{json.Number("99999999999999999999")}},
		"not JSON":                  func() {},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := core.NormalizeJSON(in)
			assert.Error(t, err)
		})
	}
}
