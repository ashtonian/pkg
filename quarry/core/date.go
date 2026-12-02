package core

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/ashtonian/pkg/gowalker"
)

// Date is a Gregorian calendar date, independent of timezone or time of day.
// Its JSON, text and SQL representations are exactly YYYY-MM-DD.
// The zero value is invalid; use *Date for nullable values.
type Date string

// ParseDate validates a civil date without interpreting it as an instant.
func ParseDate(value string) (Date, error) {
	parsed, err := time.Parse(time.DateOnly, value)
	var written [len(time.DateOnly)]byte // Format would allocate on every comparison of a date key
	failed := err != nil || len(value) != 10 || parsed.Year() < 1 || string(parsed.AppendFormat(written[:0], time.DateOnly)) != value
	if failed {
		err = fmt.Errorf("invalid civil date %q: expected YYYY-MM-DD", value)
		return "", err
	}
	date := Date(value)
	return date, nil
}

func (d Date) String() string {
	s := string(d)
	return s
}

// dateOf is the civil date t holds as a driver scans a SQL DATE into a
// time.Time: midnight, read in t's own location. A time of day is an
// error, never truncated.
func dateOf(t time.Time) (Date, error) {
	matched := t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 || t.Nanosecond() != 0
	if matched {
		err := fmt.Errorf("SQL date contains a time of day")
		return "", err
	}
	date, err := ParseDate(t.Format(time.DateOnly))
	return date, err
}

// Time returns the calendar components at UTC midnight for APIs that require
// time.Time. The conversion does not apply a viewing or session timezone.
func (d Date) Time() (time.Time, error) {
	_, err := ParseDate(string(d))
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.DateOnly, string(d))
	return t, err
}

func (d Date) MarshalText() ([]byte, error) {
	_, err := ParseDate(string(d))
	if err != nil {
		return nil, err
	}
	data := []byte(d)
	return data, nil
}

func (d *Date) UnmarshalText(value []byte) error {
	parsed, err := ParseDate(string(value))
	if err != nil {
		return err
	}
	*d = parsed
	return nil
}

func (d Date) MarshalJSON() ([]byte, error) {
	_, err := d.MarshalText()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(string(d))
	return data, err
}

func (d *Date) UnmarshalJSON(value []byte) error {
	text, err := jsonText(value, "a civil date", "*Date")
	if err != nil {
		return err
	}
	err = d.UnmarshalText([]byte(text))
	return err
}

// Value preserves the date-only spelling for database/sql and pgx's Valuer path.
func (d Date) Value() (driver.Value, error) {
	_, err := d.MarshalText()
	if err != nil {
		return nil, err
	}
	s := string(d)
	return s, nil
}

// Scan accepts native SQL DATE values and canonical text. It never converts a
// timestamp's timezone or discards a time component supplied as text.
func (d *Date) Scan(value any) error {
	switch v := value.(type) {
	case time.Time:
		date, err := dateOf(v)
		if err != nil {
			return err
		}
		*d = date
		return nil
	case string:
		err := d.UnmarshalText([]byte(v))
		return err
	case []byte:
		err := d.UnmarshalText(v)
		return err
	default:
		err := fmt.Errorf("scanning %s as a civil date: unsupported source type", gowalker.TypeText(reflect.TypeOf(value)))
		return err
	}
}
