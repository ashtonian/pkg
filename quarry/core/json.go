package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// NormalizeJSON returns v as a generic JSON document: map[string]any, []any,
// string, bool, nil, and numbers as int64 (integers in range), uint64
// (integers above math.MaxInt64) or finite float64. It is the form JSON
// filter values are compared and bound in. Decoder output
// converts in place; other Go values (typed maps, slices, structs) are read
// back through their JSON encoding first. An integer literal beyond 64 bits
// is an error: binding it would silently round it. Decimal/exponent integers
// are also kept exact; fractional literals must round-trip through float64
// without changing their decimal value.
func NormalizeJSON(v any) (any, error) {
	switch x := v.(type) {
	case nil, string, bool:
		return x, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, err := NormalizeJSON(e)
			if err != nil {
				err = fmt.Errorf("%s: %w", k, err)
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := NormalizeJSON(e)
			if err != nil {
				err = fmt.Errorf("[%d]: %w", i, err)
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	}
	if IsNumber(v) {
		number, err := jsonNumber(v)
		return number, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		err = fmt.Errorf("value is not JSON: %w", err)
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var generic any
	err = dec.Decode(&generic)
	if err != nil {
		err = fmt.Errorf("value is not JSON: %w", err)
		return nil, err
	}
	value, err := NormalizeJSON(generic)
	return value, err
}

func jsonNumber(v any) (any, error) {
	n, isLiteral := v.(json.Number)
	if !isLiteral {
		x, ok := nativeInt(v)
		if ok {
			number := x.value()
			return number, nil
		}
		number, err := NormalizeFloat(v, 0)
		return number, err
	}
	s := string(n)
	lit, ok := scanNumber(s)
	if !ok {
		err := errNotNumber(s)
		return nil, err
	}
	x, r := lit.exactInteger()
	switch r {
	case integerExact:
		number := x.value()
		return number, nil
	case integerOverflow:
		// An integer by value, however it is written (1e20, 1.0e20).
		err := fmt.Errorf("integer %s exceeds 64 bits", s)
		return nil, err
	}
	if !PortableDecimal(s) {
		err := fmt.Errorf("%s cannot be represented without decimal rounding", s)
		return nil, err
	}
	f, err := strconv.ParseFloat(s, 64)
	failed := err != nil || math.Trunc(f) == f
	if failed {
		err = fmt.Errorf("%s is not a representable number", s)
		return nil, err
	}
	return f, nil
}
