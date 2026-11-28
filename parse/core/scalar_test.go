//go:build unit

package core_test

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
)

// Each value has one Scalar: two Scalars are equal (==), and a ScalarSet
// holding one holds the other, exactly where CompareScalars orders them
// equal, whether the value was read as an integer or a float, as +0 or -0,
// or as any NaN.
func TestScalarIdentity(t *testing.T) {
	for _, tt := range []struct {
		name  string
		a, b  core.Scalar
		equal bool
	}{
		{"an integral float is its integer", core.FloatScalar(1), core.IntScalar(1), true},
		{"-0 is 0", core.FloatScalar(math.Copysign(0, -1)), core.IntScalar(0), true},
		{"2^63 as a float is its unsigned integer", core.FloatScalar(1 << 63), core.UintScalar(1 << 63), true},
		{"an unsigned integer within int64 is a signed one", core.UintScalar(7), core.IntScalar(7), true},
		{"-2^63 as a float is the least int64", core.FloatScalar(-(1 << 63)), core.IntScalar(math.MinInt64), true},
		{"a float beyond 64 bits is no integer", core.FloatScalar(1 << 64), core.UintScalar(math.MaxUint64), false},
		{"NaNs are one", core.FloatScalar(math.NaN()), core.FloatScalar(math.Float64frombits(0x7ff8000000000001)), true},
		{"a fraction", core.FloatScalar(2.5), core.FloatScalar(2.5), true},
		{"near a fraction", core.FloatScalar(2.5), core.FloatScalar(math.Nextafter(2.5, 3)), false},
		{"decimal NaN read either way", core.DecimalScalar("NaN"), mustScalar(t, core.TypeInfo{Type: core.FieldTypeDecimal}, "NaN"), true},
		{"a decimal by its canonical text", core.DecimalScalar("1.5"), mustScalar(t, core.TypeInfo{Type: core.FieldTypeDecimal}, "1.50"), true},
		{"a UUID by its canonical text", core.TextScalar("0198a3c2-7a1e-7c00-8000-000000000001"),
			mustScalar(t, core.TypeInfo{Type: core.FieldTypeUUID}, "0198A3C2-7A1E-7C00-8000-000000000001"), true},
		{"booleans", core.BoolScalar(true), core.BoolScalar(false), false},
		{"a float32 column's value at its precision", mustScalar(t, core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}, 0.1),
			core.FloatScalar(float64(float32(0.1))), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			order, ok := core.CompareScalars(tt.a, tt.b)
			require.True(t, ok)
			assert.Equal(t, tt.equal, order == 0, "CompareScalars")
			assert.Equal(t, tt.equal, tt.a == tt.b, "==")
			var set core.ScalarSet
			set.Add(tt.a)
			assert.True(t, set.Has(tt.a))
			assert.Equal(t, tt.equal, set.Has(tt.b), "ScalarSet")
		})
	}
	// Scalars of one bits and different kinds are different members.
	var set core.ScalarSet
	set.Add(core.IntScalar(-1))
	assert.False(t, set.Has(core.UintScalar(math.MaxUint64)))
	set.Add(core.DecimalScalar("NaN"))
	assert.False(t, set.Has(core.DecimalScalar("2")))
	assert.False(t, set.Has(core.IntScalar(2)))
	assert.True(t, set.Has(core.DecimalScalar("NaN")))
	set.Add(core.TextScalar("1.5"))
	assert.False(t, set.Has(core.DecimalScalar("1.5")))
}

