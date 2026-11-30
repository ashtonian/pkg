//go:build unit

package filter

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// A key whose values have no order is refused as its order compiles, a
// path's among them, before any row is read.
func TestNewKeyValueOrder_RefusesAKeyOfNoOrder(t *testing.T) {
	path := &JSONPath{Column: "attrs", Segments: []string{"a"}}
	for name, k := range map[string]CursorKey{
		"a document":    {Name: "k", Column: "k", DataType: core.FieldTypeJSON},
		"an array":      {Name: "k", Column: "k", DataType: core.FieldTypeArray},
		"a geo shape":   {Name: "k", Column: "k", DataType: core.FieldTypeGeo},
		"any value":     {Name: "k", Column: "k", DataType: core.FieldTypeAny},
		"a path's JSON": {Name: "k", Column: "attrs", DataType: core.FieldTypeJSON, Path: path},
	} {
		_, err := NewKeyValueOrder(k)
		require.ErrorContains(t, err, "has no order", name)
	}
	for name, k := range map[string]CursorKey{
		"a codec":    {Name: "k", Column: "k", DataType: core.FieldTypeObject},
		"no type":    {Name: "k", Column: "k"},
		"a path's":   {Name: "k", Column: "attrs", DataType: core.FieldTypeInt, Path: path},
		"a scalar's": {Name: "k", Column: "k", DataType: core.FieldTypeDate},
	} {
		_, err := NewKeyValueOrder(k)
		require.NoError(t, err, name)
	}
}

// A row's value a store holds in its canonical form, a path's member of a
// Document among them, is read into its Scalar and compared without
// allocating: a walk reads a key on every row.
func TestKeyValueOrder_ReadsAndComparesWithoutAllocating(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	doc, err := DecodeDocumentString(`{"n": 12.5, "s": "x"}`)
	require.NoError(t, err)
	path := func(segment string) *JSONPath {
		p := &JSONPath{Column: "attrs", Segments: []string{segment}}
		return p
	}
	for name, tc := range map[string]struct {
		key  CursorKey
		a, b any
	}{
		"an int":        {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}, int64(3), int64(4)},
		"a float":       {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeFloat, NumberKind: reflect.Float64}, 2.5, 3.5},
		"a timestamp":   {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeTimestamp}, "2026-01-02T03:04:05.000000000Z", "2026-01-02T03:04:06.000000000Z"},
		"a UUID":        {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeUUID}, "0198a3c2-7a1e-7c00-8000-000000000001", "0198a3c2-7a1e-7c00-8000-000000000002"},
		"a string":      {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeString}, "a", "b"},
		"a bool":        {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeBool}, false, true},
		"NULL":          {CursorKey{Name: "k", Column: "k", DataType: core.FieldTypeInt, NumberKind: reflect.Int64}, nil, int64(4)},
		"a number":      {CursorKey{Name: "k", Column: "attrs", DataType: core.FieldTypeFloat, Path: path("n")}, &doc, &doc},
		"a path's text": {CursorKey{Name: "k", Column: "attrs", DataType: core.FieldTypeString, Path: path("s")}, &doc, &doc},
	} {
		order, err := NewKeyValueOrder(tc.key)
		require.NoError(t, err, name)
		allocs := testing.AllocsPerRun(100, func() {
			a, err := order.Read(tc.a)
			require.NoError(t, err)
			b, err := order.Read(tc.b)
			require.NoError(t, err)
			_, err = order.Compare(a, b)
			require.NoError(t, err)
		})
		assert.Zero(t, allocs, name)
	}
}
