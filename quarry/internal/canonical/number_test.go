//go:build unit

package canonical

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A number's form is one spelling of its value with every significant digit,
// at most maxPaddedZeros longer than the literal, whatever its exponent.
func TestNumberForm(t *testing.T) {
	big := "1" + strings.Repeat("0", 20) // 10^20, past int64 arithmetic
	zeros := strings.Repeat("0", maxPaddedZeros)
	for _, tc := range []struct{ literal, want string }{
		{"0", "0"},
		{"-0", "0"},
		{"0.0", "0"},
		{"-0.00e1", "0"},
		{"0e-1001", "0"},
		{"0e1001", "0"},
		{"1", "1"},
		{"1.0", "1"},
		{"10e-1", "1"},
		{"1.0e1", "10"},
		{"100", "100"},
		{"1e2", "100"},
		{"10e1", "100"},
		{"1E+2", "100"},
		{"1e002", "100"},
		{"-100", "-100"},
		{"15.0", "15"},
		{"1.50e1", "15"},
		{"-1.50", "-1.5"},
		{"0.001", "0.001"},
		{"1E-3", "0.001"},
		{"0.0010", "0.001"},
		{"0.000001", "0.000001"},
		{"0.0000015", "0.0000015"},
		{"0.0000001", "1e-7"},
		{"0.00000015", "1.5e-7"},
		{"12.5e-9", "1.25e-8"},
		{"9007199254740993", "9007199254740993"},
		{"9007199254740993e1", "90071992547409930"},
		{"18446744073709551616.0", "18446744073709551616"},
		{"1234567890.12345678901234567890", "1234567890.1234567890123456789"},
		{"0.1000000000000000000000000001", "0.1000000000000000000000000001"},
		{"1e21", "1" + strings.Repeat("0", 21)},
		{"1.5e21", "15" + strings.Repeat("0", 20)},
		{"1e100", "1" + zeros},
		{"1e101", "1e+101"},
		{"12e101", "1.2e+102"},
		{"1" + zeros + "0", "1e+101"},
		{"1" + zeros + "0.0", "1e+101"},
		{"1" + zeros + "01", "1" + zeros + "01"},
		{"0.1e-999", "1e-1000"},
		{"1e100000", "1e+100000"},
		{"1e" + big, "1e+" + big},
		{"0.001e" + big, "1e+" + strings.Repeat("9", 18) + "97"},
		{"1000e-" + big, "1e-" + strings.Repeat("9", 18) + "97"},
		{"1e-" + big, "1e-" + big},
		{"1.0e-" + big, "1e-" + big},
		{"1.001e1" + strings.Repeat("0", 17), "1.001e+1" + strings.Repeat("0", 17)},
		{"-12.5e-" + strings.Repeat("9", 25), "-1.25e-" + strings.Repeat("9", 24) + "8"},
	} {
		t.Run(tc.literal[:min(len(tc.literal), 40)], func(t *testing.T) {
			got := numberForm(json.Number(tc.literal))
			assert.Equal(t, tc.want, string(got))
			assert.Equal(t, got, numberForm(got), "the form of a form is itself")
			assert.True(t, json.Valid([]byte(got)), "%s is a JSON number", got)
			assert.LessOrEqual(t, len(got), len(tc.literal)+maxPaddedZeros+1)
		})
	}
}

// A float64 and an integer keep the spelling encoding/json writes them in,
// so the documents a create marshals from Go values are in their form
// already, up to the 1e21 where encoding/json turns to an exponent.
func TestNumberForm_IsHowGoNumbersAreWritten(t *testing.T) {
	for _, v := range []any{
		0.1, 1.5, -2.25, 100.0, 1e20, 123456789012345680000.0, 1e-6, 1.5e-6, 1e-7, 1.2345e-10,
		math.Pi, math.SmallestNonzeroFloat64, float32(0.1), int64(math.MaxInt64), int64(math.MinInt64), uint64(math.MaxUint64),
	} {
		written, err := json.Marshal(v)
		require.NoError(t, err)
		assert.Equal(t, json.Number(written), numberForm(json.Number(written)))
	}
}
