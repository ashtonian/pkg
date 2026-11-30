//go:build unit

package filter_test

import (
	"database/sql"
	"database/sql/driver"
	"math"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// day is a codec that writes a date as its text.
type day struct{ year, month, day int }

func (d day) Value() (driver.Value, error) {
	date := time.Date(d.year, time.Month(d.month), d.day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	return date, nil
}

// A date binds as its column holds it, as a timestamp does: its canonical
// text on both dialects, which a PostgreSQL date or text column reads
// alike, a Valuer as the date it writes, a NULL one and a nil pointer as
// NULL.
func TestMarshalValue_BindsADateAsItsColumnHoldsIt(t *testing.T) {
	midnight := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	date := core.TypeInfo{Type: core.FieldTypeDate}
	for _, d := range []filter.Dialect{filter.SQLiteDialect{}, filter.PostgresDialect{}} {
		t.Run(d.Name(), func(t *testing.T) {
			for _, v := range []any{core.Date("2026-01-02"), midnight, sql.NullTime{Time: midnight, Valid: true}, day{2026, 1, 2}, new(core.Date("2026-01-02"))} {
				got, err := d.MarshalValue(v, date)
				require.NoError(t, err, "%#v", v)
				assert.Equal(t, "2026-01-02", got, "%#v", v)
			}
			for _, v := range []any{nil, sql.NullTime{}, (*core.Date)(nil)} {
				got, err := d.MarshalValue(v, date)
				require.NoError(t, err, "%#v", v)
				assert.Nil(t, got, "%#v", v)
			}
		})
	}
}

// PostgreSQL binds a float as the shortest text that reads back as the same
// float64 bit for bit, a value needing all 17 significant digits, -0 and
// the extremes among them, and NaN and the infinities as float8 spells
// them. A float32 field's value is that float64 too, which a real column
// reads back as the float32 itself and a double precision column holds
// exactly.
func TestMarshalValue_BindsAFloatAsTextThatReadsBackExactly(t *testing.T) {
	float := core.TypeInfo{Type: core.FieldTypeFloat}
	for _, tc := range []struct {
		v    float64
		text string
	}{
		{0.30000000000000004, "0.30000000000000004"},
		{0.1, "0.1"},
		{1e21, "1e+21"},
		{-2.5e-7, "-2.5e-07"},
		{5e-324, "5e-324"},
		{math.MaxFloat64, "1.7976931348623157e+308"},
		{math.Copysign(0, -1), "-0"},
	} {
		got, err := filter.PostgresDialect{}.MarshalValue(tc.v, float)
		require.NoError(t, err)
		require.Equal(t, tc.text, got)
		back, err := strconv.ParseFloat(got.(string), 64)
		require.NoError(t, err)
		assert.Equal(t, math.Float64bits(tc.v), math.Float64bits(back), "%s reads back as %v", got, tc.v)
	}
	for v, text := range map[float64]string{math.Inf(1): "Infinity", math.Inf(-1): "-Infinity"} {
		got, err := filter.PostgresDialect{}.MarshalValue(v, float)
		require.NoError(t, err)
		assert.Equal(t, text, got)
	}
	got, err := filter.PostgresDialect{}.MarshalValue(math.NaN(), float)
	require.NoError(t, err)
	assert.Equal(t, "NaN", got)

	got, err = filter.PostgresDialect{}.MarshalValue(float32(0.1), core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32})
	require.NoError(t, err)
	require.Equal(t, "0.10000000149011612", got)
	back, err := strconv.ParseFloat(got.(string), 32)
	require.NoError(t, err)
	assert.Equal(t, math.Float32bits(0.1), math.Float32bits(float32(back)))
}
