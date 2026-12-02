package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/ashtonian/pkg/gowalker"
)

// ErrInvalidText is the error request text is refused with when it holds
// U+0000 or is not valid UTF-8.
var ErrInvalidText = errors.New("invalid text")

// CheckText refuses s when it holds U+0000 or is not valid UTF-8, wrapping
// ErrInvalidText. PostgreSQL refuses both in text and jsonb parameters, and
// SQLite stores them as sent and ends a LIKE or GLOB pattern at U+0000, so
// a request value holding either would fail at execution on one backend and
// match differently on another. Request values are checked where they are
// read; values the server stored are not.
func CheckText(s string) error {
	if strings.Contains(s, "\x00") {
		err := fmt.Errorf("%w: it holds U+0000, which no backend compares as written", ErrInvalidText)
		return err
	}
	if !utf8.ValidString(s) {
		err := fmt.Errorf("%w: it is not valid UTF-8", ErrInvalidText)
		return err
	}
	return nil
}

// CheckValueText is CheckText for every string of a normalized request
// value: the value itself, a list's or a key's elements, and a document's
// member names and members, at any depth. The error names where the string
// stands. Values of other types hold no request text a backend binds as
// written.
func CheckValueText(v any) error {
	switch x := v.(type) {
	case string:
		err := CheckText(x)
		return err
	case []any:
		err := checkElementsText(x)
		return err
	case Key:
		err := checkElementsText(x)
		return err
	case map[string]any:
		for k, e := range x {
			err := CheckText(k)
			if err != nil {
				err = fmt.Errorf("member name %q: %w", k, err)
				return err
			}
			err = CheckValueText(e)
			if err != nil {
				err = fmt.Errorf("%s: %w", k, err)
				return err
			}
		}
	}
	return nil
}

func checkElementsText(elements []any) error {
	for i, e := range elements {
		err := CheckValueText(e)
		if err != nil {
			err = fmt.Errorf("[%d]: %w", i, err)
			return err
		}
	}
	return nil
}

// NormalizeScalar validates a decoded request value against a field's data
// type and returns the canonical Go value filter ASTs and patch operations
// carry:
//
//   - FieldTypeInt       → int64 (signed kinds) or uint64 (unsigned), range-checked against kind
//   - FieldTypeFloat     → finite float64, range-checked against kind
//   - FieldTypeDecimal   → canonical decimal text (DecimalText)
//   - FieldTypeString    → string (encoding.TextMarshaler accepted, on the value or its pointer)
//   - FieldTypeUUID      → canonical lowercase UUID string
//   - FieldTypeBool      → bool
//   - FieldTypeTimestamp → RFC 3339 UTC string with nanosecond precision, of fixed width (TimestampLayout); a UTC year outside 0001 to 9999 is an error (time.Time accepted)
//   - FieldTypeDate      → YYYY-MM-DD (Date accepted, and a time.Time at
//     midnight, as a driver scans a SQL DATE)
//   - FieldTypeTime, FieldTypeInterval, FieldTypeInet, FieldTypeCIDR,
//     FieldTypeMACAddr   → the canonical text of LocalTime, Interval, Inet,
//     CIDR and MACAddr (each type accepted, a time.Time's wall clock for a
//     time of day, and netip.Addr, netip.Prefix and net.HardwareAddr where
//     they hold the value)
//
// Other data types pass through unchanged. Non-nil pointers are
// dereferenced first, so typed Go input (*int64, *time.Time) normalizes like
// its value, and a value of a named string, integer, float or bool type
// normalizes as its kind's value does: a named string as the string it
// holds, for every type a string spells. A nil value is an error; callers decide separately whether a
// field admits null.
func NormalizeScalar(dt FieldType, kind reflect.Kind, v any) (any, error) {
	v, err := Deref(v)
	if err != nil {
		return nil, err
	}
	if !IsKeyType(dt) {
		return v, nil
	}
	if v == nil {
		err = fmt.Errorf("expected %s, got null", dt)
		return nil, err
	}
	switch dt {
	case FieldTypeInt:
		if isUnsignedKind(kind) {
			n, err := NormalizeUint(v, kind)
			scalar, err := heldInteger(v, n, err)
			return scalar, err
		}
		n, err := NormalizeInt(v, kind)
		scalar, err := heldInteger(v, n, err)
		return scalar, err
	case FieldTypeFloat:
		f, err := NormalizeFloat(v, kind)
		if err != nil {
			return nil, err
		}
		held, ok := v.(float64)
		matched := ok && math.Float64bits(held) == math.Float64bits(f)
		if matched {
			return v, nil // boxing f again would allocate
		}
		return f, nil
	case FieldTypeDecimal:
		s, err := DecimalText(plainString(v))
		if err != nil {
			return nil, err
		}
		held, ok := v.(string)
		if ok && held == s {
			return v, nil // boxing s again would allocate
		}
		return s, nil
	case FieldTypeBool:
		b, ok := boolean(v)
		if !ok {
			err = fmt.Errorf("expected boolean, got %s", gowalker.TypeText(reflect.TypeOf(v)))
			return nil, err
		}
		return b, nil
	}
	v = plainString(v)
	s, err := canonicalText(dt, v)
	if err != nil {
		return nil, err
	}
	held, ok := v.(string)
	if ok && held == s {
		return v, nil // boxing s again would allocate
	}
	return s, nil
}

