package core

import (
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// CompareCanonical orders a and b, two values of a column of type t, as
// the SQL dialects order the column, returning -1, 0 or +1. Each is read
// as the database holds it (StoredValue). NULL — nil, a nil pointer, a
// Valuer whose value is nil — orders after every value and equals NULL, as
// a keyset orders NULL greatest. Otherwise:
//
//   - int, float, decimal: by value, exactly, however each is held (an
//     integer of any kind, a float, a json.Number, a decimal's text or
//     type), the infinities before and after every finite value; a float
//     column's NaN after +Infinity and equal to every NaN, as PostgreSQL
//     orders float8 (SQLite stores NaN as NULL), and a decimal column's
//     NaN and infinities, the texts PostgreSQL's numeric writes them as
//     (NonFinite), alike, as it orders numeric; a float32 column's
//     finite values at float32 precision, as its column holds them, so
//     0.1 and float32(0.1) are equal there;
//   - string: by code point;
//   - uuid, timestamp, date, time, macaddr: as their canonical texts
//     (NormalizeScalar) order, a UUID by its bytes and a timestamp by its
//     instant, which order alike (the text is lower-case hexadecimal, and
//     TimestampLayout fixed width), a date by its day, a time of day by
//     its time and a MAC address by its bytes;
//   - interval: by value (IntervalKey), as PostgreSQL compares intervals,
//     a month as 30 days and a day as 24 hours, so P1M, P30D and PT720H
//     are equal; no sort, range or key orders intervals;
//   - inet, cidr: by NetworkKey, PostgreSQL's order of the values: the
//     family, the network address, the prefix length, then the address,
//     as a key of one walks and locks (filter.KeyOrder);
//   - bool: false before true;
//   - object, or a key that declares no type (""): as the scalar both
//     values reduce to, numbers by value, text by code point, false before
//     true.
//
// A value t cannot hold, a float's NaN outside a float column, values of
// an object or untyped key that reduce to scalars of different kinds, and
// a type with no order (json, array, geo, any) are errors: no comparison falls
// back to another reading. Evaluate, keysets, keys and patch policies
// order and equate values through it, so a filter, a page boundary, a
// lock order and a policy's allowed values agree. The two are ordered as
// CompareScalars orders their Scalars (ScalarOf), which is how a reader
// holding unboxed values orders them too: a number by the number order
// both share, read without its Scalar; any other value reduced to its
// Scalar.
func CompareCanonical(t TypeInfo, a, b any) (int, error) {
	x, xnull, err := StoredValue(a)
	if err != nil {
		return 0, err
	}
	y, ynull, err := StoredValue(b)
	if err != nil {
		return 0, err
	}
	switch {
	case xnull && ynull:
		return 0, nil
	case xnull:
		return 1, nil
	case ynull:
		return -1, nil
	}
	if t.Type == FieldTypeInt || t.Type == FieldTypeFloat {
		var compareCanonical int
		compareCanonical, err = compareNumberValues(t, x, y)
		return compareCanonical, err
	}
	xs, xheld, err := scalarOf(t, x)
	if err != nil {
		return 0, err
	}
	ys, yheld, err := scalarOf(t, y)
	if err != nil {
		return 0, err
	}
	if !xheld || !yheld {
		err = incomparable(t.Type, x, y)
		return 0, err
	}
	c, ok := CompareScalars(xs, ys)
	if !ok {
		err = incomparable(t.Type, x, y)
		return 0, err
	}
	return c, nil
}

func isInf(v any) bool {
	rv := reflect.ValueOf(v)
	kind := rv.Kind()
	ok := (kind == reflect.Float32 || kind == reflect.Float64) && math.IsInf(rv.Float(), 0)
	return ok
}

func isNaN(v any) bool {
	rv := reflect.ValueOf(v)
	kind := rv.Kind()
	ok := (kind == reflect.Float32 || kind == reflect.Float64) && math.IsNaN(rv.Float())
	return ok
}

func incomparable(t FieldType, x, y any) error {
	if t == "" {
		err := fmt.Errorf("%s and %s are incomparable", gowalker.TypeText(reflect.TypeOf(x)), gowalker.TypeText(reflect.TypeOf(y)))
		return err
	}
	err := fmt.Errorf("%s values %s and %s are incomparable", t, gowalker.TypeText(reflect.TypeOf(x)), gowalker.TypeText(reflect.TypeOf(y)))
	return err
}

// CanonicalText is the canonical text of v, a value of a column of type t,
// read as one value of a key (NormalizeKey): a text type's canonical value
// (a UUID lower-case and hyphenated, a timestamp at TimestampLayout); a
// number's canonical decimal text, a float32 column's at float32
// precision, so -0 is 0; true or false. It is the text statements read
// the column as (a key's text, a terms facet's key), so it is equal for
// two values a database holds exactly when it holds them equal; keys,
// facets and typed lookups name a value by it. A value written to
// PostgreSQL can be held at less precision than its text: a timestamp
// column rounds to the microsecond (filter's Dialect.StoredKeyValue), so
// two texts a fraction of a microsecond apart are one value there. An
// interval's text is no key: PostgreSQL holds P1M and P30D equal, so
// intervals compare by value (CompareCanonical, IntervalKey), never by
// their texts. NULL, NaN, the infinities and a type of no scalar
// (IsKeyType) have none.
func CanonicalText(t TypeInfo, v any) (string, error) {
	n, err := CanonicalValue(t, v)
	if err != nil {
		return "", err
	}
	s, err := normalizedText(t, n)
	return s, err
}

// CanonicalValue is the value CanonicalText writes out as v's text: a
// string, bool, int64, uint64 or float64, a float32 column's at float32
// precision. Two are equal (==) exactly when their texts are, so a set
// keyed by it finds a value by its canonical text without writing the
// text out. A value already in that form is returned as it is, so reading
// a stored value allocates nothing. A value CanonicalText has no text for
// is an error.
func CanonicalValue(t TypeInfo, v any) (any, error) {
	canonicalValue, err := normalizeKeyValue(t, v)
	return canonicalValue, err
}

// CompareCanonicalTexts orders a and b, two canonical texts (CanonicalText)
// of values of type t, as CompareCanonical orders the values: a number's
// text, which is a decimal's, by value, PostgreSQL's NaN and infinities
// among them (NonFinite); an inet's or cidr's by its NetworkKey; an
// interval's by its IntervalKey; a database enum's labels by their
// position (t.Enum); and any other type's by code point, which is its
// values' order, since each type's canonical text is chosen to order as
// they do (a UUID's lower-case hexadecimal, a timestamp's fixed width).
// Text that names no value of a number, network or interval type, or no
// label of an enum, and a type of no scalar, are errors. A terms facet
// orders its keys by it.
func CompareCanonicalTexts(t TypeInfo, a, b string) (int, error) {
	switch {
	case t.Enum != nil:
		compareCanonicalTexts, err := CompareCanonical(t, a, b)
		return compareCanonicalTexts, err
	case TextOrdered(t.Type):
		compareCanonicalTexts := strings.Compare(a, b)
		return compareCanonicalTexts, nil
	case IsNetworkType(t.Type) || t.Type == FieldTypeInterval:
		compareCanonicalTexts, err := CompareCanonical(t, a, b)
		return compareCanonicalTexts, err
	case IsKeyType(t.Type):
		compareCanonicalTexts, err := CompareCanonical(TypeInfo{Type: FieldTypeDecimal}, a, b)
		return compareCanonicalTexts, err
	}
	err := fmt.Errorf("a %s value has no canonical text", t.Type)
	return 0, err
}

// TextOrdered reports whether the canonical texts (CanonicalText) of values
// of type t order by code point as CompareCanonical orders the values:
// every key type's but a number's, whose text is a decimal's, a network
// value's, which orders by its NetworkKey, and an interval's, which
// compares by its IntervalKey.
func TextOrdered(t FieldType) bool {
	switch t {
	case FieldTypeInt, FieldTypeFloat, FieldTypeDecimal, FieldTypeInet, FieldTypeCIDR, FieldTypeInterval:
		return false
	}
	textOrdered := IsKeyType(t)
	return textOrdered
}
