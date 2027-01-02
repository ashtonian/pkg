package decode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/bits"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
)

//nolint:gochecknoglobals // immutable reflect types
var (
	DurationType = reflect.TypeFor[time.Duration]()
	// FileModeType is the one integer type whose text is octal.
	FileModeType   = reflect.TypeFor[fs.FileMode]()
	jsonNumberType = reflect.TypeFor[json.Number]()
)

// IsNumber reports the kinds that hold an integer or a float.
func IsNumber(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func isScalar(k reflect.Kind) bool {
	ok := k == reflect.Bool || IsNumber(k)
	return ok
}

// Finite reports a float that is neither NaN nor an infinity.
func Finite(f float64) bool {
	finite := !math.IsNaN(f) && !math.IsInf(f, 0)
	return finite
}

// Reasons a number is refused over its value. Each completes a sentence about
// it, as those of mismatch do.
const (
	outOfRange = "is out of range"
	notWhole   = "is not a whole number"
	notExact   = "cannot be held exactly"
)

// setScalar sets dst, a number, a bool or text, from the number or bool v, or
// says why dst holds no such value. Nothing is rounded to fit, except a float
// to a narrower one: 0.1 has no exact float32.
func setScalar(v, dst reflect.Value) error {
	t := dst.Type()
	given := v.Type()
	if given == t {
		dst.Set(v)
		return nil
	}
	reason := mismatch(v.Kind(), t)
	if reason != "" {
		err := newScalarError(v, t, reason)
		err.ofKind = true
		return err
	}
	target := formOf(t.Kind())
	switch target {
	case formBool:
		dst.SetBool(v.Bool())
	case formString: // a json.Number, the one text that takes a number
		dst.SetString(decimalNumber(v))
	case formInt:
		reason = setInt(v, dst)
	case formUint:
		reason = setUint(v, dst)
	case formFloat:
		reason = setFloat(v, dst)
	}
	if reason != "" {
		err := newScalarError(v, t, reason)
		return err
	}
	return nil
}

// mismatch is why t holds no number, or no bool, of kind k, whatever its
// value; "" when it holds some.
func mismatch(k reflect.Kind, t reflect.Type) string {
	isBool := k == reflect.Bool
	wantsBool := t.Kind() == reflect.Bool
	wantsText := t.Kind() == reflect.String && t != jsonNumberType
	switch {
	case wantsText && isBool:
		return "is a bool, not a string; quote it"
	case wantsText:
		return "is a number, not a string; quote it"
	case t == DurationType && isBool:
		return "is a bool, not a duration"
	case t == DurationType:
		return `has no unit; write a duration with one, such as "30s"`
	case isBool && !wantsBool:
		return "is a bool, not a number"
	case !isBool && wantsBool:
		return "is a number, not a bool; write true or false"
	}
	return ""
}

func setInt(v, dst reflect.Value) string {
	var n int64
	switch {
	case v.CanInt():
		n = v.Int()
	case v.CanUint():
		u := v.Uint()
		if u > math.MaxInt64 {
			return outOfRange
		}
		n = int64(u)
	default:
		f := v.Float()
		whole := math.Trunc(f)
		if f != whole { // NaN included
			return notWhole
		}
		if f < -(1<<63) || f >= 1<<63 {
			return outOfRange
		}
		n = int64(f)
	}
	if dst.OverflowInt(n) {
		return outOfRange
	}
	dst.SetInt(n)
	return ""
}

func setUint(v, dst reflect.Value) string {
	var n uint64
	switch {
	case v.CanInt():
		i := v.Int()
		if i < 0 {
			return outOfRange
		}
		n = uint64(i)
	case v.CanUint():
		n = v.Uint()
	default:
		f := v.Float()
		whole := math.Trunc(f)
		if f != whole { // NaN included
			return notWhole
		}
		if f < 0 || f >= 1<<64 {
			return outOfRange
		}
		n = uint64(f)
	}
	if dst.OverflowUint(n) {
		return outOfRange
	}
	dst.SetUint(n)
	return ""
}

func setFloat(v, dst reflect.Value) string {
	size := dst.Type().Bits()
	var f float64
	switch {
	case v.CanFloat():
		f = v.Float()
		// A float just past the greatest float32 rounds to it, and fits.
		narrowed := float64(float32(f))
		if size == 32 && Finite(f) && !Finite(narrowed) {
			return outOfRange
		}
	case v.CanInt():
		i := v.Int()
		magnitude := uint64(i)
		if i < 0 {
			magnitude = -magnitude
		}
		if !exactFloat(magnitude, size) {
			return notExact
		}
		f = float64(i)
	default:
		u := v.Uint()
		if !exactFloat(u, size) {
			return notExact
		}
		f = float64(u)
	}
	dst.SetFloat(f)
	return ""
}

// exactFloat reports whether a float of size bits holds n unrounded: whether
// the digits of n, from its first bit set to its last, fit the float's
// mantissa.
func exactFloat(n uint64, size int) bool {
	mantissa := 53
	if size == 32 {
		mantissa = 24
	}
	digits := bits.Len64(n) - bits.TrailingZeros64(n)
	ok := digits <= mantissa
	return ok
}

// decimalNumber is number v in decimal notation, with no exponent.
func decimalNumber(v reflect.Value) string {
	switch {
	case v.CanInt():
		text := strconv.FormatInt(v.Int(), 10)
		return text
	case v.CanUint():
		text := strconv.FormatUint(v.Uint(), 10)
		return text
	}
	text := strconv.FormatFloat(v.Float(), 'f', -1, 64)
	return text
}

// shortNumber is number or bool v as Go prints it.
func shortNumber(v reflect.Value) string {
	switch {
	case v.Kind() == reflect.Bool:
		text := strconv.FormatBool(v.Bool())
		return text
	case v.CanFloat():
		text := strconv.FormatFloat(v.Float(), 'g', -1, v.Type().Bits())
		return text
	}
	text := decimalNumber(v)
	return text
}

var (
	errEmptyText = errors.New("empty text")
	errNotFinite = errors.New("not a finite number")
)

// setFromText sets dst, a number or a bool, from text as its type reads one.
// An integer is decimal and an fs.FileMode octal, unless a 0x, 0o or 0b prefix
// says otherwise. Empty text, which is no number and no bool, is refused, and
// so are a float's NaN and infinities.
func setFromText(text string, dst reflect.Value) error {
	t := dst.Type()
	if t == DurationType {
		d, err := time.ParseDuration(text)
		if err != nil {
			err = durationError(err)
			return err
		}
		dst.SetInt(int64(d))
		return nil
	}
	if text == "" {
		err := &ParseError{Target: t, Err: errEmptyText}
		return err
	}
	err := parse(text, dst)
	if err != nil {
		err = &ParseError{Target: t, Err: withoutInput(err)}
		return err
	}
	return nil
}

// parse sets dst, a number or a bool, from text. Text that fails leaves it
// alone.
func parse(text string, dst reflect.Value) error {
	t := dst.Type()
	kind := formOf(t.Kind())
	switch kind {
	case formBool:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return err
		}
		dst.SetBool(b)
	case formInt:
		n, err := strconv.ParseInt(DecimalText(text), 0, t.Bits())
		if err != nil {
			return err
		}
		dst.SetInt(n)
	case formUint:
		digits := DecimalText(text)
		if t == FileModeType {
			digits = OctalText(text)
		}
		n, err := strconv.ParseUint(digits, 0, t.Bits())
		if err != nil {
			return err
		}
		dst.SetUint(n)
	case formFloat:
		f, err := strconv.ParseFloat(text, t.Bits())
		if err != nil {
			return err
		}
		if !Finite(f) {
			return errNotFinite
		}
		dst.SetFloat(f)
	}
	return nil
}

