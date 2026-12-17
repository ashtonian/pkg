package canonical

import (
	"encoding/json"
	"strconv"
	"strings"
)

// maxPaddedZeros is the most zeros numberForm writes after an integer's
// last nonzero digit: past any integer a program counts with, and few
// enough that a short literal of a large exponent stays short.
const maxPaddedZeros = 100

// maxLeadingZeros is the most zeros numberForm writes between the point and
// a fraction's first nonzero digit, as encoding/json writes a float64: 1e-6
// is 0.000001, and 1e-7 is 1e-7.
const maxLeadingZeros = 5

// numberForm is literal, a JSON number as written, in the one spelling
// every literal of its value shares, as jsonb's equality holds two numbers
// equal: 1, 1.0 and 10e-1 are 1, and -0 is 0. No digit of the value is
// rounded, whatever its length.
//
// It is the spelling encoding/json gives a float64 and an integer, carried
// to any number of digits: plain notation, so that an integer reads back
// into a Go integer and SQLite's json_extract reads it as an INTEGER, and
// for a fraction below 1e-6 one digit before the point and an exponent
// (1.5e-7). An integer ending in more than maxPaddedZeros zeros takes the
// exponent too (1e+400). A float64 from 1e21 up, which encoding/json writes
// with one, stays in plain notation, as the integer it is.
//
// The form is built from the literal's parts: it is at most maxPaddedZeros
// longer, so 1e100000 costs what its text costs and an exponent of any size
// compares exactly.
func numberForm(literal json.Number) json.Number {
	text := string(literal)
	unsigned := strings.TrimPrefix(text, "-")
	mantissa, exp := unsigned, ""
	e := strings.IndexAny(unsigned, "eE")
	if e >= 0 {
		mantissa, exp = unsigned[:e], unsigned[e+1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	coefficient := strings.TrimLeft(whole+fraction, "0")
	digits := strings.TrimRight(coefficient, "0")
	if digits == "" {
		return "0"
	}
	sign := ""
	if unsigned != text {
		sign = "-"
	}
	// The value is digits * 10^power.
	power := parseInteger(exp).add(len(coefficient) - len(digits) - len(fraction))
	plain, ok := plainNumber(digits, power)
	if ok {
		form := json.Number(sign + plain)
		return form
	}
	form := json.Number(sign + scientificNumber(digits, power))
	return form
}

// plainNumber is digits * 10^power in plain notation, false where that
// takes more zeros than numberForm writes.
func plainNumber(digits string, power integer) (string, bool) {
	shift, ok := power.small()
	if !ok || shift > maxPaddedZeros {
		return "", false
	}
	if shift >= 0 {
		plain := digits + strings.Repeat("0", shift)
		return plain, true
	}
	point := len(digits) + shift
	if point > 0 {
		plain := digits[:point] + "." + digits[point:]
		return plain, true
	}
	if point < -maxLeadingZeros {
		return "", false
	}
	plain := "0." + strings.Repeat("0", -point) + digits
	return plain, true
}

// scientificNumber is digits * 10^power as one digit before the point and
// a signed exponent.
func scientificNumber(digits string, power integer) string {
	exponent := power.add(len(digits) - 1)
	sign := "+"
	if exponent.negative {
		sign = "-"
	}
	mantissa := digits[:1]
	if len(digits) > 1 {
		mantissa += "." + digits[1:]
	}
	scientific := mantissa + "e" + sign + exponent.digits
	return scientific
}

// integer is an integer of any size: its sign and its decimal digits
// without leading zeros, none for zero. A JSON number's exponent is one,
// and its arithmetic here is linear in the exponent's digits.
type integer struct {
	negative bool
	digits   string
}

// parseInteger is the integer text spells: an optional sign, then decimal
// digits, as a JSON number's exponent is written; "" is zero.
func parseInteger(text string) integer {
	digits := strings.TrimLeft(strings.TrimLeft(text, "+-"), "0")
	n := integer{negative: strings.HasPrefix(text, "-") && digits != "", digits: digits}
	return n
}

// smallDigits is the most digits an integer's int64 arithmetic takes: an
// integer of fewer digits plus a literal's length stays within int64.
const smallDigits = 18

// add is n + k, where k is at most a literal's length.
func (n integer) add(k int) integer {
	var sum integer
	if len(n.digits) < smallDigits {
		v := int64(0)
		if n.digits != "" {
			v, _ = strconv.ParseInt(n.digits, 10, 64) // at most 17 decimal digits
		}
		if n.negative {
			v = -v
		}
		v += int64(k)
		sum.negative = v < 0
		if sum.negative {
			v = -v
		}
		if v != 0 {
			sum.digits = strconv.FormatInt(v, 10)
		}
		return sum
	}
	// n is at least 10^17, which no literal's length reaches, so the sum
	// keeps n's sign.
	magnitude := uint64(k)
	if k < 0 {
		magnitude = uint64(-k)
	}
	sum.negative = n.negative
	if (k < 0) == n.negative {
		sum.digits = addDigits(n.digits, magnitude)
	} else {
		sum.digits = subtractDigits(n.digits, magnitude)
	}
	return sum
}

// small is n as an int, false for an integer of smallDigits digits or
// more, which no literal's length reaches.
func (n integer) small() (int, bool) {
	if len(n.digits) >= smallDigits {
		return 0, false
	}
	if n.digits == "" {
		return 0, true
	}
	v, _ := strconv.Atoi(n.digits) // at most 17 decimal digits
	if n.negative {
		v = -v
	}
	return v, true
}

// addDigits is the decimal digits of digits + k.
func addDigits(digits string, k uint64) string {
	b := []byte(digits)
	carry := k
	for i := len(b) - 1; i >= 0 && carry > 0; i-- {
		v := uint64(b[i]-'0') + carry
		b[i] = byte('0' + v%10)
		carry = v / 10
	}
	if carry > 0 {
		s := strconv.FormatUint(carry, 10) + string(b)
		return s
	}
	s := string(b)
	return s
}

// subtractDigits is the decimal digits of digits - k, where digits is
// greater than k.
func subtractDigits(digits string, k uint64) string {
	b := []byte(digits)
	borrow := uint64(0)
	for i := len(b) - 1; i >= 0 && (k > 0 || borrow > 0); i-- {
		take := k%10 + borrow
		k /= 10
		d := uint64(b[i] - '0')
		borrow = 0
		if d < take {
			d += 10
			borrow = 1
		}
		b[i] = byte('0' + d - take)
	}
	trimLeft := strings.TrimLeft(string(b), "0")
	return trimLeft
}
