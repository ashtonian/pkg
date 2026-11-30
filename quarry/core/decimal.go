package core

import (
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
)

// Decimal is an exact decimal number, Coefficient × 10^Exponent: the method
// set of github.com/shopspring/decimal.Decimal. A Go type with it is a
// decimal field (FieldTypeDecimal), recognized by shape so this package
// depends on no decimal library; a decimal type with another method set
// declares its column with `storage:"scalar:decimal"`.
type Decimal interface {
	Coefficient() *big.Int
	Exponent() int32
}

var decimalInterface = reflect.TypeFor[Decimal]()

// IsDecimalType reports a decimal type: a named type whose value or pointer
// has the Decimal method set.
func IsDecimalType(t reflect.Type) bool {
	name := t.Name()
	if name == "" {
		return false
	}
	known, ok := decimalTypes.Load(t)
	if ok {
		is, _ := known.(bool) // only bools are stored
		return is
	}
	is := t.Implements(decimalInterface) || reflect.PointerTo(t).Implements(decimalInterface)
	decimalTypes.Store(t, is)
	return is
}

// decimalTypes caches IsDecimalType's method-set check per named type.
var decimalTypes sync.Map // reflect.Type -> bool

// MaxDecimalDigits bounds the digits of a decimal's plain notation, the
// "0" before the point of a fraction included: PostgreSQL's limit on a
// declared numeric precision. A short exponent literal ("1e999999") would
// otherwise render, bind and compare a million digits.
const MaxDecimalDigits = 1000

// DecimalText is v's canonical decimal text: plain notation, no exponent,
// no leading zeros, no trailing fractional zeros, and "0" for a zero of
// either sign. One value has one text, so equal decimals have equal text
// ("1.50", "1.5e0" and 1.5 are all "1.5").
//
// It accepts a JSON number or a string in the JSON number grammar (the wire
// form of shopspring's decimal is a string), any Go integer, a finite float
// (its shortest decimal form, as strconv formats it), a Decimal, and a type
// whose text (encoding.TextMarshaler) is a decimal. Hexadecimal, fractions,
// NaN, infinities, a leading "+" or "." and anything with more than
// MaxDecimalDigits digits in plain notation are errors.
func DecimalText(v any) (string, error) {
	v, err := Deref(v)
	if err != nil {
		return "", err
	}
	switch d := v.(type) {
	case string:
		var decimalText string
		decimalText, err = parseDecimal(d)
		return decimalText, err
	case json.Number:
		var decimalText string
		decimalText, err = parseDecimal(string(d))
		return decimalText, err
	case Decimal:
		var decimalText string
		decimalText, err = partsDecimal(d.Coefficient(), d.Exponent())
		return decimalText, err
	case float64:
		var decimalText string
		decimalText, err = floatDecimal(d, 64)
		return decimalText, err
	case float32:
		var decimalText string
		decimalText, err = floatDecimal(float64(d), 32)
		return decimalText, err
	case nil:
		err = errors.New("expected a decimal, got null")
		return "", err
	}
	rv := reflect.ValueOf(v)
	rvType := rv.Type()
	if IsDecimalType(rvType) {
		// IsDecimalType admits a type whose pointer has the method set.
		d, ok := addressable(rv).Interface().(Decimal)
		if ok {
			var decimalText string
			decimalText, err = partsDecimal(d.Coefficient(), d.Exponent())
			return decimalText, err
		}
	}
	tm, ok := textMarshalerOf(v)
	if ok {
		b, err := tm.MarshalText()
		if err != nil {
			err = fmt.Errorf("marshal %s: %w", gowalker.TypeText(reflect.TypeOf(v)), err)
			return "", err
		}
		decimalText, err := parseDecimal(string(b))
		return decimalText, err
	}
	kind := rv.Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		decimalText := strconv.FormatInt(rv.Int(), 10)
		return decimalText, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		decimalText := strconv.FormatUint(rv.Uint(), 10)
		return decimalText, nil
	case reflect.Float32, reflect.Float64:
		decimalText, floatDecimalErr := floatDecimal(rv.Float(), rv.Type().Bits())
		return decimalText, floatDecimalErr
	case reflect.String:
		decimalText, parseDecimalErr := parseDecimal(rv.String())
		return decimalText, parseDecimalErr
	}
	err = fmt.Errorf("expected a decimal number or numeric string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
	return "", err
}