// withoutInput is err, strconv's, without the text it quotes.
func withoutInput(err error) error {
	quoting, ok := errors.AsType[*strconv.NumError](err)
	if !ok {
		return err
	}
	bare := fmt.Errorf("strconv.%s: %w", quoting.Func, quoting.Err)
	return bare
}

// durationError is err, time.ParseDuration's, without the text it quotes.
func durationError(err error) error {
	reason, _, _ := strings.Cut(err.Error(), ` "`)
	bare := errors.New(reason)
	return bare
}

// DecimalText is an integer's text without the leading zeros that make Go
// read it as octal: "0080" is "80". Any other text is itself.
func DecimalText(text string) string {
	sign := 0
	if text != "" && (text[0] == '+' || text[0] == '-') {
		sign = 1
	}
	digits := text[sign:]
	for strings.HasPrefix(digits, "0") {
		rest := strings.TrimPrefix(digits[1:], "_")
		if rest == "" || !isDigit(rest[0]) {
			break
		}
		digits = rest
	}
	if sign+len(digits) == len(text) || !isDigits(digits) {
		return text
	}
	decimal := text[:sign] + digits
	return decimal
}

// OctalText is a file mode's text as Go reads it in octal: "644" and "0644"
// are both 0o644. Any other text is itself.
func OctalText(text string) string {
	if text == "" || !isDigit(text[0]) || !isDigits(text) {
		return text
	}
	octal := "0o" + text
	return octal
}

func isDigit(c byte) bool {
	ok := c >= '0' && c <= '9'
	return ok
}

// isDigits reports text of digits and the underscores between them.
func isDigits(text string) bool {
	for i := range len(text) {
		if !isDigit(text[i]) && text[i] != '_' {
			return false
		}
	}
	return true
}

// ScalarError is a number or bool its target cannot hold. Its text quotes
// the value; Withheld is the text for a value that must not be shown.
type ScalarError struct {
	target reflect.Type
	value  string
	reason string // completes a sentence about the value
	ofKind bool   // reason holds for every value of the value's kind
}

func newScalarError(v reflect.Value, target reflect.Type, reason string) *ScalarError {
	e := &ScalarError{target: target, value: shortNumber(v), reason: reason}
	return e
}

func (e *ScalarError) Error() string {
	msg := fmt.Sprintf("does not decode into %s: %s %s", gowalker.TypeText(e.target), e.value, e.reason)
	return msg
}

// Withheld is the error's text without the value. ok is false when the
// reason depends on the value, and so tells something of it.
func (e *ScalarError) Withheld() (text string, ok bool) {
	if !e.ofKind {
		return "", false
	}
	text = fmt.Sprintf("does not decode into %s: it %s", gowalker.TypeText(e.target), e.reason)
	return text, true
}

// ParseError is text that is no number or bool of its target's type. It
// quotes no text.
type ParseError struct {
	Target reflect.Type
	Err    error
}

func (e *ParseError) Error() string {
	msg := fmt.Sprintf("cannot parse value as '%s': %s", e.Target, e.Err)
	return msg
}

func (e *ParseError) Unwrap() error { return e.Err }

// TypeError is a value of a type its target takes none of. It quotes no
// value.
type TypeError struct {
	Given  reflect.Type
	Target reflect.Type
}

func (e *TypeError) Error() string {
	msg := fmt.Sprintf("expected type '%s', got unconvertible type '%s'", gowalker.TypeText(e.Target), gowalker.TypeText(e.Given))
	return msg
}

// ShapeError is a value whose shape its target has no place for: a scalar for
// a struct, a list longer than its array. Its text may tell a list's length.
type ShapeError struct {
	Given reflect.Type
	text  string
}

func (e *ShapeError) Error() string { return e.text }
