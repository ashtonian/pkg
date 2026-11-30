//go:build unit

package core_test

import (
	"bytes"
	"encoding/hex"
	"math"
	"math/big"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/intervalgrid"
)

// The key's bytes are a persisted format: an index on parse_interval_key
// holds keys an earlier release wrote, and SQLite trusts a deterministic
// function to produce them again. Each vector is derived from the
// documented layout, not from IntervalKey: the whole days (months·30 +
// days + ⌊µs/86400e6⌋) as a big-endian int64 with its sign bit flipped,
// then the microseconds within the day (µs mod 86400e6). A change to any
// of them fails here, and needs a REINDEX of every such index.
func TestIntervalKey_BytesArePinned(t *testing.T) {
	const zeroDays, noMicros = "8000000000000000", "0000000000000000"
	tests := []struct {
		texts []string
		key   string
	}{
		{[]string{"PT0S", "P1M-30D", "P-1DT24H"}, zeroDays + noMicros},
		{[]string{"PT1S"}, zeroDays + "00000000000f4240"},
		{[]string{"PT1H", "PT60M"}, zeroDays + "00000000d693a400"},
		{[]string{"P1D", "PT24H"}, "8000000000000001" + noMicros},
		{[]string{"P1M", "P30D", "PT720H"}, "800000000000001e" + noMicros},
		{[]string{"P1Y", "P12M", "P360D"}, "8000000000000168" + noMicros},
		{[]string{"P1DT-0.000001S", "PT23H59M59.999999S"}, zeroDays + "000000141dd75fff"},
		{[]string{"PT-0.000001S", "P-1DT23H59M59.999999S"}, "7fffffffffffffff" + "000000141dd75fff"},
		{[]string{"P-1M", "P-30D"}, "7fffffffffffffe2" + noMicros},
	}
	for _, tt := range tests {
		for _, text := range tt.texts {
			t.Run(text, func(t *testing.T) {
				key, err := core.IntervalKey(text)
				require.NoError(t, err)
				assert.Equal(t, tt.key, hex.EncodeToString(key))
			})
		}
	}
}

func TestIntervalKey_RefusesTextNoIntervalValue(t *testing.T) {
	for _, text := range []string{
		"", "infinity", "-infinity", "1 mon", "P", "PT", "P1.5D", "-P1D",
		// The fields PostgreSQL 17 reserves for an infinite interval.
		core.Interval{Months: math.MaxInt32, Days: math.MaxInt32, Microseconds: math.MaxInt64}.String(),
		core.Interval{Months: math.MinInt32, Days: math.MinInt32, Microseconds: math.MinInt64}.String(),
	} {
		_, err := core.IntervalKey(text)
		assert.Error(t, err, text)
	}
}

// IntervalKey orders and equates intervals as PostgreSQL does: by
// interval_cmp_value, months·30·86400e6 + days·86400e6 + µs, computed here
// exactly in big.Int arithmetic. Each value is keyed from its canonical
// text. Sorting a set by the reference and checking each adjacent pair
// holds every pair of it to the reference, since byte order is a total
// order: keys that ascend along the reference's order, equal exactly
// within its ties, order any two values as the reference orders them. So
// the 56,862-value grid's 3.2 billion pairs are checked without comparing
// each.
func TestIntervalKey_OrdersAsPostgreSQLComparesIntervals(t *testing.T) {
	tests := []struct {
		name   string
		values []core.Interval
	}{
		// The grid the CockroachDB and PostgreSQL probes compared, signs
		// mixed field by field.
		{"the mixed-sign grid", intervalgrid.Grid()},
		// A total whose microseconds floor below zero: a day less a
		// microsecond is the last microsecond of day zero, and a negative
		// day with positive time is the time less a day.
		{"floored boundaries", []core.Interval{
			{Days: 1, Microseconds: -1},
			{Microseconds: microsPerDay - 1},
			{Microseconds: -1},
			{Days: -1, Microseconds: microsPerDay - 1},
			{Days: -1, Microseconds: 3_600_000_000},
			{Microseconds: -23 * 3_600_000_000},
			{Days: -1, Microseconds: microsPerDay},
			{Days: 1, Microseconds: -microsPerDay},
			{},
			{Days: 2, Microseconds: -3 * microsPerDay},
			{Days: -1},
			{Months: -1, Microseconds: 720 * 3_600_000_000},
			{Months: 1, Days: -30},
			{Months: 1},
			{Days: 30},
			{Microseconds: 720 * 3_600_000_000},
			{Days: 29, Microseconds: microsPerDay},
			{Days: 31, Microseconds: -microsPerDay - 1},
		}},
		// The fields' extremes, where the days exceed int32 and the
		// microseconds fill int64: the key's days hold months·30 + days +
		// ⌊µs/86400e6⌋ for every Interval.
		{"the largest magnitudes", []core.Interval{
			{Months: math.MaxInt32, Days: math.MaxInt32, Microseconds: math.MaxInt64 - 1},
			{Months: math.MaxInt32, Days: math.MaxInt32, Microseconds: math.MinInt64},
			{Months: math.MinInt32, Days: math.MinInt32, Microseconds: math.MinInt64 + 1},
			{Months: math.MinInt32, Days: math.MinInt32, Microseconds: math.MaxInt64},
			{Months: math.MaxInt32},
			{Months: math.MinInt32},
			{Days: math.MaxInt32},
			{Days: math.MinInt32},
			{Microseconds: math.MaxInt64},
			{Days: 106_751_991, Microseconds: math.MaxInt64 - 106_751_991*microsPerDay},
			{Microseconds: math.MinInt64},
			{Days: -106_751_992, Microseconds: math.MinInt64 + 106_751_992*microsPerDay},
			{Months: 1, Days: math.MaxInt32 - 30},
			{Months: math.MaxInt32, Days: math.MinInt32},
			{Months: math.MinInt32, Days: math.MaxInt32, Microseconds: math.MaxInt64},
			{Days: math.MaxInt32, Microseconds: math.MaxInt64},
			{Days: math.MinInt32, Microseconds: math.MinInt64},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireKeysOrderAsReference(t, tt.values)
		})
	}
}

// microsPerDay is a day of an interval's comparison value.
const microsPerDay = 86_400_000_000

// keyedInterval is a value with its key and its reference comparison value.
type keyedInterval struct {
	value core.Interval
	key   []byte
	cmp   *big.Int
}

func requireKeysOrderAsReference(t *testing.T, values []core.Interval) {
	t.Helper()
	keyed := make([]keyedInterval, len(values))
	for i, iv := range values {
		text := iv.String()
		key, err := core.IntervalKey(text)
		require.NoError(t, err, text)
		require.Len(t, key, 16, text)
		keyed[i] = keyedInterval{value: iv, key: key, cmp: intervalgrid.CmpValue(iv)}
	}
	slices.SortFunc(keyed, func(a, b keyedInterval) int {
		order := a.cmp.Cmp(b.cmp)
		return order
	})
	ties, steps := 0, 0
	for i := 1; i < len(keyed); i++ {
		prev, next := keyed[i-1], keyed[i]
		want := prev.cmp.Cmp(next.cmp)
		got := bytes.Compare(prev.key, next.key)
		if got != want {
			require.Failf(t, "the key orders two intervals unlike PostgreSQL",
				"%s (%v) and %s (%v): the key compares %d, interval_cmp_value %d", prev.value, prev.cmp, next.value, next.cmp, got, want)
		}
		if want == 0 {
			ties++
		} else {
			steps++
		}
	}
	t.Logf("%d values: %d adjacent ties, %d steps", len(keyed), ties, steps)
}
