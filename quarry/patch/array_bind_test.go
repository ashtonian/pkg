//go:build unit

package patch_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

type arrayRow struct {
	IDs    []uuid.UUID `json:"ids"    db:"ids"    quarry:"patch"`
	Counts []int32     `json:"counts" db:"counts" quarry:"patch"`
	Big    []int64     `json:"big"    db:"big"    quarry:"patch"`
	Ratios []float64   `json:"ratios" db:"ratios" quarry:"patch"`
	Flags  []bool      `json:"flags"  db:"flags"  quarry:"patch"`
	Times  []time.Time `json:"times"  db:"times"  quarry:"patch"`
	Names  []string    `json:"names"  db:"names"  quarry:"patch"`
}

// A replaced array binds on PostgreSQL as one array literal of its
// elements' canonical texts, which the column's array type reads, so pgx
// sends one text in every query mode, including the exec and
// simple-protocol modes that never learn the column's type. The literal is
// written as PostgreSQL writes the array: an element that is empty, spells
// NULL or holds a delimiter, a brace, a quote, a backslash or a space
// quoted, the rest bare.
func TestBuildPatchSQL_ArraysBindAsText(t *testing.T) {
	schema, err := patch.GeneratePatchSchema[arrayRow](core.NewSchemaGenerator())
	require.NoError(t, err)
	parsed, err := patch.ParseMergePatch([]byte(`{
		"ids":["0190f3c2-0000-7000-8000-000000000001"],
		"counts":[1,2],"big":[9007199254740993],"ratios":[1.5],"flags":[true],
		"times":["2026-10-14T01:00:00Z"],"names":["a","NULL","null","b,{c}","two words","say \"hi\"","back\\slash",""]}`), schema, nil)
	require.NoError(t, err)
	set, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{})
	require.NoError(t, err)

	want := map[string]any{
		"ids":    `{0190f3c2-0000-7000-8000-000000000001}`,
		"counts": `{1,2}`,
		"big":    `{9007199254740993}`,
		"ratios": `{1.5}`,
		"flags":  `{true}`,
		"times":  `{2026-10-14T01:00:00.000000000Z}`,
		"names":  `{a,"NULL","null","b,{c}","two words","say \"hi\"","back\\slash",""}`,
	}
	assert.ElementsMatch(t, values(want), set.Args, "every array binds as one literal of its elements' texts, never []any")
}

func values(m map[string]any) []any {
	out := make([]any, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
