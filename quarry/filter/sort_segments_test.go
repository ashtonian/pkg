//go:build unit

package filter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// A boundary whose value no class of its key holds, a NULL of a float key
// that is not nullable, has no place in the segments' walk: the segments
// refuse it as an invalid cursor, as ValidateCursor does before them,
// rather than reading it before or after every segment.
func TestSortSplit_RefusesABoundaryOfNoClass(t *testing.T) {
	keys := []CursorKey{
		{Name: "score", Table: "items", Column: "score", DataType: core.FieldTypeFloat, Direction: SortAsc},
		{Name: "id", Table: "items", Column: "id", DataType: core.FieldTypeInt, Direction: SortAsc},
	}
	split := splitSort(CockroachDialect{}, "items", keys, keys[1:])
	require.NotNil(t, split, "a float key reads its numbers and its NaNs as segments")

	_, err := split.in([]string{"1=1"}, false, &seekBounds{values: []any{nil, int64(1)}, bounds: []string{"$1", "$2"}}, 11)
	var pe *core.ParseError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, ECodeInvalidCursor.String(), pe.Code)
	assert.Equal(t, `invalid cursor value for field "score"`, pe.Message)

	segments, err := split.in([]string{"1=1"}, false, &seekBounds{values: []any{1.5, int64(1)}, bounds: []string{"$1", "$2"}}, 11)
	require.NoError(t, err, "a number is of the numbers' class")
	assert.Contains(t, segments, " IN ((")
}