// CompareDecimals compares two decimals exactly, returning -1, 0 or +1.
// Each operand is anything DecimalText accepts, pointers dereferenced; ok is
// false when either is not a decimal.
func CompareDecimals(a, b any) (cmp int, ok bool) {
	x, err := DecimalText(a)
	if err != nil {
		return 0, false
	}
	y, err := DecimalText(b)
	if err != nil {
		return 0, false
	}
	cmp = compareDecimalText(x, y)
	return cmp, true
}

// CompareDecimalTexts orders x and y, two canonical decimal texts
// (DecimalText), by value, returning -1, 0 or +1. Neither is read again,
// so a reader that holds its decimals as canonical text compares them
// without parsing either.
func CompareDecimalTexts(x, y string) int {
	compareDecimalTexts := compareDecimalText(x, y)
	return compareDecimalTexts
}

// ParseDecimal is DecimalText of s, a decimal in the JSON number grammar:
// the same text or the same error, with s never boxed. Text already
// canonical is returned as it is.
func ParseDecimal(s string) (string, error) {
	decimal, err := parseDecimal(s)
	return decimal, err
}

// compareDecimalText orders two canonical decimal texts: by sign, then by
// magnitude, inverted for negatives.
func compareDecimalText(x, y string) int {
	xneg, yneg := strings.HasPrefix(x, "-"), strings.HasPrefix(y, "-")
	switch {
	case xneg && !yneg:
		return -1
	case !xneg && yneg:
		return 1
	case xneg:
		decimalText := compareMagnitude(y[1:], x[1:])
		return decimalText
	}
	decimalText := compareMagnitude(x, y)
	return decimalText
}

// compareMagnitude orders two unsigned canonical texts. Their integer parts
// carry no leading zeros, so the longer is the greater; equal lengths
// compare digit by digit, then the fractions, whose last digit is never
// zero, so a fraction that is a prefix of the other is the smaller.
func compareMagnitude(x, y string) int {
	xi, xf, _ := strings.Cut(x, ".")
	yi, yf, _ := strings.Cut(y, ".")
	c := cmp.Compare(len(xi), len(yi))
	if c != 0 {
		return c
	}
	c = strings.Compare(xi, yi)
	if c != 0 {
		return c
	}
	magnitude := strings.Compare(xf, yf)
	return magnitude
}

// parseDecimal reads s, a JSON number literal (scanNumber), into canonical
// text.
func parseDecimal(s string) (string, error) {
	lit, ok := scanNumber(s)
	if !ok {
		err := fmt.Errorf("%q is not a decimal number", s)
		return "", err
	}
	if !lit.exponentFitsInt32() {
		err := errExponentBeyondInt32(s)
		return "", err
	}
	exp := lit.exponent()
	if lit.exp == "" && !strings.HasSuffix(lit.fracDigits, "0") && !(lit.neg && lit.intDigits == "0" && lit.fracDigits == "") {
		// Already canonical: the grammar admits no leading zeros.
		if len(lit.intDigits)+len(lit.fracDigits) > MaxDecimalDigits {
			err := fmt.Errorf("%q has more than %d digits", s, MaxDecimalDigits)
			return "", err
		}
		return s, nil
	}
	text, ok := renderDecimal(lit.neg, lit.intDigits, lit.fracDigits, exp)
	if !ok {
		err := fmt.Errorf("%q has more than %d digits", s, MaxDecimalDigits)
		return "", err
	}
	return text, nil
}