// heldInteger is n, v's normalized integer, as v when v already holds it:
// boxing n again would allocate on every row a list, filter or facet
// reads.
func heldInteger[T int64 | uint64](v any, n T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	held, ok := v.(T)
	if ok && held == n {
		return v, nil
	}
	return n, nil
}

// canonicalText is the canonical text of v, a value of dt, a type whose
// canonical value is text other than decimal (NormalizeScalar), read as
// NormalizeScalar reads it: dereferenced, not nil, and its named string
// type's string (plainString).
func canonicalText(dt FieldType, v any) (string, error) {
	switch dt {
	case FieldTypeString:
		s, ok := text(v)
		if !ok {
			err := fmt.Errorf("expected string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
			return "", err
		}
		return s, nil
	case FieldTypeUUID:
		s, isText := v.(string)
		if isText && canonicalUUID(s) {
			return s, nil // a stored UUID is read on every row a filter or set reads; formatting it again allocates
		}
		id, err := uuidOf(v)
		if err != nil {
			return "", err
		}
		idString := id.String() // canonical: lowercase, hyphenated
		return idString, nil
	case FieldTypeDate:
		vText, ok := v.(string)
		if ok {
			date, err := ParseDate(vText)
			s := string(date)
			return s, err
		}
		t, ok := v.(time.Time)
		if ok {
			date, err := dateOf(t)
			s := string(date)
			return s, err
		}
		err := fmt.Errorf("expected civil date string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
		return "", err
	case FieldTypeTimestamp:
		text, isText := v.(string)
		if isText && canonicalTimestamp(text) {
			return text, nil // a stored timestamp is read on every row a list, filter or facet reads; parsing it to format it again was most of a list ordered by it
		}
		t, err := timestampOf(v)
		if err != nil {
			return "", err
		}
		timestamp := FormatTimestamp(t)
		return timestamp, nil
	case FieldTypeTime:
		localTime, err := normalizeLocalTime(v)
		return localTime, err
	case FieldTypeInterval:
		interval, err := normalizeInterval(v)
		return interval, err
	case FieldTypeInet:
		inet, err := normalizeInet(v)
		return inet, err
	case FieldTypeCIDR:
		cidr, err := normalizeCIDR(v)
		return cidr, err
	case FieldTypeMACAddr:
		macAddr, err := normalizeMACAddr(v)
		return macAddr, err
	}
	err := fmt.Errorf("a %s value has no canonical text", dt)
	return "", err
}

// canonicalUUID reports s is a UUID's canonical text: lower-case
// hexadecimal, hyphenated 8-4-4-4-12, the text uuid.UUID.String writes.
func canonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// uuidOf is the UUID v spells, as canonicalText reads a UUID: a UUID
// type's value, or text in any form uuid.Parse reads.
func uuidOf(v any) (uuid.UUID, error) {
	id, ok := v.(uuid.UUID)
	if ok {
		return id, nil
	}
	s, ok := text(v)
	if !ok {
		err := fmt.Errorf("expected UUID string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
		return uuid.UUID{}, err
	}
	id, err := uuid.Parse(s)
	if err != nil {
		err = fmt.Errorf("invalid UUID %q", s)
		return uuid.UUID{}, err
	}
	return id, nil
}

// timestampOf is the instant v spells, in UTC, as canonicalText reads a
// timestamp: a time.Time or RFC 3339 text, in the years 0001 to 9999 in
// UTC. UTC also drops a monotonic clock reading, so instants compare by
// their wall clock, as their canonical texts do.
func timestampOf(v any) (time.Time, error) {
	t, err := toTime(v)
	if err != nil {
		return time.Time{}, err
	}
	utc := t.UTC()
	year := utc.Year()
	if year < minTimestampYear || year > maxTimestampYear {
		err = fmt.Errorf("timestamp %s is outside the years 0001 to 9999 in UTC", t.Format(time.RFC3339Nano))
		return time.Time{}, err
	}
	return utc, nil
}

// plainString is v as a string when it is of a named string type (Date,
// LocalTime, an application's `type Stamp string`), so the reader of every
// type a string spells takes it as it takes the string it holds, which is
// what a driver binds for it. A json.Number is a number, and any other
// value is itself.
func plainString(v any) any {
	switch v.(type) {
	case string, json.Number:
		return v // already plain; returning rv.String() would box it again
	}
	rv := reflect.ValueOf(v)
	kind := rv.Kind()
	if kind != reflect.String {
		return v
	}
	rvString := rv.String()
	return rvString
}

// NormalizeStored is NormalizeScalar for v, a value a column of type dt
// holds rather than a request value: a float column's NaN or infinity is
// kept, as a float64, and a decimal column's, as the text PostgreSQL's
// numeric writes it ("NaN", "Infinity", "-Infinity"), where
// NormalizeScalar refuses one (NonFinite), and a bool column's integer 0
// or 1 is false or true, as SQLite stores a boolean. A request value is
// finite; a stored one need not be, since a table written outside quarry
// may hold NaN and both infinities (PostgreSQL's float8, and its numeric
// from 14; SQLite stores a float's infinities, holds a float's NaN as
// NULL, and has no decimal one). Rows Evaluate reads and the values a
// cursor carries normalize through it.
func NormalizeStored(dt FieldType, kind reflect.Kind, v any) (any, error) {
	held, err := Deref(v)
	if err != nil {
		return nil, err
	}
	rv := reflect.ValueOf(held)
	switch {
	case dt == FieldTypeFloat && NonFinite(dt, held):
		stored := rv.Float()
		return stored, nil
	case dt == FieldTypeDecimal && NonFinite(dt, held):
		stored := rv.String()
		return stored, nil
	case dt == FieldTypeBool:
		b, ok := storedBool(rv)
		if ok {
			return b, nil
		}
	}
	stored, err := NormalizeScalar(dt, kind, v)
	return stored, err
}

// storedBool is the boolean an integer 0 or 1 stores; ok is false for any
// other value.
func storedBool(rv reflect.Value) (bool, bool) {
	kind := rv.Kind()
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := rv.Int()
		ok := n == 1
		matched := n == 0 || n == 1
		return ok, matched
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n := rv.Uint()
		ok := n == 1
		matched := n == 0 || n == 1
		return ok, matched
	}
	return false, false
}

// StoredScalar is v, the value a row holds for a column of type dt — what a
// driver scans it into, or an application's row field — in its canonical
// form (NormalizeStored), and false for SQL NULL. v is read as the database
// holds it first (StoredValue), so a time.Time a driver scans a DATE into is
// its day and a Valuer's value is what it writes, and a number a driver or
// Valuer gives as text (a numeric's) is read as that number. Evaluate's rows
// and a keyset's cursors are read through it, so both hold a row's value as
// the statement that reads it compares it.
func StoredScalar(dt FieldType, kind reflect.Kind, v any) (any, bool, error) {
	held, null, err := StoredValue(v)
	if err != nil || null {
		return nil, false, err
	}
	rv := reflect.ValueOf(held)
	rvKind := rv.Kind()
	if rvKind == reflect.String && (dt == FieldTypeInt || dt == FieldTypeFloat) {
		held = json.Number(rv.String())
	}
	scalar, err := NormalizeStored(dt, kind, held)
	if err != nil {
		return nil, false, err
	}
	return scalar, true, nil
}

// TimestampLayout is the canonical timestamp text: RFC 3339 in UTC with
// exactly nine fractional digits. The width is fixed, so where timestamps
// are stored and compared as text (SQLite), text order is time order:
// time.RFC3339Nano trims trailing zeros, which sorts `…05.5Z` before
// `…05Z`. A timestamp's UTC year is 0001 to 9999, so its year has four
// digits too.
const TimestampLayout = "2006-01-02T15:04:05.000000000Z07:00"

// The years a timestamp's UTC instant may fall in.
const (
	minTimestampYear = 1
	maxTimestampYear = 9999
)

// FormatTimestamp renders t in the canonical timestamp form
// (TimestampLayout). Its width is fixed for a UTC year of 0001 to 9999,
// the instants NormalizeScalar accepts.
func FormatTimestamp(t time.Time) string {
	timestamp := t.UTC().Format(TimestampLayout)
	return timestamp
}

// StampAfter is the stamp a write at at leaves on a row whose timestamp
// column holds stored: the later of at and stored plus step, in canonical
// text (FormatTimestamp), so a row's stamps strictly increase however the
// writers' clocks read; at's when stored is nil, NULL. at and stored are
// each a time.Time or RFC 3339 text, stored as a row stores it, a BLOB's
// bytes included; step is positive.
func StampAfter(at, stored any, step time.Duration) (string, error) {
	bound, err := stampTime(at)
	if err != nil {
		err = fmt.Errorf("stamp time: %w", err)
		return "", err
	}
	if stored == nil {
		stamp := FormatTimestamp(bound)
		return stamp, nil
	}
	previous, err := stampTime(stored)
	if err != nil {
		err = fmt.Errorf("stored stamp: %w", err)
		return "", err
	}
	next := previous.Add(step)
	later := bound
	if next.After(bound) {
		later = next
	}
	stamp := FormatTimestamp(later)
	return stamp, nil
}

// stampTime is v, a time.Time or RFC 3339 text, a BLOB's bytes included,
// as a time.
func stampTime(v any) (time.Time, error) {
	text, isBytes := v.([]byte)
	if isBytes {
		at, err := toTime(string(text))
		return at, err
	}
	at, err := toTime(v)
	return at, err
}

// MicrosecondTimestamp is text, a timestamp's canonical text
// (FormatTimestamp), as a PostgreSQL TIMESTAMPTZ column holds it: rounded
// to the microsecond as PostgreSQL rounds the text it reads, the fraction
// with its point parsed as a double and scaled with rint, ties to even,
// carrying into the next second. Two timestamps PostgreSQL holds equal
// have one text.
func MicrosecondTimestamp(text string) (string, error) {
	at, err := time.Parse(time.RFC3339Nano, text)
	failed := err != nil || FormatTimestamp(at) != text
	if failed {
		err = fmt.Errorf("timestamp %q is not canonical text", text)
		return "", err
	}
	const seconds = len("2006-01-02T15:04:05")
	f, err := strconv.ParseFloat(text[seconds:len(text)-1], 64)
	if err != nil {
		err = fmt.Errorf("timestamp %q fraction: %w", text, err)
		return "", err
	}
	micros := time.Duration(math.RoundToEven(f*1e6)) * time.Microsecond
	microsecondTimestamp := FormatTimestamp(at.Truncate(time.Second).Add(micros))
	return microsecondTimestamp, nil
}

// AnySlice returns v as []any when it is the decoder's []any or any typed
// slice or array ([]string, []int64, []uuid.UUID). Byte slices are not
// treated as lists.
func AnySlice(v any) ([]any, bool) {
	arr, ok := v.([]any)
	if ok {
		return arr, true
	}
	rv := reflect.ValueOf(v)
	matched := !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) || rv.Type().Elem().Kind() == reflect.Uint8
	if matched {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

func toTime(v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t, nil
	case string:
		if !rfc3339Text(t) {
			return time.Time{}, errInvalidTimestamp
		}
		parsed, err := time.Parse(time.RFC3339Nano, t)
		if err != nil {
			return time.Time{}, errInvalidTimestamp
		}
		return parsed, nil
	}
	err := fmt.Errorf("expected timestamp string, got %s", gowalker.TypeText(reflect.TypeOf(v)))
	return time.Time{}, err
}

var errInvalidTimestamp = errors.New("invalid timestamp, expected RFC 3339")

// canonicalTimestamp reports s already in the canonical form
// (TimestampLayout): UTC with nine fractional digits, a year from 0001 and
// every field in its range, exactly the text timestampOf reads and
// FormatTimestamp writes back unchanged.
func canonicalTimestamp(s string) bool {
	const shape = "dddd-dd-ddTdd:dd:dd.dddddddddZ"
	if len(s) != len(shape) {
		return false
	}
	for i := range len(shape) {
		if shape[i] == 'd' && !isDigit(s[i]) || shape[i] != 'd' && s[i] != shape[i] {
			return false
		}
	}
	year, month, day := digitsValue(s[0:4]), digitsValue(s[5:7]), digitsValue(s[8:10])
	if year < minTimestampYear || month < 1 || month > 12 || day < 1 {
		return false
	}
	n := daysIn(year, month)
	if day > n {
		return false
	}
	hour, minute, second := digitsValue(s[11:13]), digitsValue(s[14:16]), digitsValue(s[17:19])
	ok := hour <= 23 && minute <= 59 && second <= 59
	return ok
}

// daysIn is the number of days in month (1 to 12) of year in the
// proleptic Gregorian calendar time.Parse reads; time.Date would cost as
// much as the rest of canonicalTimestamp.
func daysIn(year, month int) int {
	switch month {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	}
	return 31
}

// digitsValue is the number s, ASCII decimal digits, spells.
func digitsValue(s string) int {
	n := 0
	for i := range len(s) {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// rfc3339Text reports s in RFC 3339's date-time form: YYYY-MM-DDTHH:MM:SS,
// a fraction of one to nine digits after a dot, then Z or an offset ±HH:MM
// within ±23:59. time.Parse, which checks each field's range after this,
// also takes a comma fraction, a one-digit hour, a tenth fractional digit it
// drops and an offset of +24:00 or with a minute of 60.
func rfc3339Text(s string) bool {
	const shape = "dddd-dd-ddTdd:dd:dd"
	if len(s) <= len(shape) {
		return false
	}
	for i := range len(shape) {
		if shape[i] == 'd' && !isDigit(s[i]) || shape[i] != 'd' && s[i] != shape[i] {
			return false
		}
	}
	rest := s[len(shape):]
	if rest[0] == '.' {
		n := 1
		for n < len(rest) && isDigit(rest[n]) {
			n++
		}
		if n == 1 || n > 10 {
			return false
		}
		rest = rest[n:]
	}
	if rest == "Z" {
		return true
	}
	ok := len(rest) == 6 && (rest[0] == '+' || rest[0] == '-') && rest[3] == ':' &&
		isDigit(rest[1]) && isDigit(rest[2]) && isDigit(rest[4]) && isDigit(rest[5]) &&
		rest[1:3] <= "23" && rest[4:6] <= "59"
	return ok
}

// text returns v as a string when it is one (including named string types),
// or when it marshals to text (uuid.UUID, netip.Addr, …), its pointer's
// MarshalText included (textMarshalerOf): a value read from a row is a
// copy, which keeps no pointer method.
func text(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case json.Number: // a JSON number is not a string, whatever its Go kind
		return "", false
	}
	tm, ok := textMarshalerOf(v)
	if ok {
		b, err := tm.MarshalText()
		if err != nil {
			return "", false
		}
		s := string(b)
		return s, true
	}
	rv := reflect.ValueOf(v)
	matched := rv.IsValid() && rv.Kind() == reflect.String
	if matched {
		rvString := rv.String()
		return rvString, true
	}
	return "", false
}

// boolean returns v as a bool when it is one, named bool types included, as
// text and nativeInt read named strings and integers.
func boolean(v any) (bool, bool) {
	b, ok := v.(bool)
	if ok {
		return b, true
	}
	rv := reflect.ValueOf(v)
	matched := rv.IsValid() && rv.Kind() == reflect.Bool
	if matched {
		b = rv.Bool()
		return b, true
	}
	return false, false
}
