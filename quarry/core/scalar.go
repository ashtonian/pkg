package core

import (
	"cmp"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// Scalar is a value of a key type (IsKeyType) as CompareCanonical compares
// it, held without an interface: a number by value — an integer within
// int64 or uint64, whether written as an integer or as a float, else a
// float64, a float column's NaN among them — a decimal column's value as
// its canonical text (DecimalText) or PostgreSQL's NaN or infinities, the
// canonical text of any other type whose text orders as its values do
// (TextOrdered), an inet's or cidr's canonical text, which orders by its
// NetworkKey, an interval's IntervalKey, or a boolean. CompareCanonical
// reduces the values it orders to Scalars (ScalarOf) and orders those
// (CompareScalars), so a reader that holds its values unboxed, a
// Document's array elements, compares them by the one order every reader
// is held to. Each value has one Scalar, so two Scalars of one type are
// equal (==) exactly where CompareScalars orders them equal, and a set of
// Scalars finds a value by it. The zero Scalar is no value.
type Scalar struct {
	text string
	bits uint64
	kind scalarKind
}

type scalarKind uint8

// The zero scalarKind is the zero Scalar's, no value.
const (
	// scalarSigned is an integer within int64, scalarUnsigned one above
	// math.MaxInt64 within uint64, and scalarFloat a float64 that is
	// neither: one with a fraction, one beyond 64 bits, an infinity or NaN.
	scalarSigned scalarKind = iota + 1
	scalarUnsigned
	scalarFloat
	scalarDecimal
	scalarText
	// scalarNetwork is an inet's or cidr's canonical text, which orders by
	// its NetworkKey rather than by code point.
	scalarNetwork
	// scalarInterval is an interval's IntervalKey, which no one text
	// spells: P1M and P30D are one value, and one Scalar.
	scalarInterval
	scalarBool
	// scalarEnum is a database enum's label, its text, which orders by its
	// position among the enum's labels, its bits (Enum).
	scalarEnum
)

// IntScalar is i, a value of an int column.
func IntScalar(i int64) Scalar {
	s := Scalar{bits: uint64(i), kind: scalarSigned}
	return s
}

// UintScalar is u, a value of an int column of an unsigned kind.
func UintScalar(u uint64) Scalar {
	if u <= math.MaxInt64 {
		uintScalar := IntScalar(int64(u))
		return uintScalar
	}
	s := Scalar{bits: u, kind: scalarUnsigned}
	return s
}

// FloatScalar is f, a value of a float column, NaN included. A float32
// column's value is held at float32 precision already (NormalizeStored).
// An integral f within 64 bits is held as that integer, -0 as 0, so a
// float and an integer of one value are one Scalar.
func FloatScalar(f float64) Scalar {
	integral := f == math.Trunc(f) && f >= -two63 && f < 2*two63
	switch {
	case integral && f >= two63:
		floatScalar := UintScalar(uint64(f))
		return floatScalar
	case integral:
		floatScalar := IntScalar(int64(f))
		return floatScalar
	case math.IsNaN(f):
		f = math.NaN()
	}
	s := Scalar{bits: math.Float64bits(f), kind: scalarFloat}
	return s
}

// TextScalar is s, the canonical text (CanonicalText) of a value of a type
// whose text orders as its values do (TextOrdered): a string, a UUID, a
// timestamp, a date and the rest.
func TextScalar(text string) Scalar {
	s := Scalar{text: text, kind: scalarText}
	return s
}

// NetworkScalar is text, the canonical text (CanonicalText) of a value of
// an inet or cidr column, which orders by its NetworkKey.
func NetworkScalar(text string) Scalar {
	s := Scalar{text: text, kind: scalarNetwork}
	return s
}

// IntervalScalar is key, the IntervalKey of a value of an interval column,
// as the Scalar it compares as: the Text of the Scalar ScalarOf reads the
// value into, which a reader that holds a value's key compares by without
// reading the value again.
func IntervalScalar(key string) Scalar {
	s := Scalar{text: key, kind: scalarInterval}
	return s
}

// BoolScalar is b, a value of a bool column.
func BoolScalar(b bool) Scalar {
	s := Scalar{kind: scalarBool}
	if b {
		s.bits = 1
	}
	return s
}

// DecimalScalar is s, a decimal column's value as its canonical text
// (DecimalText), or PostgreSQL's text for its NaN or an infinity
// (NonFinite).
func DecimalScalar(s string) Scalar {
	rank := decimalTextRank(s)
	if rank != 0 {
		scalar := decimalScalar("", rank)
		return scalar
	}
	scalar := decimalScalar(s, 0)
	return scalar
}

// decimalScalar is a decimal column's value: s, its canonical text, or, for
// PostgreSQL's NaN and infinities, rank (nonFiniteRank).
func decimalScalar(text string, rank int) Scalar {
	s := Scalar{text: text, bits: uint64(int64(rank)), kind: scalarDecimal}
	return s
}

// Text is the text s holds: a decimal's canonical text, a text or network
// type's, an enum's label, or an interval's IntervalKey; "" for any other.
func (s Scalar) Text() string { return s.text }

// Bool is the boolean s holds, false for any other.
func (s Scalar) Bool() bool {
	ok := s.kind == scalarBool && s.bits == 1
	return ok
}

// Value is s as a column of type t holds it, the value StoredScalar reads:
// an int column's number as an int64, or a uint64 for a column of an
// unsigned kind or above math.MaxInt64; a float column's as a float64; a
// decimal column's canonical text, or PostgreSQL's text for its NaN or an
// infinity; a text type's text or an enum's label; a boolean. It is nil for
// the zero Scalar and for an interval's, whose key no one text spells: a
// reader reads an interval's text from the value, never from its Scalar.
// Boxing a number or a text allocates, so a reader that compares Scalars
// boxes one only where a comparison takes a boxed value.
func (s Scalar) Value(t TypeInfo) any {
	switch s.kind {
	case scalarSigned:
		switch {
		case t.Type == FieldTypeFloat:
			x := float64(int64(s.bits))
			return x
		case isUnsignedKind(t.NumberKind) && int64(s.bits) >= 0:
			return s.bits
		}
		n := int64(s.bits)
		return n
	case scalarUnsigned:
		if t.Type == FieldTypeFloat {
			x := float64(s.bits)
			return x
		}
		return s.bits
	case scalarFloat:
		float64frombits := math.Float64frombits(s.bits)
		return float64frombits
	case scalarDecimal:
		switch int64(s.bits) {
		case 2:
			return "NaN"
		case 1:
			return "Infinity"
		case -1:
			return "-Infinity"
		}
		return s.text
	case scalarText, scalarNetwork, scalarEnum:
		return s.text
	case scalarBool:
		ok := s.bits == 1
		return ok
	}
	return nil
}

// CanonicalText is the canonical text (CanonicalText) of the value s holds
// as a column of type t holds it (Value): a text type's text or an enum's
// label, a decimal's canonical text, a boolean as true or false, an int
// column's number in decimal digits and a float column's as its canonical
// decimal text at the column's precision. It is the one encoding of a value's text, which
// CanonicalText and KeyTextOf write a normalized value through, so a
// reader that holds Scalars keys a value by the text a statement keys it
// by without boxing it. A float's or a decimal's NaN or infinity
// (NonFinite), an interval's, whose key no one text spells, and the zero
// Scalar have none.
func (s Scalar) CanonicalText(t TypeInfo) (string, error) {
	switch s.kind {
	case scalarText, scalarNetwork, scalarEnum:
		return s.text, nil
	case scalarDecimal:
		if s.bits != 0 {
			return "", errNonFiniteDecimal
		}
		return s.text, nil
	case scalarBool:
		text := strconv.FormatBool(s.bits == 1)
		return text, nil
	case scalarSigned, scalarUnsigned, scalarFloat:
		numberText, err := s.numberText(t)
		return numberText, err
	}
	err := fmt.Errorf("a %s value has no canonical text", t.Type)
	return "", err
}

// numberText is a number's canonical text: an int column's in decimal
// digits, and a float column's, which FloatScalar may hold as an integer,
// as its canonical decimal text at the column's precision (DecimalText). A
// float beyond the integers is one whatever its column.
func (s Scalar) numberText(t TypeInfo) (string, error) {
	if t.Type != FieldTypeFloat && s.kind != scalarFloat {
		if s.kind == scalarUnsigned {
			text := strconv.FormatUint(s.bits, 10)
			return text, nil
		}
		text := strconv.FormatInt(int64(s.bits), 10)
		return text, nil
	}
	f := s.float()
	if t.NumberKind == reflect.Float32 {
		numberText, err := floatDecimal(float64(float32(f)), 32)
		return numberText, err
	}
	numberText, err := floatDecimal(f, 64)
	return numberText, err
}

// float is a number Scalar's value as a float64, exactly for one
// FloatScalar folded into an integer.
func (s Scalar) float() float64 {
	switch s.kind {
	case scalarSigned:
		float := float64(int64(s.bits))
		return float
	case scalarUnsigned:
		float := float64(s.bits)
		return float
	}
	float := math.Float64frombits(s.bits)
	return float
}

// NonFinite reports s is a float's NaN or infinity, or a decimal's
// (NonFinite): a value no request names and a terms facet has no key for.
func (s Scalar) NonFinite() bool {
	switch s.kind {
	case scalarFloat:
		f := math.Float64frombits(s.bits)
		nonFinite := math.IsNaN(f) || math.IsInf(f, 0)
		return nonFinite
	case scalarDecimal:
		nonFinite := s.bits != 0
		return nonFinite
	}
	return false
}

func operandScalar(o operand) Scalar {
	switch o.kind {
	case operandUnsigned:
		scalar := UintScalar(o.bits)
		return scalar
	case operandFloat:
		scalar := FloatScalar(o.float())
		return scalar
	}
	scalar := IntScalar(int64(o.bits))
	return scalar
}

func (s Scalar) number() bool {
	number := s.kind == scalarSigned || s.kind == scalarUnsigned || s.kind == scalarFloat
	return number
}

func (s Scalar) nan() bool {
	nan := s.kind == scalarFloat && math.IsNaN(math.Float64frombits(s.bits))
	return nan
}

func (s Scalar) operand() operand {
	o := operand{bits: s.bits, kind: operandSigned}
	switch s.kind {
	case scalarUnsigned:
		o.kind = operandUnsigned
	case scalarFloat:
		o.kind = operandFloat
	}
	return o
}

// CompareScalars orders a and b, two Scalars of one column's type, as
// CompareCanonical orders the values they hold, returning -1, 0 or +1:
// numbers by value, exactly, a float column's NaN after every number and
// equal to NaN; a decimal column's by value, -Infinity first and Infinity
// then NaN last; text by code point; an inet or cidr by its NetworkKey; an
// interval by its IntervalKey; false before true; an enum's labels by their
// position. ok is false for two of different kinds (a number and a text,
// say), which no type holds together but an object's or an untyped key's,
// for a network Scalar whose text is no network value, and for the zero
// Scalar.
func CompareScalars(a, b Scalar) (c int, ok bool) {
	switch {
	case a.number() && b.number():
		c = compareNumberReadings(a.operand(), a.nan(), b.operand(), b.nan())
		return c, true
	case a.kind != b.kind:
		return 0, false
	}
	switch a.kind {
	case scalarDecimal:
		ar, br := int64(a.bits), int64(b.bits)
		if ar == 0 && br == 0 {
			c = compareDecimalText(a.text, b.text)
			return c, true
		}
		c = cmp.Compare(ar, br)
		return c, true
	case scalarText, scalarInterval:
		c = strings.Compare(a.text, b.text)
		return c, true
	case scalarNetwork:
		c, ok = compareNetworkTexts(a.text, b.text)
		return c, ok
	case scalarBool, scalarEnum:
		c = cmp.Compare(a.bits, b.bits)
		return c, true
	}
	return 0, false
}

// OrderScalars orders any two Scalars, a total order a tree of keys can
// hold: two CompareScalars orders as it orders them, and two of different
// kinds, which a column of no declared type may hold in two rows, by kind —
// numbers, decimals, texts, network values, intervals, booleans, enum
// labels, and the zero Scalar last.
func OrderScalars(a, b Scalar) int {
	c, ok := CompareScalars(a, b)
	if ok {
		return c
	}
	orderScalars := cmp.Compare(a.rank(), b.rank())
	return orderScalars
}

// rank is the place of s's kind in OrderScalars: every number's one.
func (s Scalar) rank() int {
	switch {
	case s.number():
		return 1
	case s.kind == scalarDecimal:
		return 2
	case s.kind == scalarText:
		return 3
	case s.kind == scalarNetwork:
		return 4
	case s.kind == scalarInterval:
		return 5
	case s.kind == scalarBool:
		return 6
	case s.kind == scalarEnum:
		return 7
	}
	return 8
}

// ScalarOf is v, a value of a column of type t, as the Scalar CompareCanonical
// compares it: read as the database holds it (StoredValue), then as t reads
// it — a number of an int or float column by value, a float32 column's at
// float32 precision; a decimal's canonical text; a database enum's label
// by its position (t.Enum); an interval's IntervalKey; any other key type's
// canonical text, in whichever spelling it is written; a bool. An object's
// or an untyped key's value is the scalar it reduces to. NULL, a value t
// cannot hold, an enum's value that is no label, and a type with no order
// are errors.
func ScalarOf(t TypeInfo, v any) (Scalar, error) {
	x, null, err := StoredValue(v)
	if err != nil {
		return Scalar{}, err
	}
	if null {
		err = fmt.Errorf("a %s value is NULL", t.Type)
		return Scalar{}, err
	}
	s, held, err := scalarOf(t, x)
	if err != nil {
		return Scalar{}, err
	}
	if !held {
		err = fmt.Errorf("%s does not hold a %s value", gowalker.TypeText(reflect.TypeOf(x)), t.Type)
		return Scalar{}, err
	}
	return s, nil
}

// StoredScalarOf is v, the value a row holds for a column of type t, as the
// Scalar it compares as: StoredScalar's value read by ScalarOf, and false
// for SQL NULL. A value a store holds in its canonical form
// (canonicalReading), or a decimal's text, is read without normalizing it
// first, since a filter and a sort key read one on every row; any other
// is normalized once, and its Scalar read from the canonical value
// (normalizedScalar). A database enum's label is read by its position.
func StoredScalarOf(t TypeInfo, v any) (Scalar, bool, error) {
	if v == nil {
		return Scalar{}, false, nil
	}
	text, isText := v.(string)
	if isText && t.Enum != nil {
		s, err := t.Enum.scalar(text)
		held := err == nil
		return s, held, err
	}
	s, canonical := canonicalReading(t.Type, t.NumberKind, v)
	if canonical {
		return s, true, nil
	}
	if isText && t.Type == FieldTypeDecimal {
		s, err := storedDecimal(text)
		ok := err == nil
		return s, ok, err
	}
	x, present, err := StoredScalar(t.Type, t.NumberKind, v)
	if err != nil || !present {
		return Scalar{}, false, err
	}
	s, canonical = normalizedScalar(t.Type, x)
	// A label normalizes to its text, which orders by its position.
	if canonical && t.Enum == nil {
		return s, true, nil
	}
	s, err = ScalarOf(t, x)
	if err != nil {
		return Scalar{}, false, err
	}
	return s, true, nil
}

// normalizedScalar is x, the value StoredScalar normalized for a column of
// type dt, as its Scalar, read by its form alone since it is canonical: an
// int column's int64 or uint64, a float column's float64 at its column's
// precision, a decimal's canonical, NaN or infinity text, a bool, an inet's
// or cidr's canonical text as a network Scalar, an interval's canonical
// text as its IntervalKey, any other key type's canonical text. ok is false
// for a type whose value ScalarOf reduces (an object's, an untyped key's).
func normalizedScalar(dt FieldType, x any) (s Scalar, ok bool) {
	switch v := x.(type) {
	case int64:
		s = IntScalar(v)
		ok = dt == FieldTypeInt
		return s, ok
	case uint64:
		s = UintScalar(v)
		ok = dt == FieldTypeInt
		return s, ok
	case float64:
		s = FloatScalar(v)
		ok = dt == FieldTypeFloat
		return s, ok
	case bool:
		s = BoolScalar(v)
		ok = dt == FieldTypeBool
		return s, ok
	case string:
		switch {
		case dt == FieldTypeDecimal:
			s = DecimalScalar(v)
			return s, true
		case IsNetworkType(dt):
			s = NetworkScalar(v)
			return s, true
		case dt == FieldTypeInterval:
			interval, err := intervalScalar(v)
			ok = err == nil
			return interval, ok
		case dt != FieldTypeBool && TextOrdered(dt):
			s = TextScalar(v)
			return s, true
		}
	}
	return Scalar{}, false
}

// canonicalReading is v, a value a row holds for a column of type dt and
// number kind kind, as its Scalar where v is already the canonical form
// StoredScalar reads it into, so a reader takes it as it is: a string of a
// string column, or a UUID's or timestamp's canonical text; an int64 of an
// int column of a signed 64-bit kind; a float64 of a float column of no
// float32 kind, NaN and the infinities included; a bool of a bool column.
// ok is false for any other value, which StoredScalar normalizes.
func canonicalReading(dt FieldType, kind reflect.Kind, v any) (s Scalar, ok bool) {
	switch x := v.(type) {
	case string:
		if dt == FieldTypeString || dt == FieldTypeUUID && canonicalUUID(x) || dt == FieldTypeTimestamp && canonicalTimestamp(x) {
			s = TextScalar(x)
			return s, true
		}
	case int64:
		lo, hi := intRange(kind)
		if dt == FieldTypeInt && !isUnsignedKind(kind) && lo == math.MinInt64 && hi == math.MaxInt64 {
			s = IntScalar(x)
			return s, true
		}
	case float64:
		if dt == FieldTypeFloat && kind != reflect.Float32 {
			s = FloatScalar(x)
			return s, true
		}
	case bool:
		if dt == FieldTypeBool {
			s = BoolScalar(x)
			return s, true
		}
	}
	return Scalar{}, false
}

// storedDecimal is s, the text a decimal column holds, as its Scalar: a
// non-finite value (NonFinite) by its rank, any other by its canonical text.
func storedDecimal(s string) (Scalar, error) {
	rank := decimalTextRank(s)
	if rank != 0 {
		decimal := decimalScalar("", rank)
		return decimal, nil
	}
	text, err := DecimalText(s)
	if err != nil {
		return Scalar{}, err
	}
	decimal := decimalScalar(text, 0)
	return decimal, nil
}

// scalarOf reduces x, a stored value other than NULL, as a value of type t;
// held is false for a value t cannot hold, which CompareCanonical reports
// as incomparable with the value it is compared with. err is an error
// reading x as t, an enum's value that is no label, or a type with no
// order.
func scalarOf(t TypeInfo, x any) (s Scalar, held bool, err error) {
	if t.Enum != nil {
		text, isText := plainString(x).(string)
		if !isText {
			return Scalar{}, false, nil
		}
		s, err = t.Enum.scalar(text)
		held = err == nil
		return s, held, err
	}
	switch t.Type {
	case FieldTypeInt, FieldTypeFloat:
		o, nan, ok, err := numberReading(t, x)
		if nan {
			s = FloatScalar(math.NaN())
			return s, true, nil
		}
		s = operandScalar(o)
		return s, ok, err
	case FieldTypeDecimal:
		rank := nonFiniteRank(FieldTypeDecimal, x)
		if rank != 0 {
			s = decimalScalar("", rank)
			return s, true, nil
		}
		text, err := DecimalText(x)
		s = decimalScalar(text, 0)
		held = err == nil
		return s, held, nil
	case FieldTypeString, FieldTypeUUID, FieldTypeTimestamp, FieldTypeDate, FieldTypeTime, FieldTypeMACAddr:
		text, err := canonicalText(t.Type, plainString(x))
		if err != nil {
			return Scalar{}, false, err
		}
		s = TextScalar(text)
		return s, true, nil
	case FieldTypeInterval:
		s, err = intervalScalar(plainString(x))
		if err != nil {
			return Scalar{}, false, err
		}
		return s, true, nil
	case FieldTypeInet, FieldTypeCIDR:
		text, err := canonicalText(t.Type, plainString(x))
		if err != nil {
			return Scalar{}, false, err
		}
		s = NetworkScalar(text)
		return s, true, nil
	case FieldTypeBool:
		b, ok := boolean(x)
		s = BoolScalar(b)
		return s, ok, nil
	case FieldTypeObject, "":
		var untypedScalarErr error
		s, held, untypedScalarErr = untypedScalar(x)
		return s, held, untypedScalarErr
	}
	valueOrderErr := fmt.Errorf("a %s value has no order", t.Type)
	return Scalar{}, false, valueOrderErr
}

// numberReading is x, a stored value of an int or float column of type t,
// as a number compares: its operand by value; for a float column nan,
// which a stored value may be though no request value is, and a float32
// column's finite value at float32 precision, which its column holds it
// at. ok is false for a value that is no number of t.
func numberReading(t TypeInfo, x any) (o operand, nan, ok bool, err error) {
	if t.Type == FieldTypeFloat {
		if isNaN(x) {
			return operand{}, true, true, nil
		}
		if t.NumberKind == reflect.Float32 && IsNumber(x) && !isInf(x) {
			f, err := NormalizeFloat(x, reflect.Float32)
			if err != nil {
				return operand{}, false, false, err
			}
			x = f
		}
	}
	o, ok = numberOperand(x)
	return o, false, ok, nil
}

// compareNumberReadings orders two numbers as numberReading reads them: by
// value, exactly, NaN after every number and equal to NaN. It is the one
// order of numbers CompareScalars and CompareCanonical share.
func compareNumberReadings(x operand, xnan bool, y operand, ynan bool) int {
	switch {
	case xnan && ynan:
		return 0
	case xnan:
		return 1
	case ynan:
		return -1
	}
	numberReadings := compareOperands(x, y)
	return numberReadings
}

// compareNumberValues orders x and y, two stored values of an int or float
// column of type t, as CompareScalars orders their Scalars, without reading
// either into one: a lock order, a keyset and a column's comparison order
// numbers on every row.
func compareNumberValues(t TypeInfo, x, y any) (int, error) {
	xo, xnan, xok, err := numberReading(t, x)
	if err != nil {
		return 0, err
	}
	yo, ynan, yok, err := numberReading(t, y)
	if err != nil {
		return 0, err
	}
	if !xok || !yok {
		err = incomparable(t.Type, x, y)
		return 0, err
	}
	numberValues := compareNumberReadings(xo, xnan, yo, ynan)
	return numberValues, nil
}

// ScalarSet is a set of Scalars of one type, which holds a value exactly
// where == finds its Scalar: a text, a network value, an interval or a
// decimal by its text (an interval's is its IntervalKey), any other Scalar,
// an enum's label among them, by its bits, so a
// lookup hashes a string or a uint64 and never a Scalar. The zero
// ScalarSet is empty and ready to use. Adding to it is not safe for
// concurrent use; finding in it is.
type ScalarSet struct {
	texts     map[string]struct{}
	networks  map[string]struct{}
	intervals map[string]struct{}
	decimals  map[string]struct{}
	// bits holds the bits of every other Scalar, with a bit set for each
	// kind of Scalar the set holds of them.
	bits map[uint64]uint16
}

// textIndex is the map the set holds s in by its text, one per kind of
// Scalar so that two kinds of one text stay apart: a text's, a network
// value's, an interval's or a finite decimal's. It is nil for a Scalar held
// by its bits.
func (set *ScalarSet) textIndex(s Scalar) *map[string]struct{} {
	var index *map[string]struct{}
	switch {
	case s.kind == scalarText:
		index = &set.texts
	case s.kind == scalarNetwork:
		index = &set.networks
	case s.kind == scalarInterval:
		index = &set.intervals
	case s.kind == scalarDecimal && s.bits == 0:
		index = &set.decimals
	}
	return index
}

// Add adds s to the set.
func (set *ScalarSet) Add(s Scalar) {
	index := set.textIndex(s)
	if index == nil {
		if set.bits == nil {
			set.bits = map[uint64]uint16{}
		}
		set.bits[s.bits] |= 1 << s.kind
		return
	}
	if *index == nil {
		*index = map[string]struct{}{}
	}
	(*index)[s.text] = struct{}{}
}

// Grow makes room for n Scalars of s's kind, which the values of one
// column's type share, so a set whose members are counted before they are
// added (a `$in`'s) allocates its index once rather than growing it member
// by member. It does nothing to a set that already holds a Scalar of that
// kind.
func (set *ScalarSet) Grow(s Scalar, n int) {
	index := set.textIndex(s)
	if index == nil {
		if set.bits == nil {
			set.bits = make(map[uint64]uint16, n)
		}
		return
	}
	if *index == nil {
		*index = make(map[string]struct{}, n)
	}
}

// Has reports the set holds s.
func (set *ScalarSet) Has(s Scalar) bool {
	index := set.textIndex(s)
	if index == nil {
		held := set.bits[s.bits]&(1<<s.kind) != 0
		return held
	}
	_, ok := (*index)[s.text]
	return ok
}

// untypedScalar reduces x, a value of a column whose type names no scalar,
// to the scalar it is: a number, a text or a boolean.
func untypedScalar(x any) (Scalar, bool, error) {
	if IsNumber(x) {
		o, ok := numberOperand(x)
		scalar := operandScalar(o)
		return scalar, ok, nil
	}
	s, ok := text(x)
	if ok {
		textScalar := TextScalar(s)
		return textScalar, true, nil
	}
	b, ok := boolean(x)
	boolScalar := BoolScalar(b)
	return boolScalar, ok, nil
}
