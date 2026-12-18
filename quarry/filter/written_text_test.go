//go:build unit

package filter

import (
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// joinedWords is a list that writes its column as comma-separated text.
type joinedWords []string

func (w joinedWords) Value() (driver.Value, error) {
	text := strings.Join(w, ",")
	return text, nil
}

type joinedRow struct {
	ID    string      `json:"id"    quarry:"filter"`
	Words joinedWords `json:"words" quarry:"filter,facet"`
}

// A condition on the elements of a list that writes itself compiles only
// where the dialect's catalog declares its column a native array, which
// holds the elements: SQLite declares none, and a dialect whose catalog
// lacks the table cannot tell, so it names the check that reads it. The
// NULL tests read the column whole and need no catalog.
func TestElementsHeld_TheCatalogDecidesAList(t *testing.T) {
	schema, err := GenerateFilterSchema[joinedRow](core.NewSchemaGenerator(core.WithSQLTableName("items")))
	require.NoError(t, err)
	holding := func(base string) core.Catalog {
		catalog := core.Catalog{"items": {"words": {Type: base, Base: base}}}
		return catalog
	}
	tests := []struct {
		name string
		d    Dialect
		op   FilterOperator
		// code is the refusal's, "" where the condition compiles; unchecked
		// reports an error wrapping core.ErrCatalogUnchecked instead.
		code      core.Code
		unchecked bool
	}{
		{name: "SQLite", d: SQLiteDialect{}, op: OpContains, code: ECodeInvalidOperator},
		{name: "SQLite's NULL test", d: SQLiteDialect{}, op: OpNotNull},
		{name: "PostgreSQL without a catalog", d: PostgresDialect{}, op: OpContains, unchecked: true},
		{name: "PostgreSQL over text", d: PostgresDialect{}.WithCatalog(holding("text")), op: OpContains, code: ECodeInvalidOperator},
		{name: "PostgreSQL over text[]", d: PostgresDialect{}.WithCatalog(holding("text[]")), op: OpContains},
		{name: "PostgreSQL's $some over text", d: PostgresDialect{}.WithCatalog(holding("text")), op: OpSome, code: ECodeInvalidOperator},
		{name: "CockroachDB without a catalog", d: CockroachDialect{}, op: OpContains, unchecked: true},
		{name: "CockroachDB over text[]", d: CockroachDialect{}.WithCatalog(holding("text[]")), op: OpContains},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &FilterNode{Field: schema.Fields["words"], Op: tt.op}
			if tt.op == OpContains {
				node.Value = []any{"x"}
			}
			_, err := NewSQLBuilder(schema, tt.d).Build(&FilterAST{Root: node})
			switch {
			case tt.unchecked:
				require.ErrorIs(t, err, core.ErrCatalogUnchecked)
			case tt.code != "":
				refusal, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tt.code.String(), refusal.Code)
				assert.Contains(t, refusal.Message, `quarry.ColumnType("words", core.SQLTextArray)`)
			default:
				require.NoError(t, err)
			}
		})
	}
}
