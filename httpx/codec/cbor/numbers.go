package cbor

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// floatMarks are the characters that only a JSON number with a fraction or an
// exponent has.
const floatMarks = ".eE"

// replaceNumbers returns a document the library has written with a number in
// place of each json.Number, which it writes as text under tagNumber.
func (t jsonToCBOR) replaceNumbers(data []byte) ([]byte, error) {
	write := func(out, token []byte) ([]byte, error) {
		switch {
		case len(token) == 0:
			token = []byte{'0'} // as encoding/json does
		case !isNumber(token):
			return nil, errNoText
		}
		if t.goPeers && !hasNearFloat(string(token)) {
			out = appendEmbedded(out, token)
			return out, nil
		}
		out, err := t.translate(out, token)
		return out, err
	}
	replaced, err := replaceTagged(data, tagNumber, write)
	return replaced, err
}

// isNumber reports whether text is a JSON number, without space around it.
func isNumber(text []byte) bool {
	first, last := text[0], text[len(text)-1]
	starts := first == '-' || first >= '0' && first <= '9'
	ends := last >= '0' && last <= '9'
	is := starts && ends && json.Valid(text)
	return is
}

// hasNearFloat reports whether a JSON number is an integer, or neither too large
// for a float64 nor so small that it would be read as zero.
func hasNearFloat(token string) bool {
	if !strings.ContainsAny(token, floatMarks) {
		return true
	}
	number, err := strconv.ParseFloat(token, 64)
	if err != nil {
		return false
	}
	digits, _ := significant(token)
	isNear := number != 0 || digits == ""
	return isNear
}

// numberForm returns what an interface receives for a number the library has
// decoded: an int64, a uint64, a float64 or a *big.Int.
func (s settings) numberForm(number any) (any, error) {
	switch {
	case s.exactNumbers:
		form := exactForm(number)
		return form, nil
	case s.goPeers:
		form := typedForm(number)
		return form, nil
	}
	form, err := floatForm(number)
	return form, err
}

func exactForm(number any) any {
	var digits string
	switch v := number.(type) {
	case uint64:
		digits = strconv.FormatUint(v, 10)
	case int64:
		digits = strconv.FormatInt(v, 10)
	case float64:
		digits = string(appendFloat(nil, v))
	case *big.Int:
		digits = v.String()
	}
	form := json.Number(digits)
	return form
}

func floatForm(number any) (any, error) {
	switch v := number.(type) {
	case uint64:
		form := float64(v)
		return form, nil
	case int64:
		form := float64(v)
		return form, nil
	case *big.Int:
		form, _ := new(big.Float).SetInt(v).Float64()
		if math.IsInf(form, 0) {
			err := errors.New("an integer is beyond the range of float64")
			return nil, err
		}
		return form, nil
	}
	return number, nil
}

// typedForm gives an integer the smallest of int64, uint64 and *big.Int that
// holds it.
func typedForm(number any) any {
	switch v := number.(type) {
	case uint64:
		if v <= math.MaxInt64 {
			form := int64(v)
			return form
		}
	case *big.Int:
		if v.IsInt64() {
			form := v.Int64()
			return form
		}
		if v.IsUint64() {
			form := v.Uint64()
			return form
		}
	}
	return number
}

// typedFromJSON returns what an interface receives for the value that
// encoding/json put there, whose numbers are each a json.Number.
func typedFromJSON(value any) any {
	switch v := value.(type) {
	case json.Number:
		form := typedNumber(v)
		return form
	case []any:
		for i, element := range v {
			v[i] = typedFromJSON(element)
		}
	case map[string]any:
		for key, element := range v {
			v[key] = typedFromJSON(element)
		}
	}
	return value
}

// typedNumber goes by the spelling: 2 is an integer and 2.0 a float64. A number
// that no float64 is near stays a json.Number.
func typedNumber(number json.Number) any {
	token := string(number)
	if strings.ContainsAny(token, floatMarks) {
		if !hasNearFloat(token) {
			return number
		}
		form, err := number.Float64()
		if err != nil {
			return number
		}
		return form
	}
	small, err := strconv.ParseInt(token, 10, 64)
	if err == nil {
		return small
	}
	integer, isInteger := new(big.Int).SetString(token, 10)
	if !isInteger {
		return number
	}
	form := typedForm(integer)
	return form
}
