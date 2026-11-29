//go:build unit

package parsememory

import (
	"cmp"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/internal/ordertest"
)

// keyOrderCase is a key column's type and its values, ascending in its
// order, each in the spellings a row may write it in.
type keyOrderCase struct {
	name   string
	typ    core.TypeInfo
	values [][]any
}

// keyOrderCases are every scalar type's case (ordertest), and a float's,
// a float32's and a decimal's NaN and infinities, which a float column
// orders after every number and a decimal column as PostgreSQL's numeric
// does: -Infinity first, then Infinity and NaN last.
func keyOrderCases() []keyOrderCase {
	var cases []keyOrderCase
	for _, c := range ordertest.Cases() {
		k := keyOrderCase{name: c.Name, typ: c.Type}
		for _, v := range c.Values {
			k.values = append(k.values, v.Spellings)
		}
		cases = append(cases, k)
	}
	payload := math.Float64frombits(0x7ff8000000000001)
	nonFinite := []keyOrderCase{
		{"float non-finite", core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float64}, [][]any{
			{math.Inf(-1)}, {-2.5}, {0.0, math.Copysign(0, -1)}, {2.5, float32(2.5)}, {math.Inf(1)}, {math.NaN(), payload},
		}},
		{"float32 non-finite", core.TypeInfo{Type: core.FieldTypeFloat, NumberKind: reflect.Float32}, [][]any{
			{math.Inf(-1), float32(math.Inf(-1))}, {0.1, float32(0.1)}, {math.Inf(1)}, {math.NaN(), float32(math.NaN())},
		}},
		{"decimal non-finite", core.TypeInfo{Type: core.FieldTypeDecimal}, [][]any{
			{"-Infinity"}, {"-1", "-1.0"}, {"0", "-0"}, {"1.5", "1.50"}, {"Infinity"}, {"NaN"},
		}},
	}
	cases = append(cases, nonFinite...)
	return cases
}

// A table's tree orders its rows' keys as core.CompareCanonical orders
// the values they hold, for every scalar type in every spelling a row is
// written in: text types by their canonical text, numbers and decimals by
// value, a float's and a decimal's NaN and infinities as PostgreSQL orders
// them; one value written in two spellings is one key, a probe of any
// spelling a request names a key in finds it, and the tree scans the rows
// in that order.
func TestTree_OrdersKeysAsCompareCanonical(t *testing.T) {
	for _, c := range keyOrderCases() {
		t.Run(c.name, func(t *testing.T) {
			def, err := newTableDef("t", []column{{name: "k", typ: c.typ}}, []string{"k"}, false)
			require.NoError(t, err)
			type written struct {
				rank int
				rec  *record
			}
			var rows []written
			for rank, spellings := range c.values {
				for i, v := range spellings {
					rec, err := def.record(Row{"k": v})
					if i > 0 && err != nil {
						continue // a spelling no row is written in, a json.Number or a netip.Addr
					}
					require.NoError(t, err, "%#v", v)
					rows = append(rows, written{rank, rec})
				}
			}
			for _, a := range rows {
				for _, b := range rows {
					got := compareKeys(a.rec.keys, b.rec.keys)
					assert.Equal(t, cmp.Compare(a.rank, b.rank), got, "%#v vs %#v", a.rec.value(0), b.rec.value(0))
					want, err := core.CompareCanonical(c.typ, a.rec.value(0), b.rec.value(0))
					require.NoError(t, err)
					assert.Equal(t, want, got, "%#v vs %#v", a.rec.value(0), b.rec.value(0))
				}
			}

			tr := newTree()
			for _, row := range slices.Backward(rows) {
				tr.Set(row.rec)
			}
			require.Equal(t, len(c.values), tr.Len(), "a value in two spellings is one key")
			var scanned []int
			tr.Scan(func(rec *record) bool {
				i := slices.IndexFunc(rows, func(w written) bool {
					ok := w.rec == rec
					return ok
				})
				scanned = append(scanned, rows[i].rank)
				return true
			})
			assert.True(t, slices.IsSorted(scanned), "%v", scanned)
			for rank, spellings := range c.values {
				for _, v := range spellings {
					probe, err := def.probe(core.Key{v})
					_, refused := core.NormalizeKey([]core.TypeInfo{c.typ}, core.Key{v})
					if refused != nil {
						require.Error(t, err, "a key no request names, NaN or an infinity, probes nothing: %#v", v)
						continue
					}
					require.NoError(t, err, "%#v", v)
					rec, found := tr.Get(probe)
					require.True(t, found, "%#v", v)
					i := slices.IndexFunc(rows, func(w written) bool {
						ok := w.rec == rec
						return ok
					})
					assert.Equal(t, rank, rows[i].rank, "%#v", v)
				}
			}
		})
	}
}

// A column no resource types, a pair table's tenant whose owner and target
// declare none, may hold a number in one row and a text in another, which
// core.CompareCanonical cannot compare: the tree still orders them, apart,
// numbers then texts then booleans, each kind in its order.
func TestTree_OrdersAnUntypedKeyOfEveryKind(t *testing.T) {
	def, err := newTableDef("pairs", []column{{name: "tenant"}}, []string{"tenant"}, true)
	require.NoError(t, err)
	values := []any{int64(-1), 2.5, int64(3), "A", "b", false, true}
	tr := newTree()
	for _, v := range slices.Backward(values) {
		rec, err := def.record(Row{"tenant": v})
		require.NoError(t, err, "%#v", v)
		tr.Set(rec)
	}
	var scanned []any
	tr.Scan(func(rec *record) bool {
		scanned = append(scanned, rec.value(0))
		return true
	})
	assert.Equal(t, values, scanned)
}
