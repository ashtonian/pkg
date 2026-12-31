package msgpackjson

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// maxExactInteger is the magnitude up to which a float64 holds every integer.
const maxExactInteger = 1 << 53

// appendNumber writes a JSON number literal. An integer literal becomes an
// integer, one with a fraction or exponent a float64, and a literal neither
// can carry unchanged is an error.
func appendNumber(buf []byte, literal string) ([]byte, error) {
	if strings.ContainsAny(literal, ".eE") || literal == "-0" {
		f, err := strconv.ParseFloat(literal, 64)
		if err != nil {
			err = fmt.Errorf("msgpackjson: number: %w", err)
			return buf, err
		}
		if !exactFloat(literal, f) {
			err = errors.New("msgpackjson: an integer written with a fraction or exponent has no exact float64 form; write it as an integer")
			return buf, err
		}
		buf = appendFloat(buf, f)
		return buf, nil
	}
	i, err := strconv.ParseInt(literal, 10, 64)
	if err == nil {
		buf = appendInt(buf, i)
		return buf, nil
	}
	u, err := strconv.ParseUint(literal, 10, 64)
	if err == nil {
		buf = appendUint(buf, u)
		return buf, nil
	}
	// encoding/json writes a float64 from 2^64 up to 1e21 in integer syntax,
	// so a MarshalJSON can return one. Only that float's own spelling is
	// sent as the float: it decodes to the same float64 over both codecs
	// and no integer target accepts it over either. Any other integer this
	// large would round, so it is refused.
	f, err := strconv.ParseFloat(literal, 64)
	spelling := strconv.FormatFloat(f, 'f', -1, 64)
	if err != nil || spelling != literal {
		err = errors.New("msgpackjson: an integer is outside the 64-bit range and is not a float64 as encoding/json writes one")
		return buf, err
	}
	buf = appendFloat(buf, f)
	return buf, nil
}

// exactFloat reports whether f, the float64 nearest a JSON number literal
// written with a fraction or exponent, carries the value the literal names
// whenever that value is an integer in the 64-bit range, the values an
// integer-valued receiver could hold exactly. Fractions and integers
// outside that range round to float64 over both codecs, so they pass.
func exactFloat(literal string, f float64) bool {
	integer, ok := integerLiteral(literal)
	if !ok {
		return true
	}
	i, err := strconv.ParseInt(integer, 10, 64)
	if err == nil {
		matched := f >= math.MinInt64 && f < math.MaxInt64 && int64(f) == i
		return matched
	}
	u, err := strconv.ParseUint(integer, 10, 64)
	if err == nil {
		matched := f >= 0 && f < math.MaxUint64 && uint64(f) == u
		return matched
	}
	return true
}

// integerLiteral returns, in decimal, the integer a JSON number literal
// denotes when it denotes a non-zero integer of at most 20 digits, the most
// a 64-bit integer has. It works on the literal's digits, so an exponent of
// any size costs nothing.
func integerLiteral(literal string) (string, bool) {
	sign, s := "", literal
	rest, ok := strings.CutPrefix(s, "-")
	if ok {
		sign, s = "-", rest
	}
	exponent := 0
	i := strings.IndexAny(s, "eE")
	if i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil || e > 1<<20 || e < -(1<<20) {
			return "", false // no 20-digit integer has an exponent this large
		}
		exponent, s = e, s[:i]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return "", false // zero, which float64 holds exactly
	}
	// The value is significant × 10^shift.
	shift := exponent - len(fraction) + len(digits) - len(significant)
	if shift < 0 || len(significant)+shift > 20 {
		return "", false
	}
	text := sign + significant + strings.Repeat("0", shift)
	return text, true
}

// widen returns the float64 with f's decimal text, which is the value f has
// in a JSON document: 0.1 for float32(0.1), not 0.10000000149011612.
func widen(f float32) float64 {
	exact := float64(f)
	isSmallInteger := exact == math.Trunc(exact) && math.Abs(exact) < 1<<24
	if isSmallInteger {
		return exact
	}
	text := strconv.FormatFloat(exact, 'g', -1, 32)
	wide, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return exact
	}
	return wide
}

// appendJSONFloat writes f, finite, as encoding/json does.
func appendJSONFloat(buf []byte, f float64, bits int) []byte {
	magnitude := math.Abs(f)
	format := byte('f')
	if magnitude != 0 {
		small, large := magnitude < 1e-6, magnitude >= 1e21
		if bits == 32 {
			small, large = float32(magnitude) < 1e-6, float32(magnitude) >= 1e21
		}
		if small || large {
			format = 'e'
		}
	}
	start := len(buf)
	buf = strconv.AppendFloat(buf, f, format, -1, bits)
	// encoding/json writes e-9 where strconv writes e-09.
	end := len(buf)
	if format == 'e' && end-start >= 4 && buf[end-4] == 'e' && buf[end-3] == '-' && buf[end-2] == '0' {
		buf[end-2] = buf[end-1]
		buf = buf[:end-1]
	}
	return buf
}

// appendFloatLiteral writes a MessagePack float as a JSON number that reads
// back as a float: an integral one keeps a fraction, so an integer target
// refuses 1000.0 from either format. Negative zero stays -0, encoding/json's
// spelling of it.
func appendFloatLiteral(buf []byte, f float64, bits int) []byte {
	start := len(buf)
	buf = appendJSONFloat(buf, f, bits)
	literal := string(buf[start:])
	if !strings.ContainsAny(literal, ".eE") && literal != "-0" {
		buf = append(buf, ".0"...)
	}
	return buf
}
