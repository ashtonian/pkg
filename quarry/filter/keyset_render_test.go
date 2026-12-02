//go:build unit

package filter_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// rankKeys orders by a computed score, highest first, then by id: a
// keyset no ListQuery sort declares.
func rankKeys() []filter.CursorKey {
	cursorKeys := []filter.CursorKey{
		{Name: "score", Column: "score", DataType: core.FieldTypeFloat, Direction: filter.SortDesc},
		{Name: "label", Table: "items", Column: "label", DataType: core.FieldTypeString, Direction: filter.SortAsc, Nullable: true},
		{Name: "id", Table: "items", Column: "id", DataType: core.FieldTypeString, Direction: filter.SortAsc},
	}
	return cursorKeys
}

func rankToken(score, label, id any) *filter.PageToken {
	token := &filter.PageToken{Fields: []filter.CursorField{
		{Name: "score", Value: score, Direction: filter.SortDesc},
		{Name: "label", Value: label, Direction: filter.SortAsc},
		{Name: "id", Value: id, Direction: filter.SortAsc},
	}}
	return token
}

func TestOrderByKeys_NoKeysIsNoClause(t *testing.T) {
	assert.Empty(t, filter.OrderByKeys(filter.PostgresDialect{}, nil, false))
}

// The walk backwards is the walk forwards inverted, NULL placement too.
func TestOrderByKeys_ReverseInvertsEveryKey(t *testing.T) {
	for _, d := range []filter.Dialect{filter.PostgresDialect{}, filter.SQLiteDialect{}} {
		forward := filter.OrderByKeys(d, rankKeys(), false)
		backward := filter.OrderByKeys(d, rankKeys(), true)
		assert.Contains(t, forward, `"score" DESC`)
		assert.Contains(t, forward, "ASC NULLS LAST")
		assert.Contains(t, backward, `"score" ASC`)
		assert.Contains(t, backward, "DESC NULLS FIRST")
	}
}

// A token that does not match the keyset is refused before anything is
// bound.
func TestSeekPredicate_RefusesAForeignToken(t *testing.T) {
	for name, token := range map[string]*filter.PageToken{
		"no token":           nil,
		"too few fields":     {Fields: rankToken(0.5, "a", "b").Fields[:2]},
		"another key":        {Fields: []filter.CursorField{{Name: "score", Value: 0.5, Direction: filter.SortDesc}, {Name: "name", Value: "a", Direction: filter.SortAsc}, {Name: "id", Value: "b", Direction: filter.SortAsc}}},
		"another direction":  {Fields: []filter.CursorField{{Name: "score", Value: 0.5, Direction: filter.SortAsc}, {Name: "label", Value: "a", Direction: filter.SortAsc}, {Name: "id", Value: "b", Direction: filter.SortAsc}}},
		"a mistyped value":   rankToken("high", "a", "b"),
		"null on a non-null": rankToken(0.5, "a", nil),
	} {
		t.Run(name, func(t *testing.T) {
			bound := 0
			_, err := filter.SeekPredicate(filter.PostgresDialect{}, rankKeys(), token, func(any) string {
				bound++
				return "$x"
			})
			assertParseCode(t, err, filter.ECodeInvalidCursor)
			assert.Zero(t, bound)
		})
	}
}

// Every non-null value is bound once, in key order, normalized and as the
// text PostgreSQL reads as its column's type, a float's NaN and infinities
// as float8 spells them, and a null boundary is matched with IS NULL, never
// bound.
func TestSeekPredicate_BindsEachValueOnce(t *testing.T) {
	for _, tt := range []struct {
		name  string
		token *filter.PageToken
		want  []any
	}{
		{"every value", rankToken(float32(0.5), "a", "b"), []any{"0.5", "a", "b"}},
		{"a null label", rankToken(2.0, nil, "b"), []any{"2", "b"}},
		{"a NaN score", rankToken(math.NaN(), "a", "b"), []any{"NaN", "a", "b"}},
		{"an infinite score", rankToken(math.Inf(1), "a", "b"), []any{"Infinity", "a", "b"}},
		{"a negative infinite score", rankToken(math.Inf(-1), "a", "b"), []any{"-Infinity", "a", "b"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var args []any
			where, err := filter.SeekPredicate(filter.PostgresDialect{}, rankKeys(), tt.token, func(v any) string {
				args = append(args, v)
				bind := filter.PostgresDialect{}.Placeholder(len(args))
				return bind
			})
			require.NoError(t, err)
			assert.Equal(t, tt.want, args)
			assert.NotContains(t, where, "'", "values are bound, never spliced")
		})
	}
}
