package decode

import (
	"math"
	"reflect"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

// shortTexts is every text of up to length characters of alphabet.
func shortTexts(alphabet string, length int) []string {
	texts := []string{""}
	last := texts
	for range length {
		var longer []string
		for _, text := range last {
			for _, c := range alphabet {
				longer = append(longer, text+string(c))
			}
		}
		texts = append(texts, longer...)
		last = longer
	}
	return texts
}

// The rules for an integer's text, written as the patterns they are.
func TestIntegerText(t *testing.T) {
	leadingZeros := regexp.MustCompile(`^([+-]?)(?:0_?)+([0-9][0-9_]*)$`)
	bareDigits := regexp.MustCompile(`^[0-9][0-9_]*$`)
	var decimal, octal []string
	for _, text := range shortTexts("+-0_19x", 6) {
		got, want := DecimalText(text), leadingZeros.ReplaceAllString(text, "$1$2")
		if got != want {
			decimal = append(decimal, text)
		}
		got, want = OctalText(text), text
		if bareDigits.MatchString(text) {
			want = "0o" + text
		}
		if got != want {
			octal = append(octal, text)
		}
	}
	assert.Empty(t, decimal)
	assert.Empty(t, octal)
}

func TestSetFloat_TakesOnlyIntegersItHoldsExactly(t *testing.T) {
	integers := []uint64{0, 1, 3, 1 << 24, 1<<24 + 1, 1<<24 + 2, 1 << 53, 1<<53 + 1, 1<<53 + 2, 1 << 63, math.MaxInt64, math.MaxUint64, math.MaxUint64 - 2047}
	for _, n := range integers {
		var wide float64
		reason := setFloat(reflect.ValueOf(n), reflect.ValueOf(&wide).Elem())
		exact := n < math.MaxUint64-2046 && uint64(float64(n)) == n
		assert.Equal(t, exact, reason == "", "%d as a float64", n)

		var narrow float32
		reason = setFloat(reflect.ValueOf(n), reflect.ValueOf(&narrow).Elem())
		exact = n < math.MaxUint64-2046 && float32(n) < 1<<63 && uint64(float32(n)) == n || n == 1<<63
		assert.Equal(t, exact, reason == "", "%d as a float32", n)
	}
	var wide float64
	reason := setFloat(reflect.ValueOf(int64(math.MinInt64)), reflect.ValueOf(&wide).Elem())
	assert.Empty(t, reason)
	assert.InDelta(t, -float64(1<<63), wide, 0)
}
