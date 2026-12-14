//go:build unit

package filter

import (
	"database/sql/driver"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

type pointerCursorNumber struct{ n int64 }

func (n *pointerCursorNumber) Value() (driver.Value, error) { return n.n, nil }

type pointerCursorText struct{ s string }

func (s *pointerCursorText) MarshalText() ([]byte, error) {
	text := []byte(s.s)
	return text, nil
}

// A cursor carries a key's canonical value: a driver.Valuer's or a text
// marshaler's, through a value or a pointer receiver, and a decimal's
// canonical text.
func TestCanonicalCursorValue(t *testing.T) {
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
		{"decimal", decimal.RequireFromString("1.50"), "1.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := canonicalCursorValue(tc.input)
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
	schema, err := GenerateSortSchema[row](core.NewSchemaGenerator())
	require.NoError(t, err)
	sort, err := ParseSort(schema, "name,id")
	require.NoError(t, err)
	plan := CursorPlan{Keys: Keyset(sort, CursorKey{})}
	value := row{ID: pointerCursorNumber{42}, Name: &pointerCursorText{"key"}}
	token, err := plan.Token(false, func(col string) (any, error) {
		cursorValueByTag, cursorValueByTagErr := CursorValueByTag(value, "db", col)
		return cursorValueByTag, cursorValueByTagErr
	})
	require.NoError(t, err)
	require.Equal(t, "key", token.Fields[0].Value)
	require.Equal(t, int64(42), token.Fields[1].Value)
	encoded, err := EncodeCursor(token)
	require.NoError(t, err)
	decoded, err := DecodeCursor(encoded)
	require.NoError(t, err)
	require.NoError(t, ValidateCursor(decoded, plan.Keys))
}
