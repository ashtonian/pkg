//go:build unit

package core_test

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/ordertest"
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
		{"an interval's spellings", core.TypeInfo{Type: core.FieldTypeInterval}, []any{"P1D", "P0Y0M1DT0H0M0S", core.Interval{Days: 1}, "PT24H", "P2DT-24H"}, "P1DT0.000001S"},
		{"an interval's value", core.TypeInfo{Type: core.FieldTypeInterval}, []any{"P1M", "P30D", "PT720H", core.Interval{Months: 1}}, "P1M1D"},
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

// A set grown for the members it is given holds them as a set that grew
// member by member does, and growing it again keeps them; it allocates
// its index once, not at each doubling, since a resolved membership's
// `$in` may hold thousands of members.
func TestScalarSet_Grow(t *testing.T) {
	for name, member := range map[string]func(i int) core.Scalar{
		"numbers": func(i int) core.Scalar {
			intScalar := core.IntScalar(int64(i))
			return intScalar
		},
		"texts": func(i int) core.Scalar {
			textScalar := core.TextScalar(fmt.Sprint(i))
			return textScalar
		},
		"decimals": func(i int) core.Scalar {
			decimalScalar := core.DecimalScalar(fmt.Sprint(i, ".5"))
			return decimalScalar
		},
	} {
		t.Run(name, func(t *testing.T) {
			members := make([]core.Scalar, 2000)
			for i := range members {
				members[i] = member(i)
			}
			build := func(grow bool) core.ScalarSet {
				var set core.ScalarSet
				for i, s := range members {
					if grow {
						set.Grow(s, len(members)-i)
					}
					set.Add(s)
				}
				return set
			}
			grown := build(true)
			grown.Grow(members[0], 10)
			for _, s := range members {
				require.True(t, grown.Has(s), "%v", s)
			}
			assert.False(t, grown.Has(member(len(members))))
			once := testing.AllocsPerRun(10, func() { _ = build(true) })
			doubling := testing.AllocsPerRun(10, func() { _ = build(false) })
			assert.Less(t, once, doubling)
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

// OrderScalars orders any two Scalars: as CompareScalars orders two of one
// kind, NaN after every number, and two of different kinds by kind,
// numbers, decimals, texts, booleans, then the zero Scalar.
func TestOrderScalars_IsTotal(t *testing.T) {
	ascending := []core.Scalar{
		core.FloatScalar(math.Inf(-1)), core.IntScalar(-1), core.FloatScalar(2.5), core.UintScalar(math.MaxUint64), core.FloatScalar(math.NaN()),
		core.DecimalScalar("-Infinity"), core.DecimalScalar("-1"), core.DecimalScalar("10"), core.DecimalScalar("NaN"),
		core.TextScalar(""), core.TextScalar("B"), core.TextScalar("a"),
		core.BoolScalar(false), core.BoolScalar(true),
		{},
	}
	for i, a := range ascending {
		for j, b := range ascending {
			assert.Equal(t, cmp.Compare(i, j), core.OrderScalars(a, b), "%d vs %d", i, j)
			c, ok := core.CompareScalars(a, b)
			if ok {
				assert.Equal(t, c, core.OrderScalars(a, b), "%d vs %d", i, j)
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

// StoredScalarOf reads every value a row may hold as StoredScalar's value
// read by ScalarOf, its canonical forms without normalizing them among
// them: NULL however held, pointers and Valuers, NaN and the infinities,
// integers of each kind's range, unsigned kinds, numbers held as text,
// SQLite's 0 and 1 for a boolean, and text types in any spelling,
// canonical or not, valid or not.
func TestStoredScalarOfAgreesWithStoredScalar(t *testing.T) {
	ints := core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}
	floats := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}
	ten := int64(10)
	values := map[core.TypeInfo][]any{
		ints:                      {nil, int64(-3), int64(math.MaxInt64), int8(4), &ten, (*int64)(nil), "12", "x", 2.0, 2.5, sql.NullInt64{Int64: 5, Valid: true}, sql.NullInt64{}},
		{Type: core.FieldTypeInt}: {int64(math.MinInt64), uint64(math.MaxUint64), json.Number("7")},
		{Type: core.FieldTypeInt, NumberKind: reflect.Int}:    {int64(math.MinInt64), int64(7)},
		{Type: core.FieldTypeInt, NumberKind: reflect.Int32}:  {int64(7), int64(math.MaxInt32) + 1},
		{Type: core.FieldTypeInt, NumberKind: reflect.Uint64}: {int64(5), int64(-1), uint64(math.MaxUint64)},
		floats:                      {0.5, math.NaN(), math.Inf(-1), math.Inf(1), math.Copysign(0, -1), float64(1 << 63), 1e300, int64(3), "2.5", float32(0.25)},
		{Type: core.FieldTypeFloat}: {0.5, math.NaN()},
		{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}:  {0.1, 16777217.0, 1e300, math.NaN(), math.Inf(1)},
		{Type: core.FieldTypeDecimal}:                             {"1.50", "-2", "NaN", "Infinity", "-Infinity", "1e2", "abc", int64(3), 2.5, json.Number("0.10")},
		{Type: core.FieldTypeUUID}:                                {"0198a3c2-7a1e-7c00-8000-000000000001", "0198A3C2-7A1E-7C00-8000-000000000001", "0198a3c27a1e7c008000000000000001", "x"},
		{Type: core.FieldTypeTimestamp}:                           {"2026-01-02T03:04:05.000000000Z", "2026-01-02T03:04:05Z", "2026-01-02T04:04:05+01:00", "2026-02-30T00:00:00.000000000Z", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{Type: core.FieldTypeDate}:                                {"2026-01-02", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)},
		{Type: core.FieldTypeTime}:                                {"03:04:05", "03:04:05.250000", "25:00:00"},
		{Type: core.FieldTypeInterval, SQLType: core.SQLInterval}: {"P7D", "P1W", "PT60M"},
		{Type: core.FieldTypeInet, SQLType: core.SQLInet}:         {"10.0.0.1", "10.0.0.1/32", "2001:DB8::1"},
		{Type: core.FieldTypeMACAddr}:                             {"08:00:2b:01:02:03", "08-00-2B-01-02-03"},
		{Type: core.FieldTypeString}:                              {"b", "", sql.NullString{String: "s", Valid: true}, sql.NullString{}, []byte("t")},
		{Type: core.FieldTypeBool}:                                {true, false, int64(0), int64(1), int64(2), "true"},
	}
	for typ, vs := range values {
		for _, v := range vs {
			got, present, err := core.StoredScalarOf(typ, v)
			held, wantPresent, wantErr := core.StoredScalar(typ.Type, typ.NumberKind, v)
			var want core.Scalar
			if wantErr == nil && wantPresent {
				want, wantErr = core.ScalarOf(typ, held)
			}
			if wantErr != nil {
				require.EqualError(t, err, wantErr.Error(), "%s %#v", typ.Type, v)
				continue
			}
			require.NoError(t, err, "%s %#v", typ.Type, v)
			assert.Equal(t, wantPresent, present, "%s %#v present", typ.Type, v)
			assert.Equal(t, want, got, "%s %#v", typ.Type, v)
		}
	}
}

// A value's Scalar writes the canonical text of the value it holds
// (Scalar.CanonicalText) as CanonicalText writes the value StoredScalar
// reads, so a reader that keys Scalars, a terms facet, keys a row as one
// that keys boxed values and as a statement does. Each case's text is the
// encoding itself; every order case's spellings are held to it too, and a
// value either form refuses is refused by both. An interval's Scalar is its
// IntervalKey, which P1M and P30D share, so it writes no text: an
// interval's text is read from the value.
func TestScalarCanonicalText_IsTheStoredText(t *testing.T) {
	ints := core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}
	unsigned := core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Uint64}
	floats := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}
	float32s := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}
	decimal := core.TypeInfo{Type: core.FieldTypeDecimal}
	uuid := core.TypeInfo{Type: core.FieldTypeUUID}
	text := core.TypeInfo{Type: core.FieldTypeString}
	boolean := core.TypeInfo{Type: core.FieldTypeBool}
	type textCase struct {
		name string
		typ  core.TypeInfo
		v    any
		want string
	}
	cases := []textCase{
		{"int64 min", ints, int64(math.MinInt64), "-9223372036854775808"},
		{"int64 max", ints, int64(math.MaxInt64), "9223372036854775807"},
		{"int32 min", core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int32}, int32(math.MinInt32), "-2147483648"},
		{"uint64 max", unsigned, uint64(math.MaxUint64), "18446744073709551615"},
		{"int held as float", ints, 2.0, "2"},
		{"float fraction", floats, 2.5, "2.5"},
		{"float negative zero", floats, math.Copysign(0, -1), "0"},
		{"float integral", floats, 10.0, "10"},
		// A float's text is its shortest decimal, whichever integer
		// FloatScalar holds it as.
		{"float 2^63", floats, float64(1 << 63), "9223372036854776000"},
		{"float 2^64", floats, float64(1<<63) * 2, "18446744073709552000"},
		{"float 1e21", floats, 1e21, "1000000000000000000000"},
		{"float held as int", floats, int64(3), "3"},
		{"float32 tenth", float32s, float32(0.1), "0.1"},
		{"float32 column float64", float32s, 0.1, "0.1"},
		{"float32 2^24+1", float32s, 16777217.0, "16777216"},
		{"decimal trailing zero", decimal, "1.50", "1.5"},
		{"decimal integer scale", decimal, "100.000", "100"},
		{"decimal exponent", decimal, "1e2", "100"},
		{"decimal negative zero", decimal, "-0.00", "0"},
		{"decimal small", decimal, "0.000001", "0.000001"},
		{"decimal json number", decimal, json.Number("12.340"), "12.34"},
		{"decimal float", decimal, 2.5, "2.5"},
		{"decimal int", decimal, int64(-7), "-7"},
		{"uuid lower", uuid, "0f8fad5b-d9cb-469f-a165-70867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{"uuid upper", uuid, "0F8FAD5B-D9CB-469F-A165-70867728950E", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{"uuid unhyphenated", uuid, "0f8fad5bd9cb469fa16570867728950e", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{"bool true", boolean, true, "true"},
		{"bool false", boolean, false, "false"},
		{"bool held as int", boolean, int64(1), "true"},
		{"empty string", text, "", ""},
		{"string", text, "Ab é", "Ab é"},
		{"timestamp", core.TypeInfo{Type: core.FieldTypeTimestamp}, time.Date(2026, 1, 2, 4, 4, 5, 6, time.FixedZone("+01:00", 3600)), "2026-01-02T03:04:05.000000006Z"},
		{"date", core.TypeInfo{Type: core.FieldTypeDate}, "2026-01-02", "2026-01-02"},
		{"macaddr", core.TypeInfo{Type: core.FieldTypeMACAddr}, "08-00-2B-01-02-03", "08:00:2b:01:02:03"},
	}
	for _, c := range ordertest.Cases() {
		for _, v := range c.Values {
			for i, spelling := range v.Spellings {
				name := fmt.Sprintf("%s %s spelling %d", c.Name, v.Text, i)
				cases = append(cases, textCase{name, c.Type, spelling, v.Text})
			}
		}
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			stored, present, err := core.StoredScalar(tt.typ.Type, tt.typ.NumberKind, tt.v)
			if err != nil {
				_, _, scalarErr := core.StoredScalarOf(tt.typ, tt.v)
				assert.Error(t, scalarErr, "StoredScalar refuses %#v", tt.v)
				return
			}
			require.True(t, present)
			storedText, err := core.CanonicalText(tt.typ, stored)
			require.NoError(t, err)
			assert.Equal(t, tt.want, storedText, "stored form")

			s, present, err := core.StoredScalarOf(tt.typ, tt.v)
			require.NoError(t, err)
			require.True(t, present)
			if tt.typ.Type == core.FieldTypeInterval {
				_, err = s.CanonicalText(tt.typ)
				require.Error(t, err, "an interval's Scalar is its IntervalKey, which no one text spells")
				return
			}
			scalarText, err := s.CanonicalText(tt.typ)
			require.NoError(t, err)
			assert.Equal(t, tt.want, scalarText, "Scalar form")
			assert.False(t, s.NonFinite())
		})
	}
}

