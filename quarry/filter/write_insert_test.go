//go:build unit

package filter_test

import (
	"database/sql/driver"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// blob is a codec whose driver value is bytes.
type blob struct{}

func (blob) Value() (driver.Value, error) {
	value := []byte{1}
	return value, nil
}

// An insert's document refuses what it cannot carry, naming the row and the
// column: a row of another width than the columns, a Valuer whose driver
// value is bytes, an integer no column stores; on CockroachDB, a table its
// catalog lacks, whose columns' types decide how a document is written.
func TestInsertRows_RefusesWhatTheDocumentCannotCarry(t *testing.T) {
	catalog := core.Catalog{"items": {
		"id":   {Type: "text", Base: "text"},
		"blob": {Type: "text", Base: "text"},
		"n":    {Type: "bigint", Base: "bigint"},
	}}
	text := core.TypeInfo{Type: core.FieldTypeString}
	integer := core.TypeInfo{Type: core.FieldTypeInt}
	document := core.TypeInfo{Type: core.FieldTypeObject}
	bind := func(any) string { return "$1" }
	for _, d := range []filter.Dialect{filter.PostgresDialect{}, filter.CockroachDialect{}.WithCatalog(catalog)} {
		t.Run(d.Name(), func(t *testing.T) {
			for _, tt := range []struct {
				name    string
				table   string
				columns []string
				types   []core.TypeInfo
				rows    [][]any
				want    string
			}{
				{
					name: "a row of another width", table: "items",
					columns: []string{"id", "n"}, types: []core.TypeInfo{text, integer},
					rows: [][]any{{"a", int64(1)}, {"b"}},
					want: "insert row 1 holds 1 values for 2 columns",
				},
				{
					name: "a Valuer of bytes for a document", table: "items",
					columns: []string{"id", "blob"}, types: []core.TypeInfo{text, document},
					rows: [][]any{{"a", blob{}}},
					want: "insert row 0: column blob: a filter_test.blob Valuer's driver value is []uint8, which a create's document holds no text of",
				},
				{
					name: "a Valuer of bytes for text", table: "items",
					columns: []string{"id", "blob"}, types: []core.TypeInfo{text, text},
					rows: [][]any{{"a", blob{}}},
					want: "insert row 0: column blob: expected string, got []uint8",
				},
				{
					name: "an integer no column stores", table: "items",
					columns: []string{"id", "n"}, types: []core.TypeInfo{text, integer},
					rows: [][]any{{"a", uint64(math.MaxUint64)}},
					want: "insert row 0: column n: " + core.ErrIntegerBeyondStorage.Error() + ": 18446744073709551615",
				},
			} {
				t.Run(tt.name, func(t *testing.T) {
					_, err := d.InsertRows(tt.table, tt.columns, tt.types, tt.rows, nil, bind)
					require.Error(t, err)
					assert.ErrorContains(t, err, tt.want)
				})
			}
		})
	}
	t.Run("a table CockroachDB's catalog lacks", func(t *testing.T) {
		d := filter.CockroachDialect{}.WithCatalog(catalog)
		_, err := d.InsertRows("absent", []string{"id"}, []core.TypeInfo{text}, [][]any{{"a"}}, nil, bind)
		require.ErrorIs(t, err, core.ErrCatalogUnchecked)
		assert.ErrorContains(t, err, "column id: ")
	})
}
