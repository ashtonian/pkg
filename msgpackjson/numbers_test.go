package msgpackjson

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	wire "github.com/vmihailenco/msgpack/v5"
)

// A number literal means the same in both formats: a receiver gets what
// decoding the JSON text gives it, or Marshal refuses the literal rather than
// change its value.
func TestNumbersMatchJSON(t *testing.T) {
	type targets struct {
		Any     any
		Float   float64
		Int     int64
		Uint    uint64
		IntErr  bool
		UintErr bool
	}
	decode := func(unmarshal func([]byte, any) error, data []byte) targets {
		var got targets
		err := unmarshal(data, &got.Any)
		if err != nil {
			t.Fatalf("into any: %v", err)
		}
		err = unmarshal(data, &got.Float)
		if err != nil {
			t.Fatalf("into float64: %v", err)
		}
		got.IntErr = unmarshal(data, &got.Int) != nil
		got.UintErr = unmarshal(data, &got.Uint) != nil
		return got
	}
	for _, tt := range []struct {
		literal string
		refused bool
	}{
		{"9007199254740993", false},
		{"9007199254740993.0", true},
		{"9.007199254740993e15", true},
		{"1e3", false},
		{"1000.0", false},
		{"-1e3", false},
		{"9007199254740992.0", false}, // 2^53, which float64 holds
		{"9007199254740994e0", false}, // 2^53+2, which float64 holds
		{"-9007199254740993.0", true},
		{"9223372036854775807.0", true}, // int64 max
		{"-9223372036854775808.0", false},
		{"9223372036854775808.0", false},  // 2^63, which float64 holds
		{"18446744073709551615e0", true},  // uint64 max
		{"18446744073709551616.0", false}, // 2^64, outside the 64-bit range
		{"18446744073709552000", false},   // 2^64 as encoding/json writes the float64
		{"-100000000000000000000", false}, // -1e20 as encoding/json writes it
		{"18446744073709551616", true},    // 2^64 spelled exactly: a json.Number would keep it
		{"100000000000000000001", true},
		{"-9223372036854775808", false}, // int64 min
		{"-9223372036854775809", true},
		{"1.8446744073709551617e19", false}, // outside the range: a float over both
		{"6.02e23", false},
		{"0.1", false},
		{"1.5", false},
		{"0.0", false},
		{"-0", false},
		{"1e-400", false},
		{"0e99999999999999999999", false},
		{"1e-99999999999999999999", false},
	} {
		t.Run(tt.literal, func(t *testing.T) {
			data, err := Marshal(json.Number(tt.literal))
			if tt.refused {
				if err == nil {
					t.Fatal("encoded a value float64 cannot hold exactly")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want, got := decode(json.Unmarshal, []byte(tt.literal)), decode(Unmarshal, data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("decodes %+v, JSON %+v", got, want)
			}
		})
	}
}

// Every finite float64 decodes to itself, including those encoding/json writes
// in integer syntax beyond the 64-bit range.
func TestEncodesEveryFloat64(t *testing.T) {
	for _, f := range []float64{1e20, -1e20, 1 << 64, math.MaxFloat64, -math.MaxFloat64, 1e21, 9.999999999999999e20, math.SmallestNonzeroFloat64, 0.5} {
		data, err := Marshal(struct{ N float64 }{f})
		if err != nil {
			t.Fatalf("%v: %v", f, err)
		}
		var got struct{ N float64 }
		err = Unmarshal(data, &got)
		if err != nil || got.N != f {
			t.Fatalf("%v decoded as %v, %v", f, got.N, err)
		}
	}
}

// MessagePack has one negative zero, the float encoding/json writes as -0,
// an integer syntax: -0.0 decodes like it, so an integer target accepts 0
// where JSON refuses -0.0. The value is the same.
func TestNegativeZero(t *testing.T) {
	data, err := Marshal(map[string]json.Number{"N": "-0.0"})
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ N float64 }
	var i struct{ N int64 }
	err = Unmarshal(data, &f)
	if err != nil || !math.Signbit(f.N) || f.N != 0 {
		t.Fatalf("float64 %v, %v", f.N, err)
	}
	err = Unmarshal(data, &i)
	if err != nil || i.N != 0 {
		t.Fatalf("int64 %v, %v", i.N, err)
	}
}

// A float from another MessagePack peer stays a float: integer targets
// refuse an integral one, as they refuse 1000.0 in JSON.
func TestDecodesFloatsAsFloats(t *testing.T) {
	for _, tt := range []struct {
		value   any
		wantInt bool
	}{
		{float64(1000), false},
		{float32(1000), false},
		{float64(1.5), false},
		{math.Copysign(0, -1), true}, // encoding/json writes -0
		{int64(1000), true},
	} {
		data, err := wire.Marshal(map[string]any{"N": tt.value})
		if err != nil {
			t.Fatal(err)
		}
		var i struct{ N int64 }
		var f struct{ N float64 }
		err = Unmarshal(data, &f)
		if err != nil {
			t.Fatalf("%T(%v) into float64: %v", tt.value, tt.value, err)
		}
		got := Unmarshal(data, &i) == nil
		if got != tt.wantInt {
			t.Fatalf("%T(%v) decodes into int64: %v, want %v", tt.value, tt.value, got, tt.wantInt)
		}
	}
}

// A float's value arrives, not how its text was spelled.
func TestNumberSpelling(t *testing.T) {
	for literal, want := range map[string]json.Number{"12.50": "12.5", "1e3": "1000.0", "1000.0": "1000.0", "1E300": "1e+300", "-0": "-0", "9007199254740993": "9007199254740993"} {
		data, err := Marshal(json.Number(literal))
		if err != nil {
			t.Fatal(err)
		}
		var number json.Number
		var raw json.RawMessage
		numberErr, rawErr := Unmarshal(data, &number), Unmarshal(data, &raw)
		if numberErr != nil || rawErr != nil || number != want || string(raw) != string(want) {
			t.Errorf("%s: number %s, %v; raw message %s, %v", literal, number, numberErr, raw, rawErr)
		}
	}
}
