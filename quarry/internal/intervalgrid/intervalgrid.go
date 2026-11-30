//go:build unit || integration

// Package intervalgrid is a grid of interval values of mixed-sign fields,
// PostgreSQL's comparison of them computed exactly, and the pairs of them
// CockroachDB's own = calls unequal against that comparison: the values
// interval keys (core.IntervalKey) and every provider's interval filters
// are held to.
package intervalgrid

import (
	_ "embed"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

const (
	microsPerSecond = 1_000_000
	microsPerMinute = 60 * microsPerSecond
	microsPerHour   = 60 * microsPerMinute
	microsPerDay    = 24 * microsPerHour
)

// SampleStride is the step Sample takes through Grid, past the values
// CockroachMiscalls names.
const SampleStride = 997

// Grid is the 56,862 values of months -13 to 13, days -61 to 61 by 7,
// hours -49 to 49 by 8, minutes 0, -59 and 30, and seconds 0, 0.000001 and
// -59.5, in that nesting: fields of mixed signs, whose sums cross day and
// month boundaries either way.
func Grid() []core.Interval {
	minutes := []int64{0, -59, 30}
	seconds := []int64{0, 1, -59_500_000} // in microseconds
	var grid []core.Interval
	for months := int32(-13); months <= 13; months++ {
		for days := int32(-61); days <= 61; days += 7 {
			for hours := int64(-49); hours <= 49; hours += 8 {
				for _, minute := range minutes {
					for _, second := range seconds {
						grid = append(grid, fields(months, days, hours, minute, second))
					}
				}
			}
		}
	}
	return grid
}

// fields is the interval make_interval builds of its fields, the seconds in
// microseconds.
func fields(months, days int32, hours, minutes, micros int64) core.Interval {
	iv := core.Interval{Months: months, Days: days, Microseconds: hours*microsPerHour + minutes*microsPerMinute + micros}
	return iv
}

// CmpValue is PostgreSQL's interval_cmp_value of iv, exactly: its
// microseconds, a month counted as 30 days and a day as 24 hours.
// PostgreSQL's interval =, < and its btree order compare it.
func CmpValue(iv core.Interval) *big.Int {
	total := big.NewInt(int64(iv.Months))
	total.Mul(total, big.NewInt(30))
	total.Add(total, big.NewInt(int64(iv.Days)))
	total.Mul(total, big.NewInt(microsPerDay))
	total.Add(total, big.NewInt(iv.Microseconds))
	return total
}

//go:embed cockroach_miscalls.txt
var miscalls string

// CockroachMiscalls are the pairs cockroach_miscalls.txt lists: two
// spellings of one value by CmpValue that CockroachDB's own = calls
// unequal. A pair CmpValue calls two values is an error.
func CockroachMiscalls() ([][2]core.Interval, error) {
	var pairs [][2]core.Interval
	number := 0
	for line := range strings.Lines(miscalls) {
		number++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pair, err := parsePair(line)
		if err != nil {
			err = fmt.Errorf("cockroach_miscalls.txt line %d: %w", number, err)
			return nil, err
		}
		pairs = append(pairs, pair)
	}
	return pairs, nil
}

// parsePair reads a line of cockroach_miscalls.txt: two values' fields,
// months|days|hours|minutes|seconds each.
func parsePair(line string) ([2]core.Interval, error) {
	columns := strings.Split(line, "|")
	if len(columns) != 10 {
		err := fmt.Errorf("%d fields, not 10", len(columns))
		return [2]core.Interval{}, err
	}
	a, err := parseFields(columns[:5])
	if err != nil {
		return [2]core.Interval{}, err
	}
	b, err := parseFields(columns[5:])
	if err != nil {
		return [2]core.Interval{}, err
	}
	order := CmpValue(a).Cmp(CmpValue(b))
	if order != 0 {
		err = fmt.Errorf("%s and %s are two values", a, b)
		return [2]core.Interval{}, err
	}
	pair := [2]core.Interval{a, b}
	return pair, nil
}

// parseFields reads one value's months, days, hours, minutes and seconds.
func parseFields(columns []string) (core.Interval, error) {
	months, err := strconv.ParseInt(columns[0], 10, 32)
	if err != nil {
		return core.Interval{}, err
	}
	days, err := strconv.ParseInt(columns[1], 10, 32)
	if err != nil {
		return core.Interval{}, err
	}
	hours, err := strconv.ParseInt(columns[2], 10, 64)
	if err != nil {
		return core.Interval{}, err
	}
	minutes, err := strconv.ParseInt(columns[3], 10, 64)
	if err != nil {
		return core.Interval{}, err
	}
	micros, err := parseSeconds(columns[4])
	if err != nil {
		return core.Interval{}, err
	}
	iv := fields(int32(months), int32(days), hours, minutes, micros)
	return iv, nil
}

// parseSeconds reads decimal seconds, -59.5, as microseconds, exactly.
func parseSeconds(text string) (int64, error) {
	digits, negative := strings.CutPrefix(text, "-")
	whole, fraction, _ := strings.Cut(digits, ".")
	if len(fraction) > 6 {
		err := fmt.Errorf("seconds %q: finer than a microsecond", text)
		return 0, err
	}
	fraction += strings.Repeat("0", 6-len(fraction))
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, err
	}
	fractional, err := strconv.ParseInt(fraction, 10, 64)
	if err != nil {
		return 0, err
	}
	micros := seconds*microsPerSecond + fractional
	if negative {
		micros = -micros
	}
	return micros, nil
}

// Sample is the Grid values a test runs a statement per value for: every
// value CockroachMiscalls names, then every SampleStride-th value of Grid,
// each value once, in that order.
func Sample() ([]core.Interval, error) {
	pairs, err := CockroachMiscalls()
	if err != nil {
		return nil, err
	}
	seen := map[core.Interval]bool{}
	var sample []core.Interval
	add := func(iv core.Interval) {
		if seen[iv] {
			return
		}
		seen[iv] = true
		sample = append(sample, iv)
	}
	for _, pair := range pairs {
		add(pair[0])
		add(pair[1])
	}
	grid := Grid()
	for i := 0; i < len(grid); i += SampleStride {
		add(grid[i])
	}
	return sample, nil
}