// A float's or a decimal's NaN and infinities have no canonical text in
// either form, and each form reports the value non-finite (NonFinite,
// Scalar.NonFinite), so a terms facet keys none of them.
func TestScalarCanonicalText_NonFinite(t *testing.T) {
	floats := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}
	float32s := core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}
	decimal := core.TypeInfo{Type: core.FieldTypeDecimal}
	for _, tt := range []struct {
		typ core.TypeInfo
		v   any
	}{
		{floats, math.NaN()},
		{floats, math.Inf(1)},
		{floats, math.Inf(-1)},
		{float32s, float32(math.Inf(1))},
		{decimal, "NaN"},
		{decimal, "Infinity"},
		{decimal, "-Infinity"},
	} {
		stored, present, err := core.StoredScalar(tt.typ.Type, tt.typ.NumberKind, tt.v)
		require.NoError(t, err)
		require.True(t, present)
		s, present, err := core.StoredScalarOf(tt.typ, tt.v)
		require.NoError(t, err)
		require.True(t, present)
		assert.True(t, core.NonFinite(tt.typ.Type, stored), "%s %v stored", tt.typ.Type, tt.v)
		assert.True(t, s.NonFinite(), "%s %v Scalar", tt.typ.Type, tt.v)

		_, err = core.CanonicalText(tt.typ, stored)
		require.Error(t, err, "%s %v stored", tt.typ.Type, tt.v)
		_, err = s.CanonicalText(tt.typ)
		require.Error(t, err, "%s %v Scalar", tt.typ.Type, tt.v)
	}
	_, err := core.Scalar{}.CanonicalText(floats)
	assert.Error(t, err, "the zero Scalar holds no value")
}

func mustScalar(t *testing.T, typ core.TypeInfo, v any) core.Scalar {
	t.Helper()
	s, err := core.ScalarOf(typ, v)
	require.NoError(t, err)
	return s
}
