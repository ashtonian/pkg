//go:build unit

package filter_test

import (
	"cmp"
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/ordertest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A keyset orders key values as their type's case orders them, in every
// spelling, NULL after every value.
func TestCompareKeyValues_CanonicalOrder(t *testing.T) {
	for _, c := range ordertest.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			key := filter.CursorKey{Name: "v", Column: "v", DataType: c.Type.Type, NumberKind: c.Type.NumberKind}
			for i, x := range c.Values {
				for _, a := range x.Spellings {
					for j, y := range c.Values {
						for _, b := range y.Spellings {
							got, err := filter.CompareKeyValues(key, a, b)
							require.NoError(t, err, "%#v vs %#v", a, b)
							assert.Equal(t, cmp.Compare(i, j), got, "%#v vs %#v", a, b)
						}
					}
					got, err := filter.CompareKeyValues(key, a, nil)
					require.NoError(t, err)
					assert.Equal(t, -1, got, "%#v before NULL", a)
				}
			}
		})
	}
}

// nonFiniteCases are a float's and a decimal's values with NaN and the
// infinities a column may hold, ascending: a float's NaN after +Inf, a
// decimal's -Infinity first, then Infinity and NaN, as PostgreSQL orders
// them.
func nonFiniteCases() []ordertest.Case {
	cases := []ordertest.Case{
		{Name: "float non-finite", Type: core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}, Values: []ordertest.Value{
			{Text: "-Infinity", Spellings: []any{math.Inf(-1)}}, {Text: "0", Spellings: []any{0.0}},
			{Text: "Infinity", Spellings: []any{math.Inf(1)}}, {Text: "NaN", Spellings: []any{math.NaN(), math.Float64frombits(0x7ff8000000000001)}},
		}},
		{Name: "decimal non-finite", Type: core.TypeInfo{Type: core.FieldTypeDecimal}, Values: []ordertest.Value{
			{Text: "-Infinity", Spellings: []any{"-Infinity"}}, {Text: "1.5", Spellings: []any{"1.5", "1.50"}},
			{Text: "Infinity", Spellings: []any{"Infinity"}}, {Text: "NaN", Spellings: []any{"NaN"}},
		}},
	}
	return cases
}

// A key's values read once order as CompareKeyValues orders them: a
// row's value in every spelling, NaN and the infinities among them, and
// the value a cursor minted from it resumes with, NULL after every value.
func TestKeyValueOrder_OrdersAsCompareKeyValues(t *testing.T) {
	for _, c := range append(ordertest.Cases(), nonFiniteCases()...) {
		t.Run(c.Name, func(t *testing.T) {
			key := filter.CursorKey{Name: "v", Column: "v", DataType: c.Type.Type, NumberKind: c.Type.NumberKind, Nullable: true, Direction: filter.SortAsc}
			order, err := filter.NewKeyValueOrder(key)
			if !c.Keyed() {
				require.ErrorIs(t, err, core.ErrIntervalKey)
				return
			}
			require.NoError(t, err)
			read := make([][]filter.SortValue, len(c.Values))
			for i, x := range c.Values {
				for _, a := range x.Spellings {
					v, err := order.Read(a)
					require.NoError(t, err, "%#v", a)
					resumed, err := order.ReadCursor(quarrytest.ResumeKeyValue(t, key, a))
					require.NoError(t, err, "%#v", a)
					read[i] = append(read[i], v, resumed)
				}
			}
			null, err := order.Read(nil)
			require.NoError(t, err)
			require.True(t, null.Null())
			for i := range read {
				for _, a := range read[i] {
					for j := range read {
						for _, b := range read[j] {
							got, err := order.Compare(a, b)
							require.NoError(t, err, "%#v vs %#v", order.Value(a), order.Value(b))
							assert.Equal(t, cmp.Compare(i, j), got, "%#v vs %#v", order.Value(a), order.Value(b))
						}
					}
					got, err := order.Compare(a, null)
					require.NoError(t, err)
					assert.Equal(t, -1, got, "%#v before NULL", order.Value(a))
				}
			}
		})
	}
}

// Values a key's type cannot order are an error, never ordered by their
// text.
func TestCompareKeyValues_RefusesWhatItsTypeCannotOrder(t *testing.T) {
	_, err := filter.CompareKeyValues(filter.CursorKey{Name: "n", DataType: core.FieldTypeInt}, "7", int64(7))
	require.ErrorContains(t, err, `comparing values of key "n": int values string and int64 are incomparable`)
}

// Every spelling of a key type's value, the Go values drivers scan a column
// into among them (a time.Time for a date, a time of day and a timestamp),
// mints through its key's order a cursor the next request accepts
// (EncodeCursor, DecodeCursor, ValidateCursor) holding the value its case
// lists.
func TestKeyValueOrder_CursorsRoundTripEverySpelling(t *testing.T) {
	for _, c := range ordertest.Cases() {
		if !c.Keyed() {
			continue // NewKeyValueOrder refuses its key (TestKeyValueOrder_OrdersAsCompareKeyValues)
		}
		t.Run(c.Name, func(t *testing.T) {
			key := filter.CursorKey{Name: "v", Column: "v", DataType: c.Type.Type, NumberKind: c.Type.NumberKind, Nullable: true, Direction: filter.SortAsc}
			for _, x := range c.Values {
				for _, a := range x.Spellings {
					resumed := quarrytest.ResumeKeyValue(t, key, a)
					got, err := filter.CompareKeyValues(key, resumed, x.Spellings[0])
					require.NoError(t, err, "%#v resumed as %#v", a, resumed)
					assert.Zero(t, got, "%#v resumed as %#v", a, resumed)
				}
			}
		})
	}
}
