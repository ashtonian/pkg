//go:build unit

package filter_test

import (
	"database/sql/driver"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

type pointerCursorNumber struct{ n int64 }

func (n *pointerCursorNumber) Value() (driver.Value, error) { return n.n, nil }

type pointerCursorText struct{ s string }

func (s *pointerCursorText) MarshalText() ([]byte, error) {
	text := []byte(s.s)
	return text, nil
}

func TestCursorValuePointerMethods(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input any
		want  any
	}{
		{"valuer value", pointerCursorNumber{42}, int64(42)},
		{"valuer pointer", &pointerCursorNumber{42}, int64(42)},
		{"text value", pointerCursorText{"key"}, "key"},
		{"text pointer", &pointerCursorText{"key"}, "key"},
		{"nil valuer", (*pointerCursorNumber)(nil), nil},
		{"nil text", (*pointerCursorText)(nil), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := filter.CursorValue(tc.input)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestGeneratedPointerMethodSortCanCreateCursor(t *testing.T) {
	type row struct {
		ID   pointerCursorNumber `json:"id" db:"id" quarry:"sort" storage:"scalar:int"`
		Name *pointerCursorText  `json:"name" db:"name" quarry:"sort" storage:"scalar:string"`
	}
	schema, err := filter.GenerateSortSchema[row](core.NewSchemaGenerator())
	require.NoError(t, err)
	sort, err := filter.ParseSort(schema, "name,id")
	require.NoError(t, err)
	plan := filter.CursorPlan{Keys: filter.Keyset(sort, filter.CursorKey{})}
	value := row{ID: pointerCursorNumber{42}, Name: &pointerCursorText{"key"}}
	token, err := plan.Token(false, func(col string) (any, error) {
		cursorValueByTag, cursorValueByTagErr := filter.CursorValueByTag(value, "db", col)
		return cursorValueByTag, cursorValueByTagErr
	})
	require.NoError(t, err)
	require.Equal(t, "key", token.Fields[0].Value)
	require.Equal(t, int64(42), token.Fields[1].Value)
	encoded, err := filter.EncodeCursor(token)
	require.NoError(t, err)
	decoded, err := filter.DecodeCursor(encoded)
	require.NoError(t, err)
	require.NoError(t, filter.ValidateCursor(decoded, plan.Keys))
}