// partsDecimal renders coefficient × 10^exponent.
func partsDecimal(coefficient *big.Int, exponent int32) (string, error) {
	if coefficient == nil {
		err := errors.New("decimal has no coefficient")
		return "", err
	}
	digits := coefficient.String()
	neg := strings.HasPrefix(digits, "-")
	if neg {
		digits = digits[1:]
	}
	text, ok := renderDecimal(neg, digits, "", int64(exponent))
	if !ok {
		err := fmt.Errorf("%se%d has more than %d digits", coefficient, exponent, MaxDecimalDigits)
		return "", err
	}
	return text, nil
}

// errNonFiniteDecimal refuses a NaN or an infinity a canonical decimal text
// is asked of.
var errNonFiniteDecimal = errors.New("decimal must be finite")

// floatDecimal renders a finite float's shortest decimal at its precision
// (bits 32 or 64).
func floatDecimal(f float64, bits int) (string, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", errNonFiniteDecimal
	}
	decimal, err := parseDecimal(strconv.FormatFloat(f, 'g', -1, bits))
	return decimal, err
}

// renderDecimal renders the digits intPart‖frac with the point after
// len(intPart)+exp of them, in canonical plain notation; ok is false when
// that takes more than MaxDecimalDigits digits.
func renderDecimal(neg bool, intPart, frac string, exp int64) (text string, ok bool) {
	n := len(intPart) + len(frac)
	digit := func(k int) byte {
		if k < len(intPart) {
			digit := intPart[k]
			return digit
		}
		digit := frac[k-len(intPart)]
		return digit
	}
	lead := 0
	for lead < n && digit(lead) == '0' {
		lead++
	}
	if lead == n {
		return "0", true
	}
	trail := n
	for digit(trail-1) == '0' {
		trail--
	}
	sig := trail - lead
	// point is the point's place among the significant digits: before the
	// first when 0, after the last when sig.
	point := int64(len(intPart)) + exp - int64(lead)
	var width int64
	switch {
	case point <= 0:
		width = 1 - point + int64(sig) // "0." and the zeros before the digits
	case point >= int64(sig):
		width = point // the digits and trailing zeros
	default:
		width = int64(sig)
	}
	if width > MaxDecimalDigits {
		return "", false
	}
	var b strings.Builder
	b.Grow(int(width) + 2)
	if neg {
		b.WriteByte('-')
	}
	writeDigits := func(from, to int) {
		for k := from; k < to; k++ {
			b.WriteByte(digit(k))
		}
	}
	switch {
	case point <= 0:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", int(-point)))
		writeDigits(lead, trail)
	case point >= int64(sig):
		writeDigits(lead, trail)
		b.WriteString(strings.Repeat("0", int(point)-sig))
	default:
		writeDigits(lead, lead+int(point))
		b.WriteByte('.')
		writeDigits(lead+int(point), trail)
	}
	text = b.String()
	return text, true
}

func isDigit(c byte) bool {
	ok := '0' <= c && c <= '9'
	return ok
}

// addressable returns a pointer to a copy of v, whose pointer methods it
// then has.
func addressable(v reflect.Value) reflect.Value {
	p := reflect.New(v.Type())
	p.Elem().Set(v)
	return p
}

// textMarshalerOf returns v's MarshalText, on the value or, for a value
// whose pointer has it, on a pointer to a copy.
func textMarshalerOf(v any) (encoding.TextMarshaler, bool) {
	tm, ok := v.(encoding.TextMarshaler)
	if ok {
		return tm, true
	}
	rv := reflect.ValueOf(v)
	matched := !rv.IsValid() || !reflect.PointerTo(rv.Type()).Implements(textMarshalerType)
	if matched {
		return nil, false
	}
	tm, ok = addressable(rv).Interface().(encoding.TextMarshaler)
	return tm, ok
}
