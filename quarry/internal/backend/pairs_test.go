//go:build unit

package backend

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry/patch"
)

// The relation a pair bound names is the one whose operation takes the
// running sum of rows times keys past the bound, in the operations' order,
// whichever relations come after it; none when the sum stays within it.
func TestRelationPairs_NamesTheRelationThatPassesTheBound(t *testing.T) {
	ops := []patch.RelationPatchOp{
		{Field: "tags", Values: []any{"red", "blue"}},
		{Field: "labels", Values: []any{"a", "b", "c"}},
		{Field: "tags", Values: []any{"green"}},
	}
	for _, tt := range []struct {
		name         string
		rows, max    int
		pairs        int
		wantRelation string
	}{
		{name: "the first operation passes it", rows: 2, max: 3, pairs: 12, wantRelation: "tags"},
		{name: "a later relation passes it", rows: 2, max: 5, pairs: 12, wantRelation: "labels"},
		{name: "the last operation passes it", rows: 2, max: 11, pairs: 12, wantRelation: "tags"},
		{name: "the sum at the bound", rows: 2, max: 12, pairs: 12},
		{name: "one row", rows: 1, max: 5, pairs: 6, wantRelation: "tags"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pairs, relation := RelationPairs(ops, tt.rows, tt.max)
			assert.Equal(t, tt.pairs, pairs)
			assert.Equal(t, tt.wantRelation, relation)
		})
	}
}