// A ScalarSet holds a value exactly where CompareScalars orders it equal
// to a member: for each type, every spelling of one value reads (ScalarOf)
// to a Scalar the set finds, and a different value to one it does not.
func TestScalarSetAgreesWithCompareScalars(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tt := range []struct {
		name string
		typ  core.TypeInfo
		// same are spellings of one value; other is another value.
		same  []any
		other any
	}{
		{"-0 and +0", core.TypeInfo{Type: core.FieldTypeFloat}, []any{0.0, math.Copysign(0, -1), int64(0)}, 1e-300},
		{"NaN", core.TypeInfo{Type: core.FieldTypeFloat}, []any{math.NaN(), math.Float64frombits(0x7ff8000000000001), float32(math.NaN())}, math.Inf(1)},
		{"a float32 column's NaN", core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}, []any{math.NaN(), float32(math.NaN())}, math.MaxFloat32},
		{"decimal scale", core.TypeInfo{Type: core.FieldTypeDecimal}, []any{"1.0", "1.00", "1", int64(1), json.Number("1.000")}, "1.001"},
		{"decimal NaN", core.TypeInfo{Type: core.FieldTypeDecimal}, []any{"NaN"}, "Infinity"},
		{"an int and a float of a float column", core.TypeInfo{Type: core.FieldTypeFloat}, []any{int64(2), 2.0, float32(2), uint8(2)}, 2.0000000000000004},
		{"an int column's integral float", core.TypeInfo{Type: core.FieldTypeInt}, []any{int64(7), 7.0, uint64(7), json.Number("7")}, int64(-7)},
		{"an unsigned int above int64", core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Uint64}, []any{uint64(1 << 63), float64(1 << 63)}, int64(math.MinInt64)},
		{"a float32 column's value at its precision", core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}, []any{0.1, float32(0.1)}, 0.10000001},
		{"timestamps of one instant", core.TypeInfo{Type: core.FieldTypeTimestamp},
			[]any{"2026-01-02T03:04:05Z", "2026-01-02T04:04:05+01:00", "2026-01-02T03:04:05.000Z", at, at.In(time.FixedZone("x", -3600))}, "2026-01-02T03:04:05.000000001Z"},
		{"a UUID's spellings", core.TypeInfo{Type: core.FieldTypeUUID}, []any{"0198A3C2-7A1E-7C00-8000-000000000001", "0198a3c2-7a1e-7c00-8000-000000000001"}, "0198a3c2-7a1e-7c00-8000-000000000002"},
		{"an inet's spellings", core.TypeInfo{Type: core.FieldTypeInet}, []any{"192.0.2.1", "192.0.2.1/32"}, "192.0.2.1/24"},
		{"an IPv6 cidr's spellings", core.TypeInfo{Type: core.FieldTypeCIDR}, []any{"2001:DB8::/32", "2001:db8::/32", "2001:0db8:0000::/32"}, "2001:db8::/48"},
		{"an interval's spellings", core.TypeInfo{Type: core.FieldTypeInterval}, []any{"P1D", "P0Y0M1DT0H0M0S", core.Interval{Days: 1}}, "P2D"},
		{"a MAC address's spellings", core.TypeInfo{Type: core.FieldTypeMACAddr}, []any{"08:00:2B:01:02:03", "08-00-2b-01-02-03", "0800.2b01.0203"}, "08:00:2b:01:02:04"},
		{"text bytewise", core.TypeInfo{Type: core.FieldTypeString}, []any{"é"}, "é"},
		{"text by case", core.TypeInfo{Type: core.FieldTypeString}, []any{"a"}, "A"},
		{"booleans", core.TypeInfo{Type: core.FieldTypeBool}, []any{true}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			values := append(slices.Clone(tt.same), tt.other)
			for i, a := range values {
				var set core.ScalarSet
				set.Add(mustScalar(t, tt.typ, a))
				for j, b := range values {
					order, ok := core.CompareScalars(mustScalar(t, tt.typ, a), mustScalar(t, tt.typ, b))
					require.True(t, ok)
					assert.Equal(t, order == 0, set.Has(mustScalar(t, tt.typ, b)), "%#v holding %#v", a, b)
					same := i < len(tt.same) && j < len(tt.same) || i == j
					assert.Equal(t, same, order == 0, "%#v against %#v", a, b)
				}
			}
		})
	}
}

