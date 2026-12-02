//go:build unit

package core

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeInt(t *testing.T) {
	tests := []struct {
		name    string
		in      any
		kind    reflect.Kind
		want    any
		wantErr bool
	}{
		{name: "2^53+1 literal stays exact", in: json.Number("9007199254740993"), kind: reflect.Int64, want: int64(9007199254740993)},
		{name: "max int64", in: json.Number("9223372036854775807"), kind: reflect.Invalid, want: int64(math.MaxInt64)},
		{name: "int64 overflow", in: json.Number("9223372036854775808"), kind: reflect.Int64, wantErr: true},
		{name: "uint64 above int64", in: json.Number("9223372036854775808"), kind: reflect.Uint64, want: uint64(1 << 63)},
		{name: "max uint64", in: json.Number("18446744073709551615"), kind: reflect.Uint64, want: uint64(math.MaxUint64)},
		{name: "uint64 overflow", in: json.Number("18446744073709551616"), kind: reflect.Uint64, wantErr: true},
		{name: "int8 max", in: json.Number("127"), kind: reflect.Int8, want: int64(127)},
		{name: "int8 overflow", in: json.Number("128"), kind: reflect.Int8, wantErr: true},
		{name: "int8 min", in: json.Number("-128"), kind: reflect.Int8, want: int64(-128)},
		{name: "int8 underflow", in: json.Number("-129"), kind: reflect.Int8, wantErr: true},
		{name: "int16 overflow", in: json.Number("32768"), kind: reflect.Int16, wantErr: true},
		{name: "int32 overflow", in: json.Number("2147483648"), kind: reflect.Int32, wantErr: true},
		{name: "uint8 max", in: json.Number("255"), kind: reflect.Uint8, want: uint64(255)},
		{name: "uint8 overflow", in: json.Number("256"), kind: reflect.Uint8, wantErr: true},
		{name: "unsigned rejects negative", in: json.Number("-1"), kind: reflect.Uint64, wantErr: true},
		{name: "uint16 overflow", in: json.Number("65536"), kind: reflect.Uint16, wantErr: true},
		{name: "uint32 overflow", in: json.Number("4294967296"), kind: reflect.Uint32, wantErr: true},
		{name: "exponent integer", in: json.Number("1e3"), kind: reflect.Int64, want: int64(1000)},
		{name: "trailing zero fraction", in: json.Number("42.0"), kind: reflect.Int64, want: int64(42)},
		{name: "fraction rejected", in: json.Number("3.7"), kind: reflect.Int64, wantErr: true},
		{name: "exponent overflow", in: json.Number("1e400"), kind: reflect.Int64, wantErr: true},
		{name: "huge negative exponent is a fraction", in: json.Number("1e-1000000000"), kind: reflect.Int64, wantErr: true},
		{name: "zero with a huge exponent", in: json.Number("0e-1000000000"), kind: reflect.Int64, want: int64(0)},
		{name: "huge positive exponent overflows", in: json.Number("1e99999999999999999999"), kind: reflect.Int64, wantErr: true},
		{name: "zero with an exponent beyond int32", in: json.Number("0e2147483648"), kind: reflect.Int64, wantErr: true},
		{name: "zero with the least int32 exponent", in: json.Number("0e-2147483648"), kind: reflect.Int64, want: int64(0)},
		{name: "long integral literal", in: json.Number("1." + strings.Repeat("0", 100) + "e2"), kind: reflect.Int64, want: int64(100)},
		{name: "digits shifted past the point", in: json.Number("12345e-2"), kind: reflect.Int64, wantErr: true},
		{name: "min int64 with an exponent", in: json.Number("-9.223372036854775808e18"), kind: reflect.Int64, want: int64(math.MinInt64)},
		{name: "below min int64 with an exponent", in: json.Number("-9.223372036854775809e18"), kind: reflect.Int64, wantErr: true},
		{name: "integral float within 2^53", in: float64(1 << 53), kind: reflect.Int64, want: int64(1 << 53)},
		{name: "float beyond 2^53 lost precision", in: float64(1<<53) + 2, kind: reflect.Int64, wantErr: true},
		{name: "fractional float", in: 3.7, kind: reflect.Int, wantErr: true},
		{name: "NaN", in: math.NaN(), kind: reflect.Int64, wantErr: true},
		{name: "native int8 widens", in: int8(-5), kind: reflect.Int64, want: int64(-5)},
		{name: "native uint64 above int64 into int64", in: uint64(math.MaxUint64), kind: reflect.Int64, wantErr: true},
		{name: "named integer type", in: namedInt(7), kind: reflect.Int32, want: int64(7)},
		{name: "string is not a number", in: "5", kind: reflect.Int64, wantErr: true},
		{name: "null", in: nil, kind: reflect.Int64, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got any
			var err error
			if isUnsignedKind(tt.kind) {
				got, err = NormalizeUint(tt.in, tt.kind)
			} else {
				got, err = NormalizeInt(tt.in, tt.kind)
			}
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeUint_Unkinded(t *testing.T) {
	got, err := NormalizeUint(json.Number("18446744073709551615"), reflect.Invalid)
	require.NoError(t, err)
	assert.Equal(t, uint64(math.MaxUint64), got)

	_, err = NormalizeUint(json.Number("-1"), reflect.Invalid)
	assert.ErrorContains(t, err, "-1 is negative; uint64 is unsigned")
}

func TestNormalizeInteger_KindOfTheOtherSign(t *testing.T) {
	_, err := NormalizeInt(json.Number("1"), reflect.Uint8)
	assert.ErrorContains(t, err, "use NormalizeUint")
	_, err = NormalizeUint(json.Number("1"), reflect.Int8)
	assert.ErrorContains(t, err, "use NormalizeInt")
}

type namedInt int16

func TestNormalizeFloat(t *testing.T) {
	tests := []struct {
		name    string
		in      any
		kind    reflect.Kind
		want    float64
		wantErr bool
	}{
		{name: "literal", in: json.Number("1.25"), kind: reflect.Float64, want: 1.25},
		{name: "float32 literal rounds once", in: json.Number("0.1"), kind: reflect.Float32, want: float64(float32(0.1))},
		{name: "float32 native value rounds", in: 0.1, kind: reflect.Float32, want: float64(float32(0.1))},
		{name: "float32 integer rounds", in: int64(16777217), kind: reflect.Float32, want: 16777216},
		{name: "float32 large integer rounds once", in: int64(1<<62 + 1<<38 + 1), kind: reflect.Float32, want: float64(float32(int64(1<<62 + 1<<38 + 1)))},
		{name: "float32 literal avoids double rounding", in: json.Number("1.0000000596046448"), kind: reflect.Float32, want: float64(math.Nextafter32(1, 2))},
		{name: "float32 largest shortest literal", in: json.Number("3.4028235e38"), kind: reflect.Float32, want: math.MaxFloat32},
		{name: "named float", in: namedFloat(1.5), kind: reflect.Float64, want: 1.5},
		{name: "integer literal", in: json.Number("7"), kind: reflect.Float64, want: 7},
		{name: "native int", in: 3, kind: reflect.Float64, want: 3},
		{name: "float32 overflow", in: json.Number("1e39"), kind: reflect.Float32, wantErr: true},
		{name: "float64 overflow", in: json.Number("1e400"), kind: reflect.Float64, wantErr: true},
		{name: "infinity", in: math.Inf(1), kind: reflect.Float64, wantErr: true},
		{name: "string", in: "1.5", kind: reflect.Float64, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeFloat(tt.in, tt.kind)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCompareNumbers(t *testing.T) {
	tests := []struct {
		name string
		a, b any
		want int
		ok   bool
	}{
		{name: "2^53 neighbours differ", a: int64(9007199254740993), b: int64(9007199254740992), want: 1, ok: true},
		{name: "int vs float at 2^53+1", a: int64(9007199254740993), b: float64(9007199254740992), want: 1, ok: true},
		{name: "json.Number vs native", a: json.Number("9007199254740993"), b: uint64(9007199254740993), want: 0, ok: true},
		{name: "uint64 above int64 vs int64", a: uint64(math.MaxUint64), b: int64(math.MaxInt64), want: 1, ok: true},
		{name: "negative vs uint64", a: int64(-1), b: uint64(1 << 63), want: -1, ok: true},
		{name: "int vs fractional float", a: 2, b: 2.5, want: -1, ok: true},
		{name: "named float", a: namedFloat(1.5), b: 1.5, want: 0, ok: true},
		{name: "named integer", a: level(3), b: json.Number("3.0"), want: 0, ok: true},
		{name: "integer with a fraction vs native", a: json.Number("9007199254740993.0"), b: int64(9007199254740993), want: 0, ok: true},
		{name: "integer with an exponent vs plain", a: json.Number("9007199254740993e0"), b: json.Number("9007199254740993"), want: 0, ok: true},
		{name: "fractional literal vs its integer part", a: json.Number("9007199254740992.5"), b: int64(9007199254740992), want: 0, ok: true},
		{name: "int64 above the float below it", a: int64(9007199254740993), b: 9007199254740992.0, want: 1, ok: true},
		{name: "max int64 below 2^63", a: int64(math.MaxInt64), b: float64(1 << 63), want: -1, ok: true},
		{name: "min int64 equals -2^63", a: int64(math.MinInt64), b: -float64(1 << 63), want: 0, ok: true},
		{name: "2^63 as uint64 equals the float", a: uint64(1 << 63), b: float64(1 << 63), want: 0, ok: true},
		{name: "max uint64 below 2^64", a: uint64(math.MaxUint64), b: float64(1<<63) * 2, want: -1, ok: true},
		{name: "uint64 above a float under 2^63", a: uint64(1<<63 + 1), b: 1e18, want: 1, ok: true},
		{name: "negative int vs fractional float", a: -2, b: -2.5, want: 1, ok: true},
		{name: "int vs infinity", a: int64(math.MaxInt64), b: math.Inf(1), want: -1, ok: true},
		{name: "uint64 vs negative infinity", a: uint64(math.MaxUint64), b: math.Inf(-1), want: 1, ok: true},
		{name: "integer beyond 64 bits is its float", a: json.Number("18446744073709551616"), b: uint64(math.MaxUint64), want: 1, ok: true},
		{name: "fraction against a fraction", a: json.Number("0.1"), b: 0.1, want: 0, ok: true},
		{name: "beyond float64 range", a: json.Number("1e400"), b: 1, ok: false},
		{name: "not a literal", a: json.Number("abc"), b: 1, ok: false},
		{name: "not a number", a: "1", b: 1, ok: false},
		{name: "a pointer is not a number", a: new(int64(1)), b: 1, ok: false},
		{name: "NaN", a: math.NaN(), b: 1.0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := CompareNumbers(tt.a, tt.b)
			assert.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

type namedFloat float64

type level int

// An integer is one value however a literal writes it: CompareNumbers and
// NormalizeInt read it alike, at the edges of both 64-bit domains.
func TestCompareNumbers_IntegerLiteralsAreExact(t *testing.T) {
	values := []any{
		int64(math.MinInt64), int64(math.MinInt64 + 1), int64(-9007199254740993), int64(-1), int64(0),
		int64(1), int64(9007199254740993), int64(math.MaxInt64),
		uint64(1 << 63), uint64(math.MaxUint64 - 1), uint64(math.MaxUint64),
	}
	for _, v := range values {
		plain := fmt.Sprint(v)
		for _, literal := range integerSpellings(plain) {
			t.Run(literal, func(t *testing.T) {
				c, ok := CompareNumbers(json.Number(literal), v)
				require.True(t, ok)
				assert.Equal(t, 0, c, "against %T", v)
				c, ok = CompareNumbers(json.Number(literal), json.Number(plain))
				require.True(t, ok)
				assert.Equal(t, 0, c, "against %s", plain)

				var normalized any
				var err error
				_, unsigned := v.(uint64)
				if unsigned {
					normalized, err = NormalizeUint(json.Number(literal), reflect.Uint64)
				} else {
					normalized, err = NormalizeInt(json.Number(literal), reflect.Int64)
				}
				require.NoError(t, err)
				assert.Equal(t, v, normalized)
			})
		}
	}
}

// integerSpellings writes an integer's decimal text as a JSON literal in
// plain, fraction and exponent form.
func integerSpellings(plain string) []string {
	sign, digits := "", plain
	if plain[0] == '-' {
		sign, digits = "-", plain[1:]
	}
	out := []string{plain, plain + ".0", plain + ".000", plain + "e0", plain + "E+0"}
	if digits != "0" { // a zero takes no digit after its leading one
		out = append(out, plain+"0e-1", plain+"00E-2")
	}
	if len(digits) > 1 {
		trimmed := strings.TrimRight(digits[1:], "0")
		out = append(out, fmt.Sprintf("%s%c.%se%d", sign, digits[0], cmp.Or(trimmed, "0"), len(digits)-1))
	}
	return out
}

func TestIsNumber_AgreesWithCompareNumbers(t *testing.T) {
	for _, v := range []any{
		int8(1), uint16(2), 3, int64(4), uint64(5), float32(1.5), 2.5,
		level(3), namedInt(4), namedFloat(1.5), textCount(6), json.Number("7"),
	} {
		assert.True(t, IsNumber(v), "%T", v)
		_, ok := CompareNumbers(v, 1)
		assert.True(t, ok, "%T", v)
	}
	for _, v := range []any{nil, "1", true, new(int64(1)), []int{1}, time.Time{}, uintptr(1)} {
		assert.False(t, IsNumber(v), "%T", v)
		_, ok := CompareNumbers(v, 1)
		assert.False(t, ok, "%T", v)
	}
}

type textCount int64

func (c textCount) MarshalText() ([]byte, error) {
	data := []byte(fmt.Sprint(int64(c)))
	return data, nil
}

// Comparison is on the keyset and membership paths, where most operands
// are not numbers: probing one must not allocate, nor reading a fractional
// literal, nor comparing an integer with a float.
func TestCompareNumbers_DoesNotAllocate(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, pair := range [][2]any{
		{"2026-01-02T03:04:05.000000000Z", "2026-01-03T03:04:05.000000000Z"},
		{stamp, stamp},
		{true, false},
		{json.Number("1.25"), json.Number("1.5")},
		{int64(3), 2.5},
		{uint64(math.MaxUint64), 1.5},
		{json.Number("9007199254740993.0"), int64(9007199254740993)},
		{level(3), namedFloat(2.5)},
	} {
		allocs := testing.AllocsPerRun(100, func() { CompareNumbers(pair[0], pair[1]) })
		assert.Zero(t, allocs, "%T vs %T", pair[0], pair[1])
	}
}

func TestStdlibJSONDecodePreservesNumbers(t *testing.T) {
	var v map[string]any
	require.NoError(t, StdlibJSON{}.Decode([]byte(`{"n": 9007199254740993, "f": 1.5}`), &v))
	assert.Equal(t, json.Number("9007199254740993"), v["n"])
	assert.Equal(t, json.Number("1.5"), v["f"])

	var s struct{ N int8 }
	assert.Error(t, StdlibJSON{}.Decode([]byte(`{"N": 128}`), &s), "typed decode must range-check")
	assert.Error(t, StdlibJSON{}.Decode([]byte(`{"n": 1} {"n": 2}`), &v), "trailing data must be rejected")
	assert.Error(t, StdlibJSON{}.Decode([]byte(`{"n": 1} x`), &v), "trailing garbage must be rejected")
	assert.NoError(t, StdlibJSON{}.Decode([]byte("{\"n\": 1}\n  "), &v), "trailing whitespace is fine")
}

func TestNormalizeScalar(t *testing.T) {
	ts := time.Date(2026, 4, 1, 2, 0, 0, 500, time.FixedZone("x", 2*3600))
	tests := []struct {
		name    string
		dt      FieldType
		kind    reflect.Kind
		in      any
		want    any
		wantErr bool
	}{
		{name: "uuid canonicalized", dt: FieldTypeUUID, in: "0190A000-0000-7000-8000-00000000000A", want: "0190a000-0000-7000-8000-00000000000a"},
		{name: "uuid malformed", dt: FieldTypeUUID, in: "not-a-uuid", wantErr: true},
		{name: "timestamp to UTC", dt: FieldTypeTimestamp, in: "2026-04-01T02:00:00+02:00", want: "2026-04-01T00:00:00.000000000Z"},
		{name: "time.Time accepted", dt: FieldTypeTimestamp, in: ts, want: "2026-04-01T00:00:00.000000500Z"},
		{name: "pointer dereferenced", dt: FieldTypeInt, kind: reflect.Int64, in: new(int64(5)), want: int64(5)},
		{name: "number is not a string", dt: FieldTypeString, in: json.Number("5"), wantErr: true},
		{name: "null scalar rejected", dt: FieldTypeString, in: nil, wantErr: true},
		{name: "json passes through", dt: FieldTypeJSON, in: map[string]any{"a": json.Number("1")}, want: map[string]any{"a": json.Number("1")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeScalar(tt.dt, tt.kind, tt.in)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A document's integer beyond 64 bits is one refusal however it is
// written: with its digits, with an exponent, or with a fraction of zeros.
func TestNormalizeJSON_IntegerBeyond64BitsOneRefusal(t *testing.T) {
	for _, s := range []string{"100000000000000000000", "1e20", "1.0e20", "-1e20", "1.5e300", "18446744073709551616"} {
		t.Run(s, func(t *testing.T) {
			_, err := NormalizeJSON(json.Number(s))
			assert.EqualError(t, err, "integer "+s+" exceeds 64 bits")
		})
	}
	got, err := NormalizeJSON(json.Number("1e19"))
	require.NoError(t, err)
	assert.Equal(t, uint64(10000000000000000000), got, "an exponent within 64 bits is the integer")
}

// Every reader of a number literal takes the JSON grammar and nothing
// wider: strconv and math/big alone would read each of these.
func TestNumberGrammar_EveryReaderRefusesGoLiterals(t *testing.T) {
	for _, s := range []string{
		"0x1e1", "0X10", ".5e1", "+7", "007.0", "007", "0b11e0", "0o17", "0x1p-2", "1_0", ".5", "5.",
		"1e", "1e+", "-", "", " 1", "1 ", "NaN", "Inf", "-Infinity", "1/2", "１",
	} {
		t.Run(s, func(t *testing.T) {
			n := json.Number(s)
			_, ok := scanNumber(s)
			assert.False(t, ok, "scanNumber")
			_, err := NormalizeInt(n, reflect.Int64)
			assert.Error(t, err, "NormalizeInt")
			_, err = NormalizeUint(n, reflect.Uint64)
			assert.Error(t, err, "NormalizeUint")
			_, err = NormalizeFloat(n, reflect.Float64)
			assert.Error(t, err, "NormalizeFloat")
			_, err = NormalizeJSON(n)
			assert.Error(t, err, "NormalizeJSON")
			_, ok = CompareNumbers(n, 1)
			assert.False(t, ok, "CompareNumbers")
			_, err = DecimalText(n)
			assert.Error(t, err, "DecimalText")
			_, err = FromWire(WireString, FieldTypeInt, s)
			assert.Error(t, err, "FromWire")
			assert.False(t, PortableDecimal(s), "PortableDecimal")
		})
	}
}

func TestNumberGrammar_JSONLiteralsKeepTheirValue(t *testing.T) {
	tests := []struct {
		literal string
		integer int64 // the literal's value when it is integral
		ok      bool  // whether the literal is an integer
		float   float64
	}{
		{literal: "0", ok: true, float: 0},
		{literal: "-0", ok: true, float: math.Copysign(0, -1)},
		{literal: "7", integer: 7, ok: true, float: 7},
		{literal: "-7", integer: -7, ok: true, float: -7},
		{literal: "1.0", integer: 1, ok: true, float: 1},
		{literal: "1e3", integer: 1000, ok: true, float: 1000},
		{literal: "1E+3", integer: 1000, ok: true, float: 1000},
		{literal: "2500e-3", float: 2.5},
		{literal: "0.5", float: 0.5},
		{literal: "-0.25e1", float: -2.5},
	}
	for _, tt := range tests {
		t.Run(tt.literal, func(t *testing.T) {
			n := json.Number(tt.literal)
			_, scanned := scanNumber(tt.literal)
			assert.True(t, scanned)
			got, err := NormalizeInt(n, reflect.Int64)
			if tt.ok {
				require.NoError(t, err)
				assert.Equal(t, tt.integer, got)
			} else {
				assert.Error(t, err)
			}
			f, err := NormalizeFloat(n, reflect.Float64)
			require.NoError(t, err)
			assert.Equal(t, tt.float, f)
			_, err = DecimalText(n)
			assert.NoError(t, err)
		})
	}
}
