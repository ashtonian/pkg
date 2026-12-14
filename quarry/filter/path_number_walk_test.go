//go:build unit

package filter_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A memory backend orders a float path's members by the values its
// cursor carries (KeyValueOrder.ReadCursor, Compare): exactly, as
// PostgreSQL orders them.
func TestPathNumberKeyValues_OrderAsPostgres(t *testing.T) {
	keys := filter.Keyset(&filter.SortResult{Fields: []filter.SortField{{Name: "n", Direction: filter.SortAsc, Schema: quarrytest.MeasureSorts().Fields["n"]}}},
		filter.CursorKey{Name: "id", Table: "measures", Column: "id", DataType: core.FieldTypeInt, NumberKind: reflect.Int64})
	seeds := quarrytest.MeasureSeeds()
	values := map[int64][]any{}
	for _, seed := range seeds {
		token, err := filter.CursorPlan{Keys: keys}.Token(false, func(column string) (any, error) {
			if column == "doc" {
				return seed.Doc, nil
			}
			return seed.ID, nil
		})
		require.NoError(t, err)
		values[seed.ID] = []any{token.Fields[0].Value, token.Fields[1].Value}
	}
	orders := make([]filter.KeyValueOrder, len(keys))
	for i, k := range keys {
		order, err := filter.NewKeyValueOrder(k)
		require.NoError(t, err)
		orders[i] = order
	}
	ids := make([]int64, 0, len(seeds))
	for _, seed := range seeds {
		ids = append(ids, seed.ID)
	}
	slices.SortFunc(ids, func(a, b int64) int {
		for i := range keys {
			av, err := orders[i].ReadCursor(values[a][i])
			require.NoError(t, err)
			bv, err := orders[i].ReadCursor(values[b][i])
			require.NoError(t, err)
			c, err := orders[i].Compare(av, bv)
			require.NoError(t, err)
			if c != 0 {
				return c
			}
		}
		return 0
	})
	assert.Equal(t, quarrytest.PostgresMeasureOrder(), ids)
}