// CompareCanonical orders the values it is given as CompareScalars orders
// their Scalars, for every reading of a value: numbers, a float32 column's
// at its precision, NaN, decimals, text types in any spelling and
// booleans.
func TestCompareCanonicalAgreesWithScalars(t *testing.T) {
	float32Column := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}
	values := map[core.TypeInfo][]any{
		{Type: core.FieldTypeInt}:                             {int64(-3), int8(4), uint64(math.MaxUint64), 2.0, json.Number("7")},
		{Type: core.FieldTypeInt, NumberKind: reflect.Uint64}: {uint64(3), uint64(1 << 63), int64(5)},
		{Type: core.FieldTypeFloat}:                           {0.5, math.NaN(), math.Inf(-1), math.Inf(1), int64(1), float32(0.25), math.Copysign(0, -1)},
		float32Column:                                         {0.1, float32(0.1), 16777217.0, math.NaN()},
		{Type: core.FieldTypeDecimal}:                         {"1.50", "1.5", "-2", "NaN", "Infinity", "-Infinity", int64(3)},
		{Type: core.FieldTypeUUID}:                            {"0198A3C2-7A1E-7C00-8000-000000000001", "0198a3c2-7a1e-7c00-8000-000000000002"},
		{Type: core.FieldTypeTimestamp}:                       {"2026-01-02T03:04:05Z", "2026-01-02T04:04:05+01:00", "2026-01-02T03:04:05.000000001Z"},
		{Type: core.FieldTypeString}:                          {"b", "a", ""},
		{Type: core.FieldTypeBool}:                            {true, false},
	}
	for typ, vs := range values {
		for _, a := range vs {
			for _, b := range vs {
				got, err := core.CompareCanonical(typ, a, b)
				require.NoError(t, err, "%s %v %v", typ.Type, a, b)
				want, ok := core.CompareScalars(mustScalar(t, typ, a), mustScalar(t, typ, b))
				require.True(t, ok)
				assert.Equal(t, want, got, "%s %v %v", typ.Type, a, b)
			}
		}
	}
}

// A Scalar boxed as its column's type holds it (Value) is the value
// StoredScalar reads, so a reader that compares Scalars and one that
// compares boxed values read the same values.
func TestScalarValue(t *testing.T) {
	for _, tt := range []struct {
		t    core.TypeInfo
		v    any
		want any
	}{
		{core.TypeInfo{Type: core.FieldTypeInt}, int64(-3), int64(-3)},
		{core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Uint64}, uint64(math.MaxUint64), uint64(math.MaxUint64)},
		{core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Uint32}, uint64(3), uint64(3)},
		{core.TypeInfo{Type: core.FieldTypeFloat}, 2.0, 2.0},
		{core.TypeInfo{Type: core.FieldTypeFloat}, float64(1 << 63), float64(1 << 63)},
		{core.TypeInfo{Type: core.FieldTypeFloat}, 2.5, 2.5},
		{core.TypeInfo{Type: core.FieldTypeDecimal}, "-Infinity", "-Infinity"},
		{core.TypeInfo{Type: core.FieldTypeDecimal}, "10.50", "10.5"},
		{core.TypeInfo{Type: core.FieldTypeTimestamp}, "2026-01-02T03:04:05Z", "2026-01-02T03:04:05.000000000Z"},
		{core.TypeInfo{Type: core.FieldTypeBool}, true, true},
	} {
		s := mustScalar(t, tt.t, tt.v)
		assert.Equal(t, tt.want, s.Value(tt.t), "%s %v", tt.t.Type, tt.v)
	}
	assert.Nil(t, core.Scalar{}.Value(core.TypeInfo{Type: core.FieldTypeInt}))
}

func mustScalar(t *testing.T, typ core.TypeInfo, v any) core.Scalar {
	t.Helper()
	s, err := core.ScalarOf(typ, v)
	require.NoError(t, err)
	return s
}
